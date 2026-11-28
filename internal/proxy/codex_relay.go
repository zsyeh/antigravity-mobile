package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"antigravity-mobile/internal/config"
)

const (
	codexRelayDefaultListLimit    = 120
	codexRelayMaxListLimit        = 300
	codexRelayDefaultMsgLimit     = 120
	codexRelayMaxMsgLimit         = 400
	codexRelayDefaultHandoverMsgs = 16
	codexRelayMaxHandoverChars    = 24000
	codexRelayHeaderScanLimit     = 512 * 1024 // 512KB max header scan for fast list preview
)

// CodexRelaySessionSummary describes one discoverable local Codex conversation.
type CodexRelaySessionSummary struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Preview          string   `json:"preview,omitempty"`
	CWD              string   `json:"cwd,omitempty"`
	WorkspaceName    string   `json:"workspaceName,omitempty"`
	Source           string   `json:"source,omitempty"`
	Originator       string   `json:"originator,omitempty"`
	CreatedAt        string   `json:"createdAt,omitempty"`
	UpdatedAt        string   `json:"updatedAt,omitempty"`
	FileSize         int64    `json:"fileSize,omitempty"`
	IsArchived       bool     `json:"isArchived,omitempty"`
	RelayedCascadeID string   `json:"relayedCascadeId,omitempty"`
	RelayedAt        string   `json:"relayedAt,omitempty"`
	RelayedIDs       []string `json:"relayedCascadeIds,omitempty"`
}

// CodexRelayMessage is one cleaned user/assistant turn from a Codex JSONL transcript.
type CodexRelayMessage struct {
	ID        string `json:"id"`
	Role      string `json:"role"` // "user" | "assistant"
	Text      string `json:"text"`
	Timestamp string `json:"timestamp,omitempty"`
}

// CodexRelaySessionsResponse is returned by GET /gateway/codex-relay/sessions.
type CodexRelaySessionsResponse struct {
	Available         bool                       `json:"available"`
	CodexDir          string                     `json:"codexDir,omitempty"`
	Sessions          []CodexRelaySessionSummary `json:"sessions"`
	RelayedCascadeIDs []string                   `json:"relayedCascadeIds,omitempty"`
}

// CodexRelaySessionDetailResponse is returned by GET /gateway/codex-relay/session?id=...
type CodexRelaySessionDetailResponse struct {
	Session       CodexRelaySessionSummary `json:"session"`
	TotalMessages int                      `json:"totalMessages"`
	Truncated     bool                     `json:"truncated,omitempty"`
	Messages      []CodexRelayMessage      `json:"messages"`
}

// CodexRelayContinueRequest is accepted by POST /gateway/codex-relay/continue.
type CodexRelayContinueRequest struct {
	SessionID          string `json:"sessionId"`
	Prompt             string `json:"prompt,omitempty"`
	WorkspaceURI       string `json:"workspaceUri,omitempty"`
	Model              string `json:"model,omitempty"`
	MaxHistoryMessages int    `json:"maxHistoryMessages,omitempty"`
}

// CodexRelayContinueResponse is returned by POST /gateway/codex-relay/continue.
type CodexRelayContinueResponse struct {
	Status         string `json:"status"`
	CascadeID      string `json:"cascadeId,omitempty"`
	Title          string `json:"title,omitempty"`
	WorkspaceName  string `json:"workspaceName,omitempty"`
	CodexSessionID string `json:"codexSessionId,omitempty"`
	Error          string `json:"error,omitempty"`
}

type codexRelayLink struct {
	CodexSessionID string   `json:"codexSessionId"`
	CascadeID      string   `json:"cascadeId"`
	CascadeIDs     []string `json:"cascadeIds,omitempty"`
	Title          string   `json:"title,omitempty"`
	CWD            string   `json:"cwd,omitempty"`
	RelayedAt      string   `json:"relayedAt"`
}

type codexRelayLinksStore struct {
	Version   int                       `json:"version"`
	UpdatedAt string                    `json:"updatedAt,omitempty"`
	Links     map[string]codexRelayLink `json:"links"`
}

type codexHeaderCacheEntry struct {
	mtime      time.Time
	size       int64
	sessionID  string
	cwd        string
	source     string
	originator string
	createdAt  string
	preview    string
	isSubagent bool
}

