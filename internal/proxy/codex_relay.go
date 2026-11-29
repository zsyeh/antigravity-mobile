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
	"unicode/utf8"

	"antigravity-mobile/internal/config"
	"antigravity-mobile/internal/localtls"
)

const (
	codexRelayDefaultListLimit    = 120
	codexRelayMaxListLimit        = 300
	codexRelayDefaultMsgLimit     = 120
	codexRelayMaxMsgLimit         = 400
	codexRelayDefaultHandoverMsgs = 16
	codexRelayMaxHandoverChars    = 24000
	codexRelayHeaderScanLimit     = 512 * 1024      // 512KB max header scan for fast list preview
	codexRelayMaxLineBytes        = 4 * 1024 * 1024 // 4 MiB hard cap per JSONL line to prevent OOM on giant base64 blobs
	codexHeaderCacheMaxEntries    = 2000
	codexSessionPathCacheMaxEntry = 4000
	codexContinueDedupTTL         = 60 * time.Second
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
	accessSeq  uint64
}

type codexSessionPathCacheEntry struct {
	path       string
	isArchived bool
	accessSeq  uint64
}

type codexInFlightEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	codexHeaderCacheMu  sync.Mutex
	codexHeaderCache    = make(map[string]codexHeaderCacheEntry)
	codexHeaderCacheSeq uint64

	codexSessionPathCacheMu  sync.Mutex
	codexSessionPathCache    = make(map[string]codexSessionPathCacheEntry)
	codexSessionPathCacheSeq uint64

	codexRelayLinksMu sync.RWMutex

	codexInFlightMu sync.Mutex
	codexInFlight   = make(map[string]*codexInFlightEntry)

	codexFallbackClientOnce sync.Once
	codexFallbackClient     *http.Client
)

func getCodexFallbackHTTPClient() *http.Client {
	codexFallbackClientOnce.Do(func() {
		codexFallbackClient = &http.Client{
			Transport: localtls.NewLoopbackTransport(),
			Timeout:   30 * time.Second,
		}
	})
	return codexFallbackClient
}

// acquireCodexContinueLock locks the per-sessionId mutex.
// When blocking is false (no idempotency key provided), returns (nil, false) immediately
// if another continue call is already in flight for the same sessionId.
func acquireCodexContinueLock(sessionID string, blocking bool) (func(), bool) {
	codexInFlightMu.Lock()
	entry, ok := codexInFlight[sessionID]
	if !ok {
		entry = &codexInFlightEntry{}
		codexInFlight[sessionID] = entry
	}
	entry.refs++
	codexInFlightMu.Unlock()

	if blocking {
		entry.mu.Lock()
	} else if !entry.mu.TryLock() {
		codexInFlightMu.Lock()
		entry.refs--
		if entry.refs == 0 && codexInFlight[sessionID] == entry {
			delete(codexInFlight, sessionID)
		}
		codexInFlightMu.Unlock()
		return nil, false
	}

	return func() {
		entry.mu.Unlock()
		codexInFlightMu.Lock()
		entry.refs--
		if entry.refs == 0 && codexInFlight[sessionID] == entry {
			delete(codexInFlight, sessionID)
		}
		codexInFlightMu.Unlock()
	}, true
}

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

func writeCodexRelayLinksLocked(filePath string, store codexRelayLinksStore) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
		return err
	}
	buf, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	tmpFile := fmt.Sprintf("%s.tmp.%d", filePath, time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, buf, 0600); err != nil {
		return err
	}
	_ = os.Chmod(tmpFile, 0600)
	if err := os.Rename(tmpFile, filePath); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
	return nil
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

	return writeCodexRelayLinksLocked(filePath, store)
}

