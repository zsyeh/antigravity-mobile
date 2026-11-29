package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCodexRelayListDetailAndContinue(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_DATA_DIR", "")
	codexDir := filepath.Join(tmpHome, ".codex")
	t.Setenv("CODEX_HOME", codexDir)

	projectDir := filepath.Join(tmpHome, "demo-project")
	if err := os.MkdirAll(projectDir, 0755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	sessDir := filepath.Join(codexDir, "sessions", "2026", "11", "29")
	if err := os.MkdirAll(sessDir, 0755); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}

	// Write session_index.jsonl
	indexLines := strings.Join([]string{
		`{"id":"sess-main-1","thread_name":"调试蓝牙协议栈","updated_at":"2026-11-29T03:00:00Z"}`,
		`{"id":"sess-guard-2","thread_name":"Guardian review","updated_at":"2026-11-29T03:10:00Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "session_index.jsonl"), []byte(indexLines), 0644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	// 1. Main user session
	mainJSONL := strings.Join([]string{
		`{"timestamp":"2026-11-29T02:50:00Z","type":"session_meta","payload":{"id":"sess-main-1","cwd":` + strconv.Quote(projectDir) + `,"source":"cli","originator":"codex-tui","timestamp":"2026-11-29T02:50:00Z"}}`,
		`{"timestamp":"2026-11-29T02:50:01Z","type":"response_item","payload":{"type":"message","id":"m0","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions\nignore me"}]}}`,
		`{"timestamp":"2026-11-29T02:50:02Z","type":"response_item","payload":{"type":"message","id":"m1","role":"user","content":[{"type":"input_text","text":"帮我排查 BLE MTU 协商失败的原因"}]}}`,
		`{"timestamp":"2026-11-29T02:50:10Z","type":"response_item","payload":{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"我检查了 GATT 初始化流程，发现 MTU 回调未注册。"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(sessDir, "rollout-main.jsonl"), []byte(mainJSONL), 0644); err != nil {
		t.Fatalf("write main session: %v", err)
	}

	// 2. Subagent session (should be filtered out)
	subJSONL := `{"timestamp":"2026-11-29T02:51:00Z","type":"session_meta","payload":{"id":"sess-sub-3","cwd":` + strconv.Quote(projectDir) + `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"sess-main-1"}}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessDir, "rollout-sub.jsonl"), []byte(subJSONL), 0644); err != nil {
		t.Fatalf("write sub session: %v", err)
	}

	// 3. Guardian review session (should be filtered out)
	guardJSONL := `{"timestamp":"2026-11-29T03:10:00Z","type":"session_meta","payload":{"id":"sess-guard-2","cwd":` + strconv.Quote(projectDir) + `,"source":"cli"}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessDir, "rollout-guard.jsonl"), []byte(guardJSONL), 0644); err != nil {
		t.Fatalf("write guard session: %v", err)
	}

	// Mock upstream TLS language_server
	var capturedStart map[string]any
	var capturedSend map[string]any
	var capturedTitle string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/StartCascade"):
			_ = json.NewDecoder(r.Body).Decode(&capturedStart)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"cascadeId":"cas-relayed-999"}`))
		case strings.HasSuffix(r.URL.Path, "/UpdateConversationAnnotations"):
			var body struct {
				Annotations map[string]any `json:"annotations"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			capturedTitle, _ = body.Annotations["title"].(string)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/SendUserCascadeMessage"):
			_ = json.NewDecoder(r.Body).Decode(&capturedSend)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer upstream.Close()

	u, _ := url.Parse(upstream.URL)
	port, _ := strconv.Atoi(u.Port())

	p := &Proxy{
		activePort:   port,
		activeToken:  "tok-test",
		mediumClient: upstream.Client(),
	}

	// A. GET /gateway/codex-relay/sessions
	listRec := httptest.NewRecorder()
	p.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/gateway/codex-relay/sessions", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET sessions status = %d, body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp CodexRelaySessionsResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if !listResp.Available || len(listResp.Sessions) != 1 {
		t.Fatalf("sessions = %+v, want available=true len=1", listResp)
	}
	if listResp.Sessions[0].ID != "sess-main-1" || listResp.Sessions[0].Title != "调试蓝牙协议栈" {
		t.Fatalf("session[0] = %+v", listResp.Sessions[0])
	}
	if !strings.Contains(listResp.Sessions[0].Preview, "BLE MTU") {
		t.Fatalf("preview = %q, expected BLE MTU (boilerplate should be skipped)", listResp.Sessions[0].Preview)
	}

	// B. GET /gateway/codex-relay/session?id=sess-main-1 (served via sessionID->filePath cache)
	detRec := httptest.NewRecorder()
	p.ServeHTTP(detRec, httptest.NewRequest(http.MethodGet, "/gateway/codex-relay/session?id=sess-main-1", nil))
	if detRec.Code != http.StatusOK {
		t.Fatalf("GET detail status = %d, body=%s", detRec.Code, detRec.Body.String())
	}
	var detResp CodexRelaySessionDetailResponse
	if err := json.Unmarshal(detRec.Body.Bytes(), &detResp); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detResp.TotalMessages != 2 || len(detResp.Messages) != 2 {
		t.Fatalf("messages = %+v, want 2 (skipping AGENTS.md boilerplate)", detResp.Messages)
	}

	// C. POST /gateway/codex-relay/continue
	contBody, _ := json.Marshal(CodexRelayContinueRequest{
		SessionID: "sess-main-1",
		Prompt:    "请顺便补上单元测试",
	})
	contRec := httptest.NewRecorder()
	p.ServeHTTP(contRec, httptest.NewRequest(http.MethodPost, "/gateway/codex-relay/continue", bytes.NewReader(contBody)))
	if contRec.Code != http.StatusOK {
		t.Fatalf("POST continue status = %d, body=%s", contRec.Code, contRec.Body.String())
	}
	var contResp CodexRelayContinueResponse
	if err := json.Unmarshal(contRec.Body.Bytes(), &contResp); err != nil {
		t.Fatalf("decode continue: %v", err)
	}
	if contResp.CascadeID != "cas-relayed-999" || contResp.WorkspaceName != "demo-project" {
		t.Fatalf("continue resp = %+v", contResp)
	}
	if capturedTitle != "[Codex] 调试蓝牙协议栈" {
		t.Fatalf("captured title = %q", capturedTitle)
	}
	items, _ := capturedSend["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("capturedSend items = %+v", capturedSend)
	}
	firstItem, _ := items[0].(map[string]any)
	sentText, _ := firstItem["text"].(string)
	if !strings.Contains(sentText, "<!-- CODEX_RELAY_HANDOVER turns=2 session=sess-main-1 -->") {
		t.Fatalf("handover prompt missing marker metadata: %s", sentText)
	}
	if !strings.Contains(sentText, "BLE MTU") || !strings.Contains(sentText, "请顺便补上单元测试") {
		t.Fatalf("handover prompt missing expected content: %s", sentText)
	}

	// Verify 0600 permissions on codex_relay_links.json
	fi, err := os.Stat(getCodexRelayLinksFilePath())
	if err != nil {
		t.Fatalf("stat links file: %v", err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("links file perm = %o, want 0600", fi.Mode().Perm())
	}

	// D. GET sessions again should report relayedCascadeId
	listRec2 := httptest.NewRecorder()
	p.ServeHTTP(listRec2, httptest.NewRequest(http.MethodGet, "/gateway/codex-relay/sessions", nil))
	var listResp2 CodexRelaySessionsResponse
	_ = json.Unmarshal(listRec2.Body.Bytes(), &listResp2)
	if len(listResp2.Sessions) != 1 || listResp2.Sessions[0].RelayedCascadeID != "cas-relayed-999" {
		t.Fatalf("expected relayedCascadeId=cas-relayed-999, got %+v", listResp2)
	}
	if len(listResp2.RelayedCascadeIDs) != 1 || listResp2.RelayedCascadeIDs[0] != "cas-relayed-999" {
		t.Fatalf("expected top-level relayedCascadeIds=[cas-relayed-999], got %+v", listResp2.RelayedCascadeIDs)
	}

	// E. PruneDeletedCascadesFromCodexRelayLinks cleans up deleted relayed cascade
	changed, err := PruneDeletedCascadesFromCodexRelayLinks([]string{"cas-relayed-999"})
	if err != nil || !changed {
		t.Fatalf("PruneDeletedCascadesFromCodexRelayLinks = (%v, %v), want (true, nil)", changed, err)
	}
	linksAfter := loadCodexRelayLinks()
	if len(linksAfter) != 0 {
		t.Fatalf("expected links empty after prune, got %+v", linksAfter)
	}
}