var (
	codexHeaderCacheMu sync.RWMutex
	codexHeaderCache   = make(map[string]codexHeaderCacheEntry)
	codexRelayLinksMu  sync.RWMutex
)

func getCodexHomeDir() string {
	if custom := strings.TrimSpace(os.Getenv("CODEX_HOME")); custom != "" {
		return filepath.Clean(custom)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".codex")
}

func getCodexRelayLinksFilePath() string {
	return filepath.Join(config.GetDataDir(), "codex_relay_links.json")
}

func loadCodexRelayLinks() map[string]codexRelayLink {
	codexRelayLinksMu.RLock()
	defer codexRelayLinksMu.RUnlock()

	data, err := os.ReadFile(getCodexRelayLinksFilePath())
	if err != nil {
		return make(map[string]codexRelayLink)
	}
	var store codexRelayLinksStore
	if err := json.Unmarshal(data, &store); err != nil || store.Links == nil {
		return make(map[string]codexRelayLink)
	}
	out := make(map[string]codexRelayLink, len(store.Links))
	for k, v := range store.Links {
		out[k] = v
	}
	return out
}

func saveCodexRelayLink(sessionID, cascadeID, title, cwd string) error {
	sessionID = strings.TrimSpace(sessionID)
	cascadeID = strings.TrimSpace(cascadeID)
	if sessionID == "" || cascadeID == "" {
		return nil
	}

	codexRelayLinksMu.Lock()
	defer codexRelayLinksMu.Unlock()

	filePath := getCodexRelayLinksFilePath()
	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		return err
	}

	store := codexRelayLinksStore{
		Version: 1,
		Links:   make(map[string]codexRelayLink),
	}
	if data, err := os.ReadFile(filePath); err == nil {
		_ = json.Unmarshal(data, &store)
		if store.Links == nil {
			store.Links = make(map[string]codexRelayLink)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	entry := store.Links[sessionID]
	entry.CodexSessionID = sessionID
	entry.CascadeID = cascadeID
	if title != "" {
		entry.Title = title
	}
	if cwd != "" {
		entry.CWD = cwd
	}
	entry.RelayedAt = now
	exists := false
	for _, cid := range entry.CascadeIDs {
		if cid == cascadeID {
			exists = true
			break
		}
	}
	if !exists {
		entry.CascadeIDs = append(entry.CascadeIDs, cascadeID)
	}
	store.Links[sessionID] = entry
	store.UpdatedAt = now

	buf, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	tmpFile := fmt.Sprintf("%s.tmp.%d", filePath, time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, buf, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpFile, filePath); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
	return nil
}

type codexIndexEntry struct {
	ID         string `json:"id"`
	ThreadName string `json:"thread_name"`
	UpdatedAt  string `json:"updated_at"`
}

func loadCodexSessionIndex(codexDir string) map[string]codexIndexEntry {
	result := make(map[string]codexIndexEntry)
	indexPath := filepath.Join(codexDir, "session_index.jsonl")
	f, err := os.Open(indexPath)
	if err != nil {
		return result
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var entry codexIndexEntry
				if json.Unmarshal(trimmed, &entry) == nil && strings.TrimSpace(entry.ID) != "" {
					result[strings.TrimSpace(entry.ID)] = entry
				}
			}
		}
		if err != nil {
			break
		}
	}
	return result
}

func isCodexBoilerplateUserText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	prefixes := []string{
		"# AGENTS.md instructions",
		"<INSTRUCTIONS>",
		"<environment_context>",
		"<turn_aborted>",
		"<permissions instructions>",
		"<collaboration_mode>",
		"<skills_instructions>",
		"<user_instructions>",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

func cleanCodexUserText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "<send_user_message_question_reply>") {
		inner := strings.TrimPrefix(trimmed, "<send_user_message_question_reply>")
		if idx := strings.Index(inner, "</send_user_message_question_reply>"); idx >= 0 {
			inner = inner[:idx]
		}
		inner = strings.TrimSpace(inner)
		var qa []struct {
			Question string `json:"question"`
			Answer   string `json:"answer"`
		}
		if json.Unmarshal([]byte(inner), &qa) == nil && len(qa) > 0 {
			var parts []string
			for _, item := range qa {
				if strings.TrimSpace(item.Answer) != "" {
					if strings.TrimSpace(item.Question) != "" {
						parts = append(parts, fmt.Sprintf("Q: %s\nA: %s", strings.TrimSpace(item.Question), strings.TrimSpace(item.Answer)))
					} else {
						parts = append(parts, strings.TrimSpace(item.Answer))
					}
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n\n")
			}
		}
	}
	return trimmed
}