// PruneDeletedCascadesFromCodexRelayLinks removes stale relayed cascade IDs from
// codex_relay_links.json when an Antigravity cascade is deleted.
// Returns (changed, err).
func PruneDeletedCascadesFromCodexRelayLinks(ids []string) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	deleteSet := make(map[string]bool, len(ids)*2)
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		deleteSet[id] = true
		if root := strings.TrimSpace(ResolveVisibleRootCascadeID(id)); root != "" {
			deleteSet[root] = true
		}
	}
	if len(deleteSet) == 0 {
		return false, nil
	}

	codexRelayLinksMu.Lock()
	defer codexRelayLinksMu.Unlock()

	filePath := getCodexRelayLinksFilePath()
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	var store codexRelayLinksStore
	if err := json.Unmarshal(data, &store); err != nil || store.Links == nil {
		return false, nil
	}

	matchesDeleted := func(cid string) bool {
		if cid == "" {
			return false
		}
		if deleteSet[cid] {
			return true
		}
		if root := strings.TrimSpace(ResolveVisibleRootCascadeID(cid)); root != "" && deleteSet[root] {
			return true
		}
		return false
	}

	changed := false
	for sessID, link := range store.Links {
		kept := make([]string, 0, len(link.CascadeIDs))
		for _, cid := range link.CascadeIDs {
			if matchesDeleted(cid) {
				changed = true
				continue
			}
			kept = append(kept, cid)
		}
		primaryDeleted := matchesDeleted(link.CascadeID)
		if primaryDeleted {
			changed = true
		}
		if len(kept) == 0 && (primaryDeleted || link.CascadeID == "") {
			delete(store.Links, sessID)
			continue
		}
		if primaryDeleted {
			link.CascadeID = kept[len(kept)-1]
		}
		link.CascadeIDs = kept
		store.Links[sessID] = link
	}

	if !changed {
		return false, nil
	}
	if store.Version == 0 {
		store.Version = 1
	}
	store.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := writeCodexRelayLinksLocked(filePath, store); err != nil {
		return false, err
	}
	return true, nil
}

// PruneDeletedCascadesFromCodexRelayLinks cleans up deleted cascade IDs from codex_relay_links.json.
func (p *Proxy) PruneDeletedCascadesFromCodexRelayLinks(ids []string) (bool, error) {
	return PruneDeletedCascadesFromCodexRelayLinks(ids)
}

// readBoundedJSONLLine reads a single newline-terminated line from r, capping retained memory at maxBytes.
// If a line exceeds maxBytes, the remainder of that line is drained without retaining it and tooLong=true is returned.
func readBoundedJSONLLine(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	tooLong := false

	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > maxBytes {
				tooLong = true
				buf = nil
			} else if len(frag) > 0 {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if tooLong {
			return nil, true, err
		}
		return buf, false, err
	}
}

type codexIndexEntry struct {
	ID         string `json:"id"`
	ThreadName string `json:"thread_name"`
	UpdatedAt  string `json:"updated_at"`
}

func loadCodexSessionIndex(codexDir string) map[string]codexIndexEntry {
	result := make(map[string]codexIndexEntry)
	indexPath := filepath.Join(codexDir, "session_index.jsonl")
	fi, err := os.Lstat(indexPath)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return result
	}
	f, err := os.Open(indexPath)
	if err != nil {
		return result
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, tooLong, readErr := readBoundedJSONLLine(reader, codexRelayMaxLineBytes)
		if !tooLong && len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var entry codexIndexEntry
				if json.Unmarshal(trimmed, &entry) == nil && strings.TrimSpace(entry.ID) != "" {
					result[strings.TrimSpace(entry.ID)] = entry
				}
			}
		}
		if readErr != nil {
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

func evictOldestCodexHeaderCacheLocked() {
	if len(codexHeaderCache) < codexHeaderCacheMaxEntries {
		return
	}
	type item struct {
		key string
		seq uint64
	}
	items := make([]item, 0, len(codexHeaderCache))
	for k, v := range codexHeaderCache {
		items = append(items, item{key: k, seq: v.accessSeq})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].seq < items[j].seq
	})
	evictCount := len(items) / 10
	if evictCount < 1 {
		evictCount = 1
	}
	for i := 0; i < evictCount; i++ {
		delete(codexHeaderCache, items[i].key)
	}
}