func TestBuildCodexRelayHandoverPromptBudgetPreservesNewestTurns(t *testing.T) {
	messages := make([]CodexRelayMessage, 0, 30)
	messages = append(messages, CodexRelayMessage{
		ID:   "m0",
		Role: "user",
		Text: "INITIAL_GOAL_MARKER " + strings.Repeat("初", 1500),
	})
	for i := 1; i < 29; i++ {
		role := "assistant"
		if i%2 == 1 {
			role = "user"
		}
		messages = append(messages, CodexRelayMessage{
			ID:   fmt.Sprintf("m%d", i),
			Role: role,
			Text: fmt.Sprintf("TURN_%02d_MARKER ", i) + strings.Repeat("中", 2000),
		})
	}
	messages = append(messages, CodexRelayMessage{
		ID:   "m29",
		Role: "assistant",
		Text: "FINAL_NEWEST_TURN_MARKER " + strings.Repeat("终", 2500),
	})

	prompt := buildCodexRelayHandoverPrompt(
		CodexRelaySessionSummary{ID: "sess-long-1", Title: "长会话"},
		"/tmp/rollout-long.jsonl",
		messages,
		"继续下一步",
		30,
	)

	if !strings.Contains(prompt, "<!-- CODEX_RELAY_HANDOVER turns=30 session=sess-long-1 -->") {
		t.Fatalf("missing handover metadata header")
	}
	if !strings.Contains(prompt, "INITIAL_GOAL_MARKER") {
		t.Fatalf("initial goal (messages[0]) must be preserved")
	}
	if !strings.Contains(prompt, "FINAL_NEWEST_TURN_MARKER") {
		t.Fatalf("most recent turn (messages[29]) must NEVER be dropped when exceeding 24k budget")
	}
	if !strings.Contains(prompt, "TURN_28_MARKER") {
		t.Fatalf("second-most-recent turn (messages[28]) should be preserved")
	}
	// Verify chronological ordering: INITIAL < TURN_28 < FINAL
	idxInit := strings.Index(prompt, "INITIAL_GOAL_MARKER")
	idx28 := strings.Index(prompt, "TURN_28_MARKER")
	idxFinal := strings.Index(prompt, "FINAL_NEWEST_TURN_MARKER")
	if !(idxInit < idx28 && idx28 < idxFinal) {
		t.Fatalf("turns out of chronological order: init=%d t28=%d final=%d", idxInit, idx28, idxFinal)
	}
	// Verify rune budget respected (24000 excerpt runes + overhead)
	if rc := utf8.RuneCountInString(prompt); rc > codexRelayMaxHandoverChars+2000 {
		t.Fatalf("prompt exceeded rune budget: %d runes", rc)
	}
}