func extractCodexMessageText(contentRaw json.RawMessage) string {
	if len(contentRaw) == 0 {
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(contentRaw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			switch b.Type {
			case "input_text", "output_text", "text", "":
				if t := strings.TrimSpace(b.Text); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	var plain string
	if err := json.Unmarshal(contentRaw, &plain); err == nil {
		return strings.TrimSpace(plain)
	}
	return ""
}

func parseCodexSessionHeader(filePath string, fi os.FileInfo) codexHeaderCacheEntry {
	codexHeaderCacheMu.RLock()
	if cached, ok := codexHeaderCache[filePath]; ok && cached.mtime.Equal(fi.ModTime()) && cached.size == fi.Size() {
		codexHeaderCacheMu.RUnlock()
		return cached
	}
	codexHeaderCacheMu.RUnlock()

	entry := codexHeaderCacheEntry{
		mtime: fi.ModTime(),
		size:  fi.Size(),
	}

	f, err := os.Open(filePath)
	if err != nil {
		return entry
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	var bytesRead int64
	gotMeta := false

	for bytesRead < codexRelayHeaderScanLimit {
		line, readErr := reader.ReadBytes('\n')
		bytesRead += int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var envelope struct {
				Timestamp string          `json:"timestamp"`
				Type      string          `json:"type"`
				Payload   json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(trimmed, &envelope) == nil {
				switch envelope.Type {
				case "session_meta":
					if !gotMeta {
						gotMeta = true
						var meta struct {
							ID         string          `json:"id"`
							SessionID  string          `json:"session_id"`
							CWD        string          `json:"cwd"`
							Timestamp  string          `json:"timestamp"`
							Originator string          `json:"originator"`
							Source     json.RawMessage `json:"source"`
						}
						if json.Unmarshal(envelope.Payload, &meta) == nil {
							entry.sessionID = strings.TrimSpace(meta.ID)
							if entry.sessionID == "" {
								entry.sessionID = strings.TrimSpace(meta.SessionID)
							}
							entry.cwd = strings.TrimSpace(meta.CWD)
							entry.originator = strings.TrimSpace(meta.Originator)
							entry.createdAt = strings.TrimSpace(meta.Timestamp)
							if entry.createdAt == "" {
								entry.createdAt = strings.TrimSpace(envelope.Timestamp)
							}
							var srcStr string
							if json.Unmarshal(meta.Source, &srcStr) == nil {
								entry.source = strings.TrimSpace(srcStr)
							} else {
								var srcObj map[string]interface{}
								if json.Unmarshal(meta.Source, &srcObj) == nil {
									if _, hasSub := srcObj["subagent"]; hasSub {
										entry.isSubagent = true
										entry.source = "subagent"
									}
								}
							}
						}
					}

				case "response_item":
					if entry.preview == "" {
						var item struct {
							Type    string          `json:"type"`
							Role    string          `json:"role"`
							Content json.RawMessage `json:"content"`
						}
						if json.Unmarshal(envelope.Payload, &item) == nil && item.Type == "message" && item.Role == "user" {
							txt := cleanCodexUserText(extractCodexMessageText(item.Content))
							if !isCodexBoilerplateUserText(txt) {
								entry.preview = codexTruncateRunes(singleLineText(txt), 120)
							}
						}
					}
				}
			}
		}
		if gotMeta && (entry.isSubagent || entry.preview != "") {
			break
		}
		if readErr != nil {
			break
		}
	}

	codexHeaderCacheMu.Lock()
	if len(codexHeaderCache) > 2000 {
		codexHeaderCache = make(map[string]codexHeaderCacheEntry)
	}
	codexHeaderCache[filePath] = entry
	codexHeaderCacheMu.Unlock()

	return entry
}

func singleLineText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			return t
		}
	}
	return strings.TrimSpace(s)
}

func codexTruncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func discoverCodexSessionFiles(codexDir string, includeArchived bool) []struct {
	path       string
	info       os.FileInfo
	isArchived bool
} {
	var files []struct {
		path       string
		info       os.FileInfo
		isArchived bool
	}
	scanDir := func(root string, archived bool) {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(info.Name()), ".jsonl") {
				return nil
			}
			files = append(files, struct {
				path       string
				info       os.FileInfo
				isArchived bool
			}{path: path, info: info, isArchived: archived})
			return nil
		})
	}
	scanDir(filepath.Join(codexDir, "sessions"), false)
	if includeArchived {
		scanDir(filepath.Join(codexDir, "archived_sessions"), true)
	}
	return files
}

