package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"antigravity-mobile/internal/config"
)

// CustomRelayConfigResponse describes the gateway's self-hosted VPS BYO-Relay configuration.
type CustomRelayConfigResponse struct {
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode"` // "byo-relay" | "official"
	Endpoint        string `json:"endpoint"`
	PublicURL       string `json:"publicUrl"`
	TokenConfigured bool   `json:"tokenConfigured"`
	TokenPreview    string `json:"tokenPreview,omitempty"`
	DisableWeb      bool   `json:"disableWeb"`
	EnvFilePath     string `json:"envFilePath"`
	RestartRequired bool   `json:"restartRequired"`
}

// CustomRelayConfigUpdateRequest updates ~/.multigravity/.env BYO-Relay keys.
type CustomRelayConfigUpdateRequest struct {
	Enabled    bool   `json:"enabled"`
	Endpoint   string `json:"endpoint"`
	Token      string `json:"token,omitempty"`
	PublicURL  string `json:"publicUrl,omitempty"`
	DisableWeb *bool  `json:"disableWeb,omitempty"`
}

// CustomRelayTestRequest tests connectivity to a self-hosted mgy-relay VPS control endpoint.
type CustomRelayTestRequest struct {
	Endpoint string `json:"endpoint,omitempty"`
}

// CustomRelayTestResponse reports health probe results from the VPS mgy-relay /healthz endpoint.
type CustomRelayTestResponse struct {
	OK            bool   `json:"ok"`
	HealthURL     string `json:"healthUrl,omitempty"`
	StatusCode    int    `json:"statusCode,omitempty"`
	LatencyMs     int64  `json:"latencyMs,omitempty"`
	Service       string `json:"service,omitempty"`
	Version       string `json:"version,omitempty"`
	ActiveTunnels int    `json:"activeTunnels,omitempty"`
	Error         string `json:"error,omitempty"`
}

var (
	relayConfigMu sync.Mutex
	// relayConfigRestartPending tracks whether .env was modified since gateway start.
	relayConfigRestartPending bool
)

func getGatewayEnvFilePath() string {
	return filepath.Join(config.GetDataDir(), ".env")
}

func maskRelayToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	if len(tok) <= 14 {
		return tok[:4] + "••••"
	}
	return tok[:10] + "••••" + tok[len(tok)-4:]
}

func normalizeRelayEndpoint(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "wss://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("无效的中继控制端点 URL: %s", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("中继控制端点协议必须为 wss:// 或 ws://")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/_mgy_tunnel"
	}
	return u.String(), nil
}

func normalizeRelayPublicURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("无效的公网隧道域名 URL: %s", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("公网隧道域名协议必须为 https:// 或 http://")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func relayHealthURLFromEndpoint(endpoint string) (string, error) {
	norm, err := normalizeRelayEndpoint(endpoint)
	if err != nil || norm == "" {
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("请先填写中继控制端点")
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(u.Scheme, "ws") {
		u.Scheme = "http"
	} else {
		u.Scheme = "https"
	}
	u.Path = "/healthz"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func parseDotEnvMap(filePath string) map[string]string {
	res := make(map[string]string)
	f, err := os.Open(filePath)
	if err != nil {
		return res
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key != "" {
			res[key] = val
		}
	}
	return res
}

func upsertDotEnvKeys(filePath string, updates map[string]*string) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
		return err
	}
	var lines []string
	if raw, err := os.ReadFile(filePath); err == nil {
		lines = strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		// Drop trailing empty line from split so we don't accumulate blank lines
		for len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
	}

	handled := make(map[string]bool, len(updates))
	out := make([]string, 0, len(lines)+len(updates))

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			candidate := strings.TrimPrefix(trimmed, "export ")
			if eq := strings.IndexByte(candidate, '='); eq > 0 {
				key := strings.TrimSpace(candidate[:eq])
				if valPtr, ok := updates[key]; ok {
					handled[key] = true
					if valPtr != nil {
						out = append(out, fmt.Sprintf("%s=%s", key, *valPtr))
					}
					// If valPtr == nil, omit line (delete key)
					continue
				}
			}
		}
		out = append(out, line)
	}

	orderedKeys := []string{
		"MGY_CUSTOM_RELAY_ENDPOINT",
		"MGY_CUSTOM_RELAY_TOKEN",
		"MGY_CUSTOM_RELAY_PUBLIC_URL",
		"MGY_RELAY_DISABLE_WEB",
	}
	appendedHeader := false
	for _, k := range orderedKeys {
		valPtr, ok := updates[k]
		if !ok || handled[k] || valPtr == nil {
			continue
		}
		if !appendedHeader {
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, "# Self-hosted VPS BYO-Relay (configured via Multigravity App)")
			appendedHeader = true
		}
		out = append(out, fmt.Sprintf("%s=%s", k, *valPtr))
	}

	content := strings.Join(out, "\n") + "\n"
	tmpFile := fmt.Sprintf("%s.tmp.%d", filePath, time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, []byte(content), 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpFile, filePath); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
	return nil
}

