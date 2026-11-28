package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleRelayConfigCRUDAndTest(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MGY_CUSTOM_RELAY_ENDPOINT", "")
	t.Setenv("MGY_CUSTOM_RELAY_TOKEN", "")
	t.Setenv("MGY_CUSTOM_RELAY_PUBLIC_URL", "")
	t.Setenv("MGY_RELAY_DISABLE_WEB", "")
	relayConfigRestartPending = false

	// Pre-populate unrelated keys in .env to ensure they are preserved.
	dataDir := filepath.Join(tmpHome, ".multigravity")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	envPath := filepath.Join(dataDir, ".env")
	if err := os.WriteFile(envPath, []byte("# existing comment\nPORT=58900\n"), 0600); err != nil {
		t.Fatalf("write env: %v", err)
	}

	p := &Proxy{}

	// 1. Initial GET returns official mode
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/gateway/relay-config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET initial = %d: %s", rec.Code, rec.Body.String())
	}
	var initial CustomRelayConfigResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &initial)
	if initial.Enabled || initial.Mode != "official" {
		t.Fatalf("initial = %+v, want disabled official", initial)
	}

	// 2. PUT enables BYO-Relay and normalizes URLs
	disableWeb := true
	putBody, _ := json.Marshal(CustomRelayConfigUpdateRequest{
		Enabled:    true,
		Endpoint:   "https://ctl.myvps.example.com",
		Token:      "mgyr1.supersecretTOKEN1234",
		PublicURL:  "dev.myvps.example.com/",
		DisableWeb: &disableWeb,
	})
	putRec := httptest.NewRecorder()
	p.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(putBody)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT enable = %d: %s", putRec.Code, putRec.Body.String())
	}
	var enabled CustomRelayConfigResponse
	_ = json.Unmarshal(putRec.Body.Bytes(), &enabled)
	if !enabled.Enabled || enabled.Mode != "byo-relay" || !enabled.TokenConfigured || !enabled.DisableWeb || !enabled.RestartRequired {
		t.Fatalf("enabled = %+v", enabled)
	}
	if enabled.Endpoint != "wss://ctl.myvps.example.com/_mgy_tunnel" {
		t.Fatalf("normalized endpoint = %q", enabled.Endpoint)
	}
	if enabled.PublicURL != "https://dev.myvps.example.com" {
		t.Fatalf("normalized publicUrl = %q", enabled.PublicURL)
	}
	if strings.Contains(enabled.TokenPreview, "supersecret") {
		t.Fatalf("token should be masked, got %q", enabled.TokenPreview)
	}

	// Verify existing .env lines preserved
	rawEnv, _ := os.ReadFile(envPath)
	if !strings.Contains(string(rawEnv), "PORT=58900") || !strings.Contains(string(rawEnv), "# existing comment") {
		t.Fatalf("unrelated .env lines were lost:\n%s", string(rawEnv))
	}

	// 3. PUT update without re-sending token preserves existing token
	putBody2, _ := json.Marshal(CustomRelayConfigUpdateRequest{
		Enabled:   true,
		Endpoint:  "wss://ctl2.myvps.example.com/_mgy_tunnel",
		PublicURL: "https://dev2.myvps.example.com",
	})
	putRec2 := httptest.NewRecorder()
	p.ServeHTTP(putRec2, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(putBody2)))
	if putRec2.Code != http.StatusOK {
		t.Fatalf("PUT keep token = %d: %s", putRec2.Code, putRec2.Body.String())
	}

	// 4. POST /gateway/relay-config/test probes a local mock healthz server
	mockRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","service":"mgy-relay","version":"1.1.0","active_tunnels":2}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockRelay.Close()

	testBody, _ := json.Marshal(CustomRelayTestRequest{Endpoint: mockRelay.URL})
	testRec := httptest.NewRecorder()
	p.ServeHTTP(testRec, httptest.NewRequest(http.MethodPost, "/gateway/relay-config/test", bytes.NewReader(testBody)))
	if testRec.Code != http.StatusOK {
		t.Fatalf("POST test = %d: %s", testRec.Code, testRec.Body.String())
	}
	var testResp CustomRelayTestResponse
	_ = json.Unmarshal(testRec.Body.Bytes(), &testResp)
	if !testResp.OK || testResp.Service != "mgy-relay" || testResp.ActiveTunnels != 2 {
		t.Fatalf("testResp = %+v", testResp)
	}

	// 5. PUT disable removes MGY_CUSTOM_RELAY_* keys
	disBody, _ := json.Marshal(CustomRelayConfigUpdateRequest{Enabled: false})
	disRec := httptest.NewRecorder()
	p.ServeHTTP(disRec, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(disBody)))
	if disRec.Code != http.StatusOK {
		t.Fatalf("PUT disable = %d: %s", disRec.Code, disRec.Body.String())
	}
	var disabled CustomRelayConfigResponse
	_ = json.Unmarshal(disRec.Body.Bytes(), &disabled)
	if disabled.Enabled || disabled.TokenConfigured || disabled.Endpoint != "" {
		t.Fatalf("disabled = %+v", disabled)
	}
}