func listCodexRelaySessions(codexDir string, limit int, includeArchived bool) (CodexRelaySessionsResponse, map[string]string) {
	pathByID := make(map[string]string)
	resp := CodexRelaySessionsResponse{
		Available: false,
		CodexDir:  codexDir,
		Sessions:  []CodexRelaySessionSummary{},
	}
	if codexDir == "" {
		return resp, pathByID
	}
	if st, err := os.Stat(codexDir); err != nil || !st.IsDir() {
		return resp, pathByID
	}
	resp.Available = true

	indexMap := loadCodexSessionIndex(codexDir)
	linksMap := loadCodexRelayLinks()

	relayedSet := make(map[string]bool)
	for _, link := range linksMap {
		if link.CascadeID != "" {
			relayedSet[link.CascadeID] = true
		}
		for _, cid := range link.CascadeIDs {
			if cid != "" {
				relayedSet[cid] = true
			}
		}
	}
	for cid := range relayedSet {
		resp.RelayedCascadeIDs = append(resp.RelayedCascadeIDs, cid)
	}
	sort.Strings(resp.RelayedCascadeIDs)

	rawFiles := discoverCodexSessionFiles(codexDir, includeArchived)
	bySessionID := make(map[string]struct {
		summary CodexRelaySessionSummary
		sortTS  time.Time
		path    string
	})

	for _, f := range rawFiles {
		hdr := parseCodexSessionHeader(f.path, f.info)
		if hdr.isSubagent || hdr.sessionID == "" {
			continue
		}
		idxEntry, hasIdx := indexMap[hdr.sessionID]
		if hasIdx && strings.EqualFold(strings.TrimSpace(idxEntry.ThreadName), "Guardian review") {
			continue
		}

		title := ""
		if hasIdx && strings.TrimSpace(idxEntry.ThreadName) != "" {
			title = strings.TrimSpace(idxEntry.ThreadName)
		} else if hdr.preview != "" {
			title = codexTruncateRunes(hdr.preview, 44)
		} else {
			title = "Codex " + shortCascadeID(hdr.sessionID)
		}

		updatedTime := f.info.ModTime().UTC()
		updatedAt := updatedTime.Format(time.RFC3339)
		if hasIdx && idxEntry.UpdatedAt != "" {
			if parsed, err := parseTime(idxEntry.UpdatedAt); err == nil && parsed.After(updatedTime) {
				updatedTime = parsed.UTC()
				updatedAt = updatedTime.Format(time.RFC3339)
			}
		}

		wsName := ""
		if hdr.cwd != "" {
			wsName = filepath.Base(filepath.Clean(hdr.cwd))
		}

		summary := CodexRelaySessionSummary{
			ID:            hdr.sessionID,
			Title:         title,
			Preview:       hdr.preview,
			CWD:           hdr.cwd,
			WorkspaceName: wsName,
			Source:        hdr.source,
			Originator:    hdr.originator,
			CreatedAt:     hdr.createdAt,
			UpdatedAt:     updatedAt,
			FileSize:      f.info.Size(),
			IsArchived:    f.isArchived,
		}
		if link, ok := linksMap[hdr.sessionID]; ok {
			summary.RelayedCascadeID = link.CascadeID
			summary.RelayedAt = link.RelayedAt
			summary.RelayedIDs = link.CascadeIDs
		}

		if existing, exists := bySessionID[hdr.sessionID]; !exists || updatedTime.After(existing.sortTS) {
			bySessionID[hdr.sessionID] = struct {
				summary CodexRelaySessionSummary
				sortTS  time.Time
				path    string
			}{
				summary: summary,
				sortTS:  updatedTime,
				path:    f.path,
			}
		}
	}

	type sortableItem struct {
		summary CodexRelaySessionSummary
		sortTS  time.Time
		path    string
	}
	items := make([]sortableItem, 0, len(bySessionID))
	for _, v := range bySessionID {
		items = append(items, sortableItem{summary: v.summary, sortTS: v.sortTS, path: v.path})
		pathByID[v.summary.ID] = v.path
	}

	sort.Slice(items, func(i, j int) bool {
		if !items[i].sortTS.Equal(items[j].sortTS) {
			return items[i].sortTS.After(items[j].sortTS)
		}
		return items[i].summary.ID > items[j].summary.ID
	})

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}

	resp.Sessions = make([]CodexRelaySessionSummary, 0, len(items))
	for _, it := range items {
		resp.Sessions = append(resp.Sessions, it.summary)
	}
	return resp, pathByID
}

