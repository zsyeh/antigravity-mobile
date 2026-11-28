package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCodexRelayListDetailAndContinue(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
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

	// B. GET /gateway/codex-relay/session?id=sess-main-1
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
	if !strings.Contains(sentText, "BLE MTU") || !strings.Contains(sentText, "请顺便补上单元测试") {
		t.Fatalf("handover prompt missing expected content: %s", sentText)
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
}