func TestCodexRelayContinueFailureAndIdempotencyAndInvalidWorkspace(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_DATA_DIR", "")
	codexDir := filepath.Join(tmpHome, ".codex")
	t.Setenv("CODEX_HOME", codexDir)

	projectDir := filepath.Join(tmpHome, "repo")
	_ = os.MkdirAll(projectDir, 0755)
	sessDir := filepath.Join(codexDir, "sessions")
	_ = os.MkdirAll(sessDir, 0755)
	jsonl := strings.Join([]string{
		`{"timestamp":"2026-11-29T02:50:00Z","type":"session_meta","payload":{"id":"sess-err-1","cwd":` + strconv.Quote(projectDir) + `,"source":"cli"}}`,
		`{"timestamp":"2026-11-29T02:50:02Z","type":"response_item","payload":{"type":"message","id":"m1","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(sessDir, "rollout-err.jsonl"), []byte(jsonl), 0644)

	// 1. Upstream SendUserCascadeMessage returns 500 -> handler returns 502 and does NOT save link
	failSend := atomic.Bool{}
	failSend.Store(true)
	var startCalls atomic.Int32
	gate := make(chan struct{})
	useGate := atomic.Bool{}

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/StartCascade"):
			n := startCalls.Add(1)
			if useGate.Load() {
				<-gate
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fmt.Sprintf(`{"cascadeId":"cas-id-%d"}`, n)))
		case strings.HasSuffix(r.URL.Path, "/SendUserCascadeMessage"):
			if failSend.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"upstream failed"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	port, _ := strconv.Atoi(u.Port())

	p := &Proxy{
		activePort:   port,
		activeToken:  "tok",
		mediumClient: upstream.Client(),
	}

	reqBody, _ := json.Marshal(CodexRelayContinueRequest{SessionID: "sess-err-1"})
	failRec := httptest.NewRecorder()
	p.ServeHTTP(failRec, httptest.NewRequest(http.MethodPost, "/gateway/codex-relay/continue", bytes.NewReader(reqBody)))
	if failRec.Code != http.StatusBadGateway {
		t.Fatalf("failed SendUserCascadeMessage status = %d, want 502; body=%s", failRec.Code, failRec.Body.String())
	}
	if links := loadCodexRelayLinks(); len(links) != 0 {
		t.Fatalf("link must NOT be persisted when SendUserCascadeMessage fails, got %+v", links)
	}

	// 2. Explicit invalid workspaceUri returns 400 Bad Request
	badWSBody, _ := json.Marshal(CodexRelayContinueRequest{
		SessionID:    "sess-err-1",
		WorkspaceURI: filepath.Join(tmpHome, "does-not-exist-dir"),
	})
	badWSRec := httptest.NewRecorder()
	p.ServeHTTP(badWSRec, httptest.NewRequest(http.MethodPost, "/gateway/codex-relay/continue", bytes.NewReader(badWSBody)))
	if badWSRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid explicit workspaceUri status = %d, want 400; body=%s", badWSRec.Code, badWSRec.Body.String())
	}

	// 3. Concurrent requests with the same Idempotency-Key deduplicate cleanly (only 1 StartCascade)
	failSend.Store(false)
	startCalls.Store(0)
	useGate.Store(true)

	var wg sync.WaitGroup
	recs := make([]*httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/gateway/codex-relay/continue", bytes.NewReader(reqBody))
			req.Header.Set("Idempotency-Key", "idem-key-abc-123")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			recs[idx] = rec
		}(i)
	}
	time.Sleep(40 * time.Millisecond)
	close(gate)
	wg.Wait()

	if startCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 StartCascade call with shared Idempotency-Key, got %d", startCalls.Load())
	}
	var resp0, resp1 CodexRelayContinueResponse
	_ = json.Unmarshal(recs[0].Body.Bytes(), &resp0)
	_ = json.Unmarshal(recs[1].Body.Bytes(), &resp1)
	if recs[0].Code != http.StatusOK || recs[1].Code != http.StatusOK || resp0.CascadeID != resp1.CascadeID || resp0.CascadeID == "" {
		t.Fatalf("idempotent responses mismatch: r0=(%d %+v) r1=(%d %+v)", recs[0].Code, resp0, recs[1].Code, resp1)
	}
}

func TestCodexRelayOversizedLineSymlinkAndHeaderCacheEviction(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	codexDir := filepath.Join(tmpHome, ".codex")
	t.Setenv("CODEX_HOME", codexDir)

	sessDir := filepath.Join(codexDir, "sessions")
	_ = os.MkdirAll(sessDir, 0755)

	// 1. Oversized (>4MiB) line in JSONL is skipped safely without OOM; normal turns around it survive.
	hugeBlob := strings.Repeat("A", codexRelayMaxLineBytes+64*1024)
	sessionFile := filepath.Join(sessDir, "rollout-huge.jsonl")
	var content strings.Builder
	content.WriteString(`{"timestamp":"2026-11-29T02:50:00Z","type":"session_meta","payload":{"id":"sess-huge-1","source":"cli"}}` + "\n")
	content.WriteString(`{"timestamp":"2026-11-29T02:50:01Z","type":"response_item","payload":{"type":"message","id":"m1","role":"user","content":[{"type":"input_text","text":"before huge line"}]}}` + "\n")
	content.WriteString(`{"timestamp":"2026-11-29T02:50:02Z","type":"response_item","payload":{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"` + hugeBlob + `"}]}}` + "\n")
	content.WriteString(`{"timestamp":"2026-11-29T02:50:03Z","type":"response_item","payload":{"type":"message","id":"m3","role":"assistant","content":[{"type":"output_text","text":"after huge line"}]}}` + "\n")
	if err := os.WriteFile(sessionFile, []byte(content.String()), 0644); err != nil {
		t.Fatalf("write huge session: %v", err)
	}

	// 2. Symlinked .jsonl pointing outside sessions dir must be skipped by discoverCodexSessionFiles.
	outsideFile := filepath.Join(tmpHome, "secret.jsonl")
	_ = os.WriteFile(outsideFile, []byte(`{"timestamp":"2026-11-29T02:50:00Z","type":"session_meta","payload":{"id":"sess-symlink-bad","source":"cli"}}`+"\n"), 0644)
	symlinkPath := filepath.Join(sessDir, "rollout-symlink.jsonl")
	_ = os.Symlink(outsideFile, symlinkPath)

	discovered := discoverCodexSessionFiles(codexDir, true)
	for _, f := range discovered {
		if f.path == symlinkPath {
			t.Fatalf("discoverCodexSessionFiles must skip symlinks, found %s", f.path)
		}
	}

	msgs, err := readCodexSessionMessages(sessionFile)
	if err != nil {
		t.Fatalf("readCodexSessionMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Text != "before huge line" || msgs[1].Text != "after huge line" {
		t.Fatalf("unexpected messages around oversized line: %+v", msgs)
	}

	// 3. Header cache evicts only oldest ~10% instead of wiping all 2000 entries.
	codexHeaderCacheMu.Lock()
	origCache := codexHeaderCache
	origSeq := codexHeaderCacheSeq
	codexHeaderCache = make(map[string]codexHeaderCacheEntry, codexHeaderCacheMaxEntries)
	codexHeaderCacheSeq = 0
	for i := 0; i < codexHeaderCacheMaxEntries; i++ {
		codexHeaderCacheSeq++
		codexHeaderCache[fmt.Sprintf("path-%04d", i)] = codexHeaderCacheEntry{
			sessionID: fmt.Sprintf("s-%04d", i),
			accessSeq: codexHeaderCacheSeq,
		}
	}
	evictOldestCodexHeaderCacheLocked()
	remaining := len(codexHeaderCache)
	_, oldestStillPresent := codexHeaderCache["path-0000"]
	_, newestStillPresent := codexHeaderCache[fmt.Sprintf("path-%04d", codexHeaderCacheMaxEntries-1)]
	codexHeaderCache = origCache
	codexHeaderCacheSeq = origSeq
	codexHeaderCacheMu.Unlock()

	if remaining == 0 || remaining >= codexHeaderCacheMaxEntries {
		t.Fatalf("expected partial eviction of oldest entries, got remaining=%d", remaining)
	}
	if oldestStillPresent || !newestStillPresent {
		t.Fatalf("eviction order wrong: oldestPresent=%v newestPresent=%v", oldestStillPresent, newestStillPresent)
	}
}