func readCodexSessionMessages(filePath string) ([]CodexRelayMessage, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 128*1024)
	var messages []CodexRelayMessage
	msgIdx := 0

	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			// Fast byte pre-filter to skip giant tool outputs / token_count lines without JSON parsing.
			if bytes.Contains(trimmed, []byte(`"response_item"`)) && bytes.Contains(trimmed, []byte(`"message"`)) {
				var envelope struct {
					Timestamp string `json:"timestamp"`
					Type      string `json:"type"`
					Payload   struct {
						Type    string          `json:"type"`
						ID      string          `json:"id"`
						Role    string          `json:"role"`
						Content json.RawMessage `json:"content"`
					} `json:"payload"`
				}
				if json.Unmarshal(trimmed, &envelope) == nil &&
					envelope.Type == "response_item" &&
					envelope.Payload.Type == "message" &&
					(envelope.Payload.Role == "user" || envelope.Payload.Role == "assistant") {
					txt := extractCodexMessageText(envelope.Payload.Content)
					if envelope.Payload.Role == "user" {
						txt = cleanCodexUserText(txt)
						if isCodexBoilerplateUserText(txt) {
							if readErr != nil {
								break
							}
							continue
						}
					} else {
						txt = strings.TrimSpace(txt)
					}
					if txt != "" {
						id := strings.TrimSpace(envelope.Payload.ID)
						if id == "" {
							id = fmt.Sprintf("msg_%d", msgIdx)
						}
						msgIdx++
						messages = append(messages, CodexRelayMessage{
							ID:        id,
							Role:      envelope.Payload.Role,
							Text:      txt,
							Timestamp: envelope.Timestamp,
						})
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return messages, readErr
		}
	}
	return messages, nil
}

