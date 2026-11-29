package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"antigravity-mobile/internal/auth"
	"antigravity-mobile/internal/relay"
)

func mustSignTestRelayToken(t *testing.T, domain string) string {
	t.Helper()
	tok, err := relay.SignToken("test-relay-secret-32-bytes-minimum", relay.TokenClaims{
		Version:   1,
		ShortID:   "a1b2c3d4",
		OwnerHash: "0123456789abcdef0123456789abcdef",
		Domain:    domain,
		IssuedAt:  time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("SignToken failed: %v", err)
	}
	return tok
}

func resetRelayTestState(t *testing.T) {
	t.Helper()
	prevPending := relayConfigRestartPending
	prevAllowPrivate := allowPrivateRelayTestDial
	prevDelay := relayRestartDelay
	relayConfigRestartPending = false
	allowPrivateRelayTestDial = false
	t.Cleanup(func() {
		relayConfigRestartPending = prevPending
		allowPrivateRelayTestDial = prevAllowPrivate
		relayRestartDelay = prevDelay
	})
}

func TestHandleRelayConfigCRUDAndTest(t *testing.T) {
	resetRelayTestState(t)
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_ENV", "")
	t.Setenv("MGY_CUSTOM_RELAY_ENDPOINT", "")
	t.Setenv("MGY_CUSTOM_RELAY_TOKEN", "")
	t.Setenv("MGY_CUSTOM_RELAY_PUBLIC_URL", "")
	t.Setenv("MGY_RELAY_DISABLE_WEB", "")
	t.Setenv("MULTIGRAVITY_RELAY_DISABLE_WEB", "")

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
	validToken := mustSignTestRelayToken(t, "dev.myvps.example.com")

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
		Token:      validToken,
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
	if enabled.TokenPreview == validToken || !strings.Contains(enabled.TokenPreview, "••••") {
		t.Fatalf("token should be masked, got %q", enabled.TokenPreview)
	}

	// Verify existing .env lines preserved and permissions are 0600
	fi, err := os.Stat(envPath)
	if err != nil {
		t.Fatalf("stat .env: %v", err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf(".env perm = %o, want 0600", fi.Mode().Perm())
	}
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

	// 4. POST /gateway/relay-config/test probes a local mock healthz server (with test hook enabled)
	allowPrivateRelayTestDial = true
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
	if disabled.Enabled || disabled.TokenConfigured || disabled.Endpoint != "" || disabled.Mode != "official" {
		t.Fatalf("disabled = %+v", disabled)
	}
}

func TestRelayConfigSecurityValidations(t *testing.T) {
	resetRelayTestState(t)
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_ENV", "")
	p := &Proxy{}
	validToken := mustSignTestRelayToken(t, "dev.example.com")

	// 1. maskRelayToken must not panic on short or UTF-8 strings
	for _, tok := range []string{"", "a", "ab", "abcd", "你好", "12345", "12345678901234567890"} {
		got := maskRelayToken(tok)
		if tok != "" && !strings.Contains(got, "••••") {
			t.Fatalf("maskRelayToken(%q) = %q, want masked", tok, got)
		}
	}

	// 2. Reject control chars / newline injection in PUT
	for _, tc := range []CustomRelayConfigUpdateRequest{
		{Enabled: true, Endpoint: "wss://ctl.example.com\nMGY_AUTH_DISABLED=1", Token: validToken},
		{Enabled: true, Endpoint: "wss://ctl.example.com", Token: validToken + "\r\nFOO=bar"},
		{Enabled: true, Endpoint: "wss://ctl.example.com", Token: validToken, PublicURL: "https://dev.example.com\x00evil"},
	} {
		b, _ := json.Marshal(tc)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(b)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("control-char injection payload returned %d, want 400; body=%s", rec.Code, rec.Body.String())
		}
	}

	// 3. Reject control chars directly inside upsertDotEnvKeys
	badVal := "abc\ndef"
	if err := upsertDotEnvKeys(filepath.Join(tmpHome, ".env"), map[string]*string{"GOOD_KEY": &badVal}); err == nil {
		t.Fatalf("expected upsertDotEnvKeys to reject newline in value")
	}
	goodVal := "ok"
	if err := upsertDotEnvKeys(filepath.Join(tmpHome, ".env"), map[string]*string{"BAD\nKEY": &goodVal}); err == nil {
		t.Fatalf("expected upsertDotEnvKeys to reject invalid key")
	}

	// 4. Reject invalid token claims via relay.PeekTokenClaims
	badTokBody, _ := json.Marshal(CustomRelayConfigUpdateRequest{
		Enabled:  true,
		Endpoint: "wss://ctl.example.com/_mgy_tunnel",
		Token:    "mgyr1.not-valid-base64-payload",
	})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(badTokBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid token returned %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// 5. Reject controlHost == publicHost
	sameHostBody, _ := json.Marshal(CustomRelayConfigUpdateRequest{
		Enabled:   true,
		Endpoint:  "wss://same.example.com/_mgy_tunnel",
		Token:     validToken,
		PublicURL: "https://SAME.EXAMPLE.COM",
	})
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(sameHostBody)))
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("same host returned %d, want 400; body=%s", rec2.Code, rec2.Body.String())
	}

	// 6. Deduplicate duplicate keys in .env
	dupEnvPath := filepath.Join(tmpHome, ".multigravity", ".env")
	_ = os.MkdirAll(filepath.Dir(dupEnvPath), 0700)
	_ = os.WriteFile(dupEnvPath, []byte("MGY_CUSTOM_RELAY_ENDPOINT=wss://old1\nOTHER=1\nMGY_CUSTOM_RELAY_ENDPOINT=wss://old2\n"), 0600)
	newEP := "wss://new.example.com/_mgy_tunnel"
	if err := upsertDotEnvKeys(dupEnvPath, map[string]*string{"MGY_CUSTOM_RELAY_ENDPOINT": &newEP}); err != nil {
		t.Fatalf("upsertDotEnvKeys: %v", err)
	}
	raw, _ := os.ReadFile(dupEnvPath)
	if strings.Count(string(raw), "MGY_CUSTOM_RELAY_ENDPOINT=") != 1 {
		t.Fatalf("expected deduplicated single key, got:\n%s", string(raw))
	}
}