func parseCodexSessionHeader(filePath string, fi os.FileInfo) codexHeaderCacheEntry {
	codexHeaderCacheMu.Lock()
	if cached, ok := codexHeaderCache[filePath]; ok && cached.mtime.Equal(fi.ModTime()) && cached.size == fi.Size() {
		codexHeaderCacheSeq++
		cached.accessSeq = codexHeaderCacheSeq
		codexHeaderCache[filePath] = cached
		codexHeaderCacheMu.Unlock()
		return cached
	}
	codexHeaderCacheMu.Unlock()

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
		line, tooLong, readErr := readBoundedJSONLLine(reader, codexRelayMaxLineBytes)
		if tooLong {
			bytesRead += codexRelayMaxLineBytes
		} else {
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
		}
		if gotMeta && (entry.isSubagent || entry.preview != "") {
			break
		}
		if readErr != nil {
			break
		}
	}

	codexHeaderCacheMu.Lock()
	if _, exists := codexHeaderCache[filePath]; !exists && len(codexHeaderCache) >= codexHeaderCacheMaxEntries {
		evictOldestCodexHeaderCacheLocked()
	}
	codexHeaderCacheSeq++
	entry.accessSeq = codexHeaderCacheSeq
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
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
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
		rootInfo, err := os.Lstat(root)
		if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
			return
		}
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			// Skip symlinks (both files and symlinked dirs) and non-regular files.
			if info.Mode()&os.ModeSymlink != 0 {
				if info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if info.IsDir() {
				return nil
			}
			if !info.Mode().IsRegular() {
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

func codexSessionPathCacheKey(codexDir, sessionID string) string {
	return filepath.Clean(codexDir) + "\x00" + sessionID
}

func putCodexSessionPathCache(codexDir, sessionID, filePath string, isArchived bool) {
	if codexDir == "" || sessionID == "" || filePath == "" {
		return
	}
	key := codexSessionPathCacheKey(codexDir, sessionID)
	codexSessionPathCacheMu.Lock()
	defer codexSessionPathCacheMu.Unlock()
	if _, exists := codexSessionPathCache[key]; !exists && len(codexSessionPathCache) >= codexSessionPathCacheMaxEntry {
		type kv struct {
			k   string
			seq uint64
		}
		all := make([]kv, 0, len(codexSessionPathCache))
		for k, v := range codexSessionPathCache {
			all = append(all, kv{k: k, seq: v.accessSeq})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].seq < all[j].seq })
		evict := len(all) / 10
		if evict < 1 {
			evict = 1
		}
		for i := 0; i < evict; i++ {
			delete(codexSessionPathCache, all[i].k)
		}
	}
	codexSessionPathCacheSeq++
	codexSessionPathCache[key] = codexSessionPathCacheEntry{
		path:       filePath,
		isArchived: isArchived,
		accessSeq:  codexSessionPathCacheSeq,
	}
}

func getCodexSessionPathCache(codexDir, sessionID string) (codexSessionPathCacheEntry, bool) {
	key := codexSessionPathCacheKey(codexDir, sessionID)
	codexSessionPathCacheMu.Lock()
	defer codexSessionPathCacheMu.Unlock()
	entry, ok := codexSessionPathCache[key]
	if ok {
		codexSessionPathCacheSeq++
		entry.accessSeq = codexSessionPathCacheSeq
		codexSessionPathCache[key] = entry
	}
	return entry, ok
}

func deleteCodexSessionPathCache(codexDir, sessionID string) {
	key := codexSessionPathCacheKey(codexDir, sessionID)
	codexSessionPathCacheMu.Lock()
	delete(codexSessionPathCache, key)
	codexSessionPathCacheMu.Unlock()
}

func buildCodexSessionSummary(
	hdr codexHeaderCacheEntry,
	fi os.FileInfo,
	isArchived bool,
	indexMap map[string]codexIndexEntry,
	linksMap map[string]codexRelayLink,
) (CodexRelaySessionSummary, time.Time, bool) {
	if hdr.isSubagent || hdr.sessionID == "" {
		return CodexRelaySessionSummary{}, time.Time{}, false
	}
	idxEntry, hasIdx := indexMap[hdr.sessionID]
	if hasIdx && strings.EqualFold(strings.TrimSpace(idxEntry.ThreadName), "Guardian review") {
		return CodexRelaySessionSummary{}, time.Time{}, false
	}

	title := ""
	if hasIdx && strings.TrimSpace(idxEntry.ThreadName) != "" {
		title = strings.TrimSpace(idxEntry.ThreadName)
	} else if hdr.preview != "" {
		title = codexTruncateRunes(hdr.preview, 44)
	} else {
		title = "Codex " + shortCascadeID(hdr.sessionID)
	}

	updatedTime := fi.ModTime().UTC()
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
		FileSize:      fi.Size(),
		IsArchived:    isArchived,
	}
	if link, ok := linksMap[hdr.sessionID]; ok {
		summary.RelayedCascadeID = link.CascadeID
		summary.RelayedAt = link.RelayedAt
		summary.RelayedIDs = link.CascadeIDs
	}
	return summary, updatedTime, true
}