func buildCodexRelayHandoverPrompt(session CodexRelaySessionSummary, filePath string, messages []CodexRelayMessage, userPrompt string, maxMsgs int) string {
	if maxMsgs <= 0 {
		maxMsgs = codexRelayDefaultHandoverMsgs
	}
	if maxMsgs > 60 {
		maxMsgs = 60
	}

	var b strings.Builder
	b.WriteString("<!-- CODEX_RELAY_HANDOVER -->\n")
	b.WriteString("以下内容来自本机 Codex 历史对话接力（Codex Relay），请先承接这段上下文并在此基础上继续本地工作：\n\n")
	b.WriteString(fmt.Sprintf("- **原对话标题**: %s\n", session.Title))
	b.WriteString(fmt.Sprintf("- **Codex Session ID**: `%s`\n", session.ID))
	if session.CWD != "" {
		b.WriteString(fmt.Sprintf("- **原工作目录**: `%s`\n", session.CWD))
	}
	if filePath != "" {
		b.WriteString(fmt.Sprintf("- **完整原始记录路径**: `%s`（如需更早的细节或工具输出，可直接读取该文件）\n", filePath))
	}
	b.WriteString(fmt.Sprintf("- **总消息数**: %d 条\n\n", len(messages)))

	if len(messages) > 0 {
		b.WriteString("### Codex 历史对话摘录\n\n")
		selected := messages
		omitted := 0
		if len(messages) > maxMsgs {
			// Always preserve the very first user goal + the most recent (maxMsgs - 1) turns.
			tailCount := maxMsgs - 1
			selected = make([]CodexRelayMessage, 0, maxMsgs)
			selected = append(selected, messages[0])
			selected = append(selected, messages[len(messages)-tailCount:]...)
			omitted = len(messages) - len(selected)
		}

		budget := codexRelayMaxHandoverChars
		for i, m := range selected {
			if i == 1 && omitted > 0 {
				b.WriteString(fmt.Sprintf("*(... 中间省略 %d 条历史消息，完整内容见上方 JSONL 路径 ...)*\n\n", omitted))
			}
			roleLabel := "User"
			if m.Role == "assistant" {
				roleLabel = "Codex"
			}
			perMsgMax := 3200
			if i == len(selected)-1 || i == len(selected)-2 {
				perMsgMax = 6000
			}
			text := codexTruncateRunes(strings.TrimSpace(m.Text), perMsgMax)
			if len(text) > budget {
				if budget <= 200 {
					break
				}
				text = codexTruncateRunes(text, budget)
			}
			budget -= len(text)
			b.WriteString(fmt.Sprintf("**[%s]**\n%s\n\n", roleLabel, text))
		}
	}

	b.WriteString("<!-- /CODEX_RELAY_HANDOVER -->\n\n")

	followUp := strings.TrimSpace(userPrompt)
	if followUp == "" {
		followUp = "我已将这段 Codex 对话接力到本地继续。请先用 3-5 句话简明总结当前已经完成的进度和待办，确认你已接管上下文，然后等待我的下一步指令。"
	}
	b.WriteString(followUp)
	return b.String()
}

// HandleCodexRelaySessions handles GET /gateway/codex-relay/sessions.
func (p *Proxy) HandleCodexRelaySessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := codexRelayDefaultListLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > codexRelayMaxListLimit {
				n = codexRelayMaxListLimit
			}
			limit = n
		}
	}
	includeArchived := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("includeArchived")), "true")
	resp, _ := listCodexRelaySessions(getCodexHomeDir(), limit, includeArchived)
	writeWorkflowTemplatesJSON(w, http.StatusOK, resp)
}

// HandleCodexRelaySessionDetail handles GET /gateway/codex-relay/session?id=...
func (p *Proxy) HandleCodexRelaySessionDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("id"))
	if sessionID == "" {
		writeJSONError(w, "session id is required", http.StatusBadRequest)
		return
	}
	limit := codexRelayDefaultMsgLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > codexRelayMaxMsgLimit {
				n = codexRelayMaxMsgLimit
			}
			limit = n
		}
	}

	listResp, pathByID := listCodexRelaySessions(getCodexHomeDir(), 0, true)
	filePath, ok := pathByID[sessionID]
	if !ok || filePath == "" {
		writeJSONError(w, "codex session not found", http.StatusNotFound)
		return
	}

	var targetSummary CodexRelaySessionSummary
	for _, s := range listResp.Sessions {
		if s.ID == sessionID {
			targetSummary = s
			break
		}
	}

	allMessages, err := readCodexSessionMessages(filePath)
	if err != nil {
		writeJSONError(w, "failed to read codex session: "+err.Error(), http.StatusInternalServerError)
		return
	}

	total := len(allMessages)
	truncated := false
	shown := allMessages
	if limit > 0 && len(shown) > limit {
		shown = shown[len(shown)-limit:]
		truncated = true
	}
	if shown == nil {
		shown = []CodexRelayMessage{}
	}

	writeWorkflowTemplatesJSON(w, http.StatusOK, CodexRelaySessionDetailResponse{
		Session:       targetSummary,
		TotalMessages: total,
		Truncated:     truncated,
		Messages:      shown,
	})
}