func TestRelayConfigRejectsLANDevices(t *testing.T) {
	resetRelayTestState(t)
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	p := &Proxy{}

	lanCtx := context.WithValue(context.Background(), auth.DeviceContextKey, &auth.PairedDevice{
		DeviceID: "lan-192.168.1.42",
	})
	pairedCtx := context.WithValue(context.Background(), auth.DeviceContextKey, &auth.PairedDevice{
		DeviceID: "dev-iphone-1",
	})

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPut, "/gateway/relay-config", `{"enabled":false}`},
		{http.MethodPost, "/gateway/relay-config", `{"enabled":false}`},
		{http.MethodPost, "/gateway/relay-config/test", `{"endpoint":"https://example.com"}`},
		{http.MethodPost, "/gateway/relay-config/restart", `{}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)).WithContext(lanCtx)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("LAN device %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Paired device is allowed to PUT disable
	req := httptest.NewRequest(http.MethodPut, "/gateway/relay-config", strings.NewReader(`{"enabled":false}`)).WithContext(pairedCtx)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("paired device PUT = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRelayConfigTestSSRFRedirectAndBodySummary(t *testing.T) {
	resetRelayTestState(t)
	p := &Proxy{}

	// 1. SSRF protection blocks loopback when allowPrivateRelayTestDial is false
	mockLocal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer mockLocal.Close()

	body, _ := json.Marshal(CustomRelayTestRequest{Endpoint: mockLocal.URL})
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/gateway/relay-config/test", bytes.NewReader(body)))
	var ssrfResp CustomRelayTestResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &ssrfResp)
	if ssrfResp.OK || !strings.Contains(ssrfResp.Error, "private or local") {
		t.Fatalf("expected SSRF block on loopback, got %+v", ssrfResp)
	}

	// 2. Redirects are not followed (302 returns OK=false)
	allowPrivateRelayTestDial = true
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, mockLocal.URL+"/healthz", http.StatusFound)
	}))
	defer redirectSrv.Close()

	body2, _ := json.Marshal(CustomRelayTestRequest{Endpoint: redirectSrv.URL})
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/gateway/relay-config/test", bytes.NewReader(body2)))
	var redirResp CustomRelayTestResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &redirResp)
	if redirResp.OK || redirResp.StatusCode != http.StatusFound {
		t.Fatalf("expected redirect to be blocked with status 302, got %+v", redirResp)
	}

	// 3. Large HTML error response is sanitized and capped cleanly
	hugeHTML := "<html><body><h1>Bad Gateway</h1><p>" + strings.Repeat("error detail ", 500) + "</p></body></html>"
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(hugeHTML))
	}))
	defer errSrv.Close()

	body3, _ := json.Marshal(CustomRelayTestRequest{Endpoint: errSrv.URL})
	rec3 := httptest.NewRecorder()
	p.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/gateway/relay-config/test", bytes.NewReader(body3)))
	var errResp CustomRelayTestResponse
	_ = json.Unmarshal(rec3.Body.Bytes(), &errResp)
	if errResp.OK || len([]rune(errResp.Error)) > 230 || strings.Contains(errResp.Error, "<html>") {
		t.Fatalf("expected sanitized short error summary, got len=%d err=%q", len([]rune(errResp.Error)), errResp.Error)
	}
}

func TestRelayConfigDisableAuthoritativeAndEnvOverrideWarning(t *testing.T) {
	resetRelayTestState(t)
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_ENV", "")
	t.Setenv("MULTIGRAVITY_DATA_DIR", filepath.Join(tmpHome, "custom-data-dir"))

	// Verify relayEnvFilePath matches config.LoadDotEnv() (~/.multigravity/.env, not MULTIGRAVITY_DATA_DIR/.env)
	wantEnvPath := filepath.Join(tmpHome, ".multigravity", ".env")
	if got := relayEnvFilePath(); got != wantEnvPath {
		t.Fatalf("relayEnvFilePath() = %q, want %q", got, wantEnvPath)
	}

	validToken := mustSignTestRelayToken(t, "dev.example.com")
	t.Setenv("MGY_CUSTOM_RELAY_ENDPOINT", "wss://stale.example.com/_mgy_tunnel")
	t.Setenv("MGY_CUSTOM_RELAY_TOKEN", validToken)
	t.Setenv("MULTIGRAVITY_RELAY_DISABLE_WEB", "1")

	p := &Proxy{}

	// Initial GET sees process env + envOverrideWarning
	rec0 := httptest.NewRecorder()
	p.ServeHTTP(rec0, httptest.NewRequest(http.MethodGet, "/gateway/relay-config", nil))
	var before CustomRelayConfigResponse
	_ = json.Unmarshal(rec0.Body.Bytes(), &before)
	if !before.Enabled || !before.DisableWeb || before.EnvOverrideWarning == "" {
		t.Fatalf("before = %+v, want enabled=true disableWeb=true envOverrideWarning!=empty", before)
	}

	// PUT disable must report enabled=false, mode="official" (NOT stale os.Getenv!) and keep envOverrideWarning
	disableWeb := false
	disBody, _ := json.Marshal(CustomRelayConfigUpdateRequest{
		Enabled:    false,
		DisableWeb: &disableWeb,
	})
	rec1 := httptest.NewRecorder()
	p.ServeHTTP(rec1, httptest.NewRequest(http.MethodPut, "/gateway/relay-config", bytes.NewReader(disBody)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("PUT disable = %d: %s", rec1.Code, rec1.Body.String())
	}
	var after CustomRelayConfigResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &after)
	if after.Enabled || after.Mode != "official" || after.Endpoint != "" || after.TokenConfigured || after.DisableWeb {
		t.Fatalf("after disable = %+v, want enabled=false mode=official", after)
	}
	if after.EnvOverrideWarning == "" {
		t.Fatalf("expected envOverrideWarning when process env still has stale MGY_CUSTOM_RELAY_*")
	}

	// Subsequent GET before restart still reports official mode authoritatively from .env
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/gateway/relay-config", nil))
	var afterGet CustomRelayConfigResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &afterGet)
	if afterGet.Enabled || afterGet.Mode != "official" {
		t.Fatalf("GET after disable = %+v, want enabled=false mode=official", afterGet)
	}
}

func TestRelayConfigRestartCallsSelfRestartAndSyncsEnv(t *testing.T) {
	resetRelayTestState(t)
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("MULTIGRAVITY_ENV", "")
	t.Setenv("MGY_CUSTOM_RELAY_ENDPOINT", "wss://stale.example.com/_mgy_tunnel")
	relayRestartDelay = 10 * time.Millisecond

	// Write empty .env so syncRelayEnvFromDotEnv should unset stale MGY_CUSTOM_RELAY_ENDPOINT
	envPath := relayEnvFilePath()
	_ = os.MkdirAll(filepath.Dir(envPath), 0700)
	_ = os.WriteFile(envPath, []byte("PORT=58900\n"), 0600)

	restarted := make(chan string, 1)
	p := &Proxy{}
	p.SetSelfRestartFunc(func(binaryPath string) {
		restarted <- binaryPath
	}, "exec")

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/gateway/relay-config/restart", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST restart = %d: %s", rec.Code, rec.Body.String())
	}

	select {
	case bin := <-restarted:
		if bin == "" {
			t.Fatalf("expected non-empty binaryPath passed to selfRestartFn")
		}
		if got := os.Getenv("MGY_CUSTOM_RELAY_ENDPOINT"); got != "" {
			t.Fatalf("expected stale MGY_CUSTOM_RELAY_ENDPOINT to be unset before exec, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for selfRestartFn")
	}
}