func resolveCodexSessionByID(codexDir, sessionID string) (CodexRelaySessionSummary, string, bool) {
	if codexDir == "" || sessionID == "" {
		return CodexRelaySessionSummary{}, "", false
	}
	// Fast path: use cached sessionID -> filePath to avoid rescanning the entire directory tree.
	if cached, ok := getCodexSessionPathCache(codexDir, sessionID); ok && cached.path != "" {
		if fi, err := os.Lstat(cached.path); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular() {
			hdr := parseCodexSessionHeader(cached.path, fi)
			if hdr.sessionID == sessionID && !hdr.isSubagent {
				indexMap := loadCodexSessionIndex(codexDir)
				linksMap := loadCodexRelayLinks()
				if summary, _, ok := buildCodexSessionSummary(hdr, fi, cached.isArchived, indexMap, linksMap); ok {
					return summary, cached.path, true
				}
				return CodexRelaySessionSummary{}, "", false
			}
		}
		deleteCodexSessionPathCache(codexDir, sessionID)
	}

	// Fallback: full scan on cache miss (also refreshes codexSessionPathCache).
	listResp, pathByID := listCodexRelaySessions(codexDir, 0, true)
	filePath, ok := pathByID[sessionID]
	if !ok || filePath == "" {
		return CodexRelaySessionSummary{}, "", false
	}
	for _, s := range listResp.Sessions {
		if s.ID == sessionID {
			return s, filePath, true
		}
	}
	return CodexRelaySessionSummary{}, "", false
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
		summary, updatedTime, ok := buildCodexSessionSummary(hdr, f.info, f.isArchived, indexMap, linksMap)
		if !ok {
			continue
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
		putCodexSessionPathCache(codexDir, v.summary.ID, v.path, v.summary.IsArchived)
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
	fi, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read non-regular or symlinked session file")
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 128*1024)
	var messages []CodexRelayMessage
	msgIdx := 0

	for {
		line, tooLong, readErr := readBoundedJSONLLine(reader, codexRelayMaxLineBytes)
		if !tooLong {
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
									if readErr == io.EOF {
										break
									}
									return messages, readErr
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

func sanitizeHandoverMarkerAttr(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, "-->", "")
	s = strings.Map(func(r rune) rune {
		if r <= 0x20 || r == 0x7f || r == '<' || r == '>' {
			return -1
		}
		return r
	}, s)
	return s
}

func buildCodexRelayHandoverPrompt(session CodexRelaySessionSummary, filePath string, messages []CodexRelayMessage, userPrompt string, maxMsgs int) string {
	if maxMsgs <= 0 {
		maxMsgs = codexRelayDefaultHandoverMsgs
	}
	if maxMsgs > 60 {
		maxMsgs = 60
	}

	var b strings.Builder
	markerSession := sanitizeHandoverMarkerAttr(session.ID)
	if markerSession != "" {
		b.WriteString(fmt.Sprintf("<!-- CODEX_RELAY_HANDOVER turns=%d session=%s -->\n", len(messages), markerSession))
	} else {
		b.WriteString(fmt.Sprintf("<!-- CODEX_RELAY_HANDOVER turns=%d -->\n", len(messages)))
	}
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

		type formattedTurn struct {
			roleLabel string
			text      string
		}
		roleLabelFor := func(role string) string {
			if role == "assistant" {
				return "Codex"
			}
			return "User"
		}

		budget := codexRelayMaxHandoverChars
		firstMax := 3200
		if len(messages) == 1 {
			firstMax = 6000
		}
		if firstMax > budget {
			firstMax = budget
		}
		firstText := codexTruncateRunes(strings.TrimSpace(messages[0].Text), firstMax)
		firstTurn := formattedTurn{
			roleLabel: roleLabelFor(messages[0].Role),
			text:      firstText,
		}
		remaining := budget - utf8.RuneCountInString(firstText)
		if remaining < 0 {
			remaining = 0
		}

		// Collect newest-to-oldest tail turns within remaining rune budget so the most recent turns
		// are never dropped when a long session exceeds the handover budget.
		var revTail []formattedTurn
		if len(messages) > 1 && maxMsgs > 1 && remaining > 0 {
			maxTail := maxMsgs - 1
			for i := len(messages) - 1; i >= 1 && len(revTail) < maxTail; i-- {
				perMsgMax := 3200
				if i == len(messages)-1 || i == len(messages)-2 {
					perMsgMax = 6000
				}
				text := codexTruncateRunes(strings.TrimSpace(messages[i].Text), perMsgMax)
				rCount := utf8.RuneCountInString(text)
				if rCount > remaining {
					if remaining <= 200 {
						break
					}
					text = codexTruncateRunes(text, remaining)
					rCount = utf8.RuneCountInString(text)
					revTail = append(revTail, formattedTurn{
						roleLabel: roleLabelFor(messages[i].Role),
						text:      text,
					})
					remaining = 0
					break
				}
				remaining -= rCount
				revTail = append(revTail, formattedTurn{
					roleLabel: roleLabelFor(messages[i].Role),
					text:      text,
				})
			}
		}

		// Reverse tail turns back into chronological order.
		for l, r := 0, len(revTail)-1; l < r; l, r = l+1, r-1 {
			revTail[l], revTail[r] = revTail[r], revTail[l]
		}

		includedCount := 1 + len(revTail)
		omitted := len(messages) - includedCount

		b.WriteString(fmt.Sprintf("**[%s]**\n%s\n\n", firstTurn.roleLabel, firstTurn.text))
		if omitted > 0 {
			b.WriteString(fmt.Sprintf("*(... 中间省略 %d 条历史消息，完整内容见上方 JSONL 路径 ...)*\n\n", omitted))
		}
		for _, turn := range revTail {
			b.WriteString(fmt.Sprintf("**[%s]**\n%s\n\n", turn.roleLabel, turn.text))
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

	targetSummary, filePath, ok := resolveCodexSessionByID(getCodexHomeDir(), sessionID)
	if !ok || filePath == "" {
		writeJSONError(w, "codex session not found", http.StatusNotFound)
		return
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

func (p *Proxy) validateCodexWorkspaceDirWithDiscovery(rawWS string) (string, error) {
	resolvedWS, wsErr := validateWorkspaceDir(rawWS, true)
	if wsErr != nil && !hasExplicitAllowedWorkspaceRoots() {
		// Cold-start fallback: refresh discovered projects so registered workspaces outside $HOME
		// are recognized even before GET /gateway/projects.
		if projects, err := p.GetProjects(); err == nil && len(projects) > 0 {
			paths := make([]string, 0, len(projects))
			for _, prj := range projects {
				if isRemoteURI(prj.URI) {
					continue
				}
				if prj.Path != "" {
					paths = append(paths, prj.Path)
				} else if prj.URI != "" {
					paths = append(paths, prj.URI)
				}
			}
			syncDiscoveredWorkspaceRoots(paths)
		}
		resolvedWS, wsErr = validateWorkspaceDir(rawWS, true)
	}
	return resolvedWS, wsErr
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

	clientMsgID := strings.TrimSpace(r.Header.Get("X-Client-Message-Id"))
	if clientMsgID == "" {
		clientMsgID = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	dedupKey := ""
	if clientMsgID != "" {
		dedupKey = "codex-relay:" + sessionID + ":" + clientMsgID
	}

	// Acquire per-sessionId in-flight lock so concurrent double-taps/retries cannot spawn duplicate cascades.
	unlock, acquired := acquireCodexContinueLock(sessionID, dedupKey != "")
	if !acquired {
		writeJSONError(w, "codex relay continue already in progress for this session", http.StatusConflict)
		return
	}
	defer unlock()

	sessionSummary, filePath, ok := resolveCodexSessionByID(getCodexHomeDir(), sessionID)
	if !ok || filePath == "" {
		writeJSONError(w, "codex session not found", http.StatusNotFound)
		return
	}

	relayTitle := sessionSummary.Title
	if !strings.HasPrefix(strings.ToLower(relayTitle), "[codex]") {
		relayTitle = "[Codex] " + relayTitle
	}

	if dedupKey != "" {
		if cachedID := p.getCascadeDedup(dedupKey, codexContinueDedupTTL); cachedID != "" {
			wsName := sessionSummary.WorkspaceName
			if wsName == "" {
				wsName = "Chat"
			}
			slog.Info(fmt.Sprintf("[CodexRelay] Deduplicated repeat continue via key %s -> cascade %s", clientMsgID, shortCascadeID(cachedID)))
			writeWorkflowTemplatesJSON(w, http.StatusOK, CodexRelayContinueResponse{
				Status:         "ok",
				CascadeID:      cachedID,
				Title:          relayTitle,
				WorkspaceName:  wsName,
				CodexSessionID: sessionID,
			})
			return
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

	// Resolve target workspace: prefer explicit workspaceUri (strictly validated -> 400 on invalid),
	// otherwise Codex session's CWD if it exists on disk (with cold-start workspace discovery fallback).
	explicitWS := strings.TrimSpace(req.WorkspaceURI)
	wsURI := ""
	projectID := ""
	workspaceName := "Chat"

	if explicitWS != "" && explicitWS != "file://" {
		if isRemoteURI(explicitWS) {
			projectID = p.FindProjectIDForWorkspaces([]string{explicitWS})
			if projectID == "" {
				writeJSONError(w, "invalid workspaceUri: unregistered remote workspace URI", http.StatusBadRequest)
				return
			}
			wsURI = explicitWS
			workspaceName = filepath.Base(explicitWS)
		} else {
			resolvedWS, wsErr := p.validateCodexWorkspaceDirWithDiscovery(explicitWS)
			if wsErr != nil {
				writeJSONError(w, "invalid workspaceUri: "+wsErr.Error(), http.StatusBadRequest)
				return
			}
			wsURI = filePathToURI(resolvedWS)
			workspaceName = filepath.Base(resolvedWS)
			projectID = p.FindProjectIDForWorkspaces([]string{wsURI})
		}
	} else if sessionSummary.CWD != "" {
		if st, statErr := os.Stat(sessionSummary.CWD); statErr == nil && st.IsDir() {
			if resolvedWS, wsErr := p.validateCodexWorkspaceDirWithDiscovery(sessionSummary.CWD); wsErr == nil {
				wsURI = filePathToURI(resolvedWS)
				workspaceName = filepath.Base(resolvedWS)
				projectID = p.FindProjectIDForWorkspaces([]string{wsURI})
			}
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
		client = getCodexFallbackHTTPClient()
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

	// 3. Dispatch handover + user follow-up prompt (must succeed with 2xx before persisting link!)
	handoverPrompt := buildCodexRelayHandoverPrompt(sessionSummary, filePath, messages, req.Prompt, req.MaxHistoryMessages)
	msgPayload := map[string]interface{}{
		"cascadeId": cascadeID,
		"items": []map[string]string{
			{"text": handoverPrompt},
		},
	}
	if clientMessageIDRe.MatchString(clientMsgID) {
		msgPayload["clientMessageId"] = clientMsgID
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
	msgReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, msgURL, bytes.NewReader(msgBytes))
	if err != nil {
		slog.Warn("[CodexRelay] Failed to build SendUserCascadeMessage request", "err", err)
		writeWorkflowTemplatesJSON(w, http.StatusBadGateway, CodexRelayContinueResponse{
			Status:         "error",
			CascadeID:      cascadeID,
			CodexSessionID: sessionID,
			Error:          fmt.Sprintf("Failed to build SendUserCascadeMessage request: %v", err),
		})
		return
	}
	msgReq.Header.Set("Content-Type", "application/json")
	msgReq.Header.Set("Connect-Protocol-Version", "1")
	if token != "" {
		msgReq.Header.Set("x-codeium-csrf-token", token)
	}

	msgResp, err := client.Do(msgReq)
	if err != nil {
		slog.Warn("[CodexRelay] Failed to dispatch handover prompt", "err", err)
		writeWorkflowTemplatesJSON(w, http.StatusBadGateway, CodexRelayContinueResponse{
			Status:         "error",
			CascadeID:      cascadeID,
			CodexSessionID: sessionID,
			Error:          fmt.Sprintf("Failed to dispatch handover prompt: %v", err),
		})
		return
	}
	msgBody, _ := io.ReadAll(io.LimitReader(msgResp.Body, 4096))
	msgResp.Body.Close()

	if msgResp.StatusCode < 200 || msgResp.StatusCode >= 300 {
		errText := strings.TrimSpace(string(msgBody))
		slog.Warn("[CodexRelay] Upstream SendUserCascadeMessage rejected handover prompt", "status", msgResp.StatusCode, "body", errText)
		writeWorkflowTemplatesJSON(w, http.StatusBadGateway, CodexRelayContinueResponse{
			Status:         "error",
			CascadeID:      cascadeID,
			CodexSessionID: sessionID,
			Error:          fmt.Sprintf("Upstream SendUserCascadeMessage error (%d): %s", msgResp.StatusCode, errText),
		})
		return
	}

	ClearTrajectoryCache(cascadeID)
	p.invalidateAllTrajectories()
	p.events.requestCheck()

	if dedupKey != "" {
		p.setCascadeDedup(dedupKey, cascadeID)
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