// HandleCodexRelayContinue handles POST /gateway/codex-relay/continue.
// Reads the selected local Codex session, packages a clean handover prompt + user's follow-up,
// creates a real Antigravity cascade in the matching workspace, and records the relay link.
func (p *Proxy) HandleCodexRelayContinue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req CodexRelayContinueRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeJSONError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		writeJSONError(w, "sessionId is required", http.StatusBadRequest)
		return
	}

	listResp, pathByID := listCodexRelaySessions(getCodexHomeDir(), 0, true)
	filePath, ok := pathByID[sessionID]
	if !ok || filePath == "" {
		writeJSONError(w, "codex session not found", http.StatusNotFound)
		return
	}
	var sessionSummary CodexRelaySessionSummary
	for _, s := range listResp.Sessions {
		if s.ID == sessionID {
			sessionSummary = s
			break
		}
	}

	messages, err := readCodexSessionMessages(filePath)
	if err != nil {
		writeJSONError(w, "failed to read codex transcript: "+err.Error(), http.StatusInternalServerError)
		return
	}

	port, token, _ := p.ensureActiveUpstream(r.Context())
	if port == 0 {
		p.writeUpstreamUnavailable(w)
		return
	}

	// Resolve target workspace: prefer explicit workspaceUri, otherwise Codex session's CWD if it exists on disk.
	targetWS := strings.TrimSpace(req.WorkspaceURI)
	if targetWS == "" && sessionSummary.CWD != "" {
		if st, statErr := os.Stat(sessionSummary.CWD); statErr == nil && st.IsDir() {
			targetWS = sessionSummary.CWD
		}
	}

	wsURI := ""
	projectID := ""
	workspaceName := "Chat"
	if targetWS != "" && targetWS != "file://" {
		if resolvedWS, wsErr := validateWorkspaceDir(targetWS, true); wsErr == nil {
			wsURI = filePathToURI(resolvedWS)
			workspaceName = filepath.Base(resolvedWS)
			projectID = p.FindProjectIDForWorkspaces([]string{wsURI})
		}
	}

	// 1. StartCascade upstream
	startPayload := map[string]interface{}{}
	if projectID != "" {
		startPayload["source"] = "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT"
		startPayload["workspaceUris"] = []string{}
		startPayload["projectEnvConfig"] = map[string]interface{}{
			"projectId":                 projectID,
			"defaultProjectEnvironment": map[string]interface{}{},
		}
	} else if wsURI == "" {
		startPayload["source"] = "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT"
		startPayload["workspaceUris"] = []string{}
		startPayload["projectEnvConfig"] = map[string]interface{}{
			"projectId":                 "outside-of-project",
			"defaultProjectEnvironment": map[string]interface{}{},
		}
	} else {
		startPayload["source"] = "CORTEX_TRAJECTORY_SOURCE_INTERACTIVE_CASCADE"
		startPayload["workspaceUris"] = []string{wsURI}
	}

	p.ensureLiveModels(r.Context())
	requestedModel := strings.TrimSpace(req.Model)
	if requestedModel == "" {
		requestedModel = "gemini-3.8-flash-high"
	}
	modelEnum := resolveModelEnum(requestedModel)
	if modelEnum != "" {
		startPayload["requestedModel"] = modelEnum
	}

	startBytes, _ := json.Marshal(startPayload)
	startURL := fmt.Sprintf("https://127.0.0.1:%d/exa.language_server_pb.LanguageServerService/StartCascade", port)
	startReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, startURL, bytes.NewReader(startBytes))
	if err != nil {
		writeJSONError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("Connect-Protocol-Version", "1")
	if token != "" {
		startReq.Header.Set("x-codeium-csrf-token", token)
	}

	client := p.mediumClient
	if client == nil {
		client = http.DefaultClient
	}
	startResp, err := client.Do(startReq)
	if err != nil {
		writeJSONError(w, fmt.Sprintf("Failed to call StartCascade: %v", err), http.StatusBadGateway)
		return
	}
	defer startResp.Body.Close()

	if startResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(startResp.Body, 4096))
		writeJSONError(w, fmt.Sprintf("Upstream StartCascade error (%d): %s", startResp.StatusCode, string(b)), startResp.StatusCode)
		return
	}

	var startResult struct {
		CascadeID string `json:"cascadeId"`
	}
	if err := json.NewDecoder(startResp.Body).Decode(&startResult); err != nil || startResult.CascadeID == "" {
		writeJSONError(w, "Upstream StartCascade returned empty cascadeId", http.StatusBadGateway)
		return
	}

	cascadeID := startResult.CascadeID
	RecordCascadeCreatedAtCurrentEpoch(cascadeID)

	relayTitle := sessionSummary.Title
	if !strings.HasPrefix(strings.ToLower(relayTitle), "[codex]") {
		relayTitle = "[Codex] " + relayTitle
	}

	// 2. Set title & lastUserViewTime annotation upstream
	annotations := map[string]interface{}{
		"title":            relayTitle,
		"lastUserViewTime": time.Now().UTC().Format("2006-01-02T15:04:05.999Z"),
	}
	if _, isOrchSpec := resolveOrchestratorSpec(requestedModel); isOrchSpec || isBareOrchestratorAnchor(requestedModel) {
		annotations["planExecute"] = true
		SetCascadePlanExecute(cascadeID, true)
	}
	if annBytes, err := json.Marshal(map[string]interface{}{
		"cascadeId":   cascadeID,
		"annotations": annotations,
	}); err == nil {
		annURL := fmt.Sprintf("https://127.0.0.1:%d/exa.language_server_pb.LanguageServerService/UpdateConversationAnnotations", port)
		if annReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, annURL, bytes.NewReader(annBytes)); err == nil {
			annReq.Header.Set("Content-Type", "application/json")
			annReq.Header.Set("Connect-Protocol-Version", "1")
			if token != "" {
				annReq.Header.Set("x-codeium-csrf-token", token)
			}
			if annResp, err := client.Do(annReq); err == nil {
				annResp.Body.Close()
			}
		}
	}

	// 3. Dispatch handover + user follow-up prompt
	handoverPrompt := buildCodexRelayHandoverPrompt(sessionSummary, filePath, messages, req.Prompt, req.MaxHistoryMessages)
	msgPayload := map[string]interface{}{
		"cascadeId": cascadeID,
		"items": []map[string]string{
			{"text": handoverPrompt},
		},
	}

	var cfgObj interface{}
	if cfg := p.GetCascadeConfig(cascadeID, port, token); len(cfg) > 0 {
		_ = json.Unmarshal(cfg, &cfgObj)
	}
	if modelEnum != "" {
		canonicalName := canonicalModelName(requestedModel)
		if canonicalName == "" {
			canonicalName = requestedModel
		}
		cfgObj = applyModelToCascadeConfig(cfgObj, modelEnum, canonicalName)
		recordedName := effectiveCascadeModelName(cfgObj, canonicalName)
		if cfgBytes, err := json.Marshal(cfgObj); err == nil {
			SetCascadeModel(cascadeID, recordedName, cfgBytes)
		}
	}
	if cfgObj != nil {
		msgPayload["cascadeConfig"] = cfgObj
		applyOrchestratorAgentSpec(msgPayload, cfgObj)
	}

	msgBytes, _ := json.Marshal(msgPayload)
	msgURL := fmt.Sprintf("https://127.0.0.1:%d/exa.language_server_pb.LanguageServerService/SendUserCascadeMessage", port)
	if msgReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, msgURL, bytes.NewReader(msgBytes)); err == nil {
		msgReq.Header.Set("Content-Type", "application/json")
		msgReq.Header.Set("Connect-Protocol-Version", "1")
		if token != "" {
			msgReq.Header.Set("x-codeium-csrf-token", token)
		}
		if msgResp, err := client.Do(msgReq); err == nil {
			msgResp.Body.Close()
			ClearTrajectoryCache(cascadeID)
		} else {
			slog.Warn("[CodexRelay] Failed to dispatch handover prompt", "err", err)
		}
	}

	if err := saveCodexRelayLink(sessionID, cascadeID, sessionSummary.Title, sessionSummary.CWD); err != nil {
		slog.Warn("[CodexRelay] Failed to persist relay link", "err", err)
	}

	slog.Info(fmt.Sprintf("[CodexRelay] 🔁 Relayed Codex session %s -> cascade %s (%s)", shortCascadeID(sessionID), shortCascadeID(cascadeID), relayTitle))

	writeWorkflowTemplatesJSON(w, http.StatusOK, CodexRelayContinueResponse{
		Status:         "ok",
		CascadeID:      cascadeID,
		Title:          relayTitle,
		WorkspaceName:  workspaceName,
		CodexSessionID: sessionID,
	})
}