func readCustomRelayConfig() CustomRelayConfigResponse {
	envPath := getGatewayEnvFilePath()
	envMap := parseDotEnvMap(envPath)

	getVal := func(key string) string {
		if v, ok := envMap[key]; ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(os.Getenv(key))
	}

	endpoint := getVal("MGY_CUSTOM_RELAY_ENDPOINT")
	token := getVal("MGY_CUSTOM_RELAY_TOKEN")
	publicURL := getVal("MGY_CUSTOM_RELAY_PUBLIC_URL")
	disableWebRaw := strings.ToLower(getVal("MGY_RELAY_DISABLE_WEB"))
	disableWeb := disableWebRaw == "1" || disableWebRaw == "true" || disableWebRaw == "yes"

	enabled := endpoint != "" && token != ""
	mode := "official"
	if enabled {
		mode = "byo-relay"
	}

	return CustomRelayConfigResponse{
		Enabled:         enabled,
		Mode:            mode,
		Endpoint:        endpoint,
		PublicURL:       publicURL,
		TokenConfigured: token != "",
		TokenPreview:    maskRelayToken(token),
		DisableWeb:      disableWeb,
		EnvFilePath:     envPath,
		RestartRequired: relayConfigRestartPending,
	}
}

// HandleRelayConfig handles GET and PUT/POST /gateway/relay-config.
func (p *Proxy) HandleRelayConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		relayConfigMu.Lock()
		resp := readCustomRelayConfig()
		relayConfigMu.Unlock()
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	case http.MethodPut, http.MethodPost:
		var req CustomRelayConfigUpdateRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
			writeJSONError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}

		relayConfigMu.Lock()
		defer relayConfigMu.Unlock()

		envPath := getGatewayEnvFilePath()
		envMap := parseDotEnvMap(envPath)
		existingToken := strings.TrimSpace(envMap["MGY_CUSTOM_RELAY_TOKEN"])
		if existingToken == "" {
			existingToken = strings.TrimSpace(os.Getenv("MGY_CUSTOM_RELAY_TOKEN"))
		}

		updates := make(map[string]*string)
		if req.Enabled {
			normEndpoint, err := normalizeRelayEndpoint(req.Endpoint)
			if err != nil {
				writeJSONError(w, err.Error(), http.StatusBadRequest)
				return
			}
			if normEndpoint == "" {
				writeJSONError(w, "启用自建 VPS 中继时必须填写控制端点 (MGY_CUSTOM_RELAY_ENDPOINT)", http.StatusBadRequest)
				return
			}

			tok := strings.TrimSpace(req.Token)
			if tok == "" {
				tok = existingToken
			}
			if tok == "" {
				writeJSONError(w, "启用自建 VPS 中继时必须填写接入令牌 (MGY_CUSTOM_RELAY_TOKEN)", http.StatusBadRequest)
				return
			}

			normPub, err := normalizeRelayPublicURL(req.PublicURL)
			if err != nil {
				writeJSONError(w, err.Error(), http.StatusBadRequest)
				return
			}

			updates["MGY_CUSTOM_RELAY_ENDPOINT"] = &normEndpoint
			updates["MGY_CUSTOM_RELAY_TOKEN"] = &tok
			if normPub != "" {
				updates["MGY_CUSTOM_RELAY_PUBLIC_URL"] = &normPub
			} else {
				updates["MGY_CUSTOM_RELAY_PUBLIC_URL"] = nil
			}
		} else {
			updates["MGY_CUSTOM_RELAY_ENDPOINT"] = nil
			updates["MGY_CUSTOM_RELAY_TOKEN"] = nil
			updates["MGY_CUSTOM_RELAY_PUBLIC_URL"] = nil
		}

		if req.DisableWeb != nil {
			if *req.DisableWeb {
				one := "1"
				updates["MGY_RELAY_DISABLE_WEB"] = &one
			} else {
				updates["MGY_RELAY_DISABLE_WEB"] = nil
			}
		}

		if err := upsertDotEnvKeys(envPath, updates); err != nil {
			writeJSONError(w, "写入 .env 失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		relayConfigRestartPending = true
		resp := readCustomRelayConfig()
		slog.Info("[RelayConfig] Updated self-hosted VPS relay configuration", "enabled", resp.Enabled, "endpoint", resp.Endpoint, "publicUrl", resp.PublicURL)
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleRelayConfigTest handles POST /gateway/relay-config/test.
// Probes the VPS mgy-relay /healthz endpoint directly from the computer running mgy.
func (p *Proxy) HandleRelayConfigTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req CustomRelayTestRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)
	}

	endpoint := strings.TrimSpace(req.Endpoint)
	if endpoint == "" {
		relayConfigMu.Lock()
		endpoint = readCustomRelayConfig().Endpoint
		relayConfigMu.Unlock()
	}

	healthURL, err := relayHealthURLFromEndpoint(endpoint)
	if err != nil {
		writeWorkflowTemplatesJSON(w, http.StatusOK, CustomRelayTestResponse{
			OK:    false,
			Error: err.Error(),
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	probeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
	if err != nil {
		writeWorkflowTemplatesJSON(w, http.StatusOK, CustomRelayTestResponse{
			OK:        false,
			HealthURL: healthURL,
			Error:     err.Error(),
		})
		return
	}

	httpClient := &http.Client{Timeout: 8 * time.Second}
	start := time.Now()
	resp, err := httpClient.Do(probeReq)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		writeWorkflowTemplatesJSON(w, http.StatusOK, CustomRelayTestResponse{
			OK:        false,
			HealthURL: healthURL,
			LatencyMs: latencyMs,
			Error:     err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	var parsed struct {
		Status        string `json:"status"`
		Service       string `json:"service"`
		Version       string `json:"version"`
		ActiveTunnels int    `json:"active_tunnels"`
	}
	_ = json.Unmarshal(body, &parsed)

	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	errMsg := ""
	if !ok {
		errMsg = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	writeWorkflowTemplatesJSON(w, http.StatusOK, CustomRelayTestResponse{
		OK:            ok,
		HealthURL:     healthURL,
		StatusCode:    resp.StatusCode,
		LatencyMs:     latencyMs,
		Service:       parsed.Service,
		Version:       parsed.Version,
		ActiveTunnels: parsed.ActiveTunnels,
		Error:         errMsg,
	})
}

// HandleRelayConfigRestart handles POST /gateway/relay-config/restart.
// Triggers a graceful restart of the background gateway service so updated .env values take effect.
func (p *Proxy) HandleRelayConfigRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	writeWorkflowTemplatesJSON(w, http.StatusOK, map[string]any{
		"status":  "restarting",
		"message": "网关正在重启以加载最新自建中继配置，请稍候 3-5 秒后自动重连。",
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	go func() {
		time.Sleep(450 * time.Millisecond)
		if runtime.GOOS == "linux" {
			for _, unit := range []string{"multigravity.service", "mgy.service"} {
				if err := exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run(); err == nil {
					slog.Info("[RelayConfig] Restarting systemd user unit", "unit", unit)
					_ = exec.Command("systemctl", "--user", "restart", unit).Start()
					return
				}
			}
		}
		// Fallback: exit with non-zero status so systemd/launchd/supervisor Restart=on-failure brings mgy back with fresh .env.
		slog.Info("[RelayConfig] Exiting process to allow supervisor restart with updated .env")
		os.Exit(1)
	}()
}
