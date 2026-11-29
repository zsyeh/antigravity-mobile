package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"antigravity-mobile/internal/auth"
	"antigravity-mobile/internal/config"
	"antigravity-mobile/internal/relay"
)

// CustomRelayConfigResponse describes the gateway's self-hosted VPS BYO-Relay configuration.
type CustomRelayConfigResponse struct {
	Enabled            bool   `json:"enabled"`
	Mode               string `json:"mode"` // "byo-relay" | "official"
	Endpoint           string `json:"endpoint"`
	PublicURL          string `json:"publicUrl"`
	TokenConfigured    bool   `json:"tokenConfigured"`
	TokenPreview       string `json:"tokenPreview,omitempty"`
	DisableWeb         bool   `json:"disableWeb"`
	EnvFilePath        string `json:"envFilePath"`
	RestartRequired    bool   `json:"restartRequired"`
	EnvOverrideWarning string `json:"envOverrideWarning,omitempty"`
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
	// allowPrivateRelayTestDial is a package-internal test hook permitting loopback/private dials
	// in HandleRelayConfigTest unit tests. Always false in production.
	allowPrivateRelayTestDial bool
	// relayRestartDelay bounds how long HandleRelayConfigRestart waits after flushing the HTTP response.
	relayRestartDelay = 900 * time.Millisecond

	dotEnvKeyRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	htmlTagStripR = regexp.MustCompile(`<[^>]*>`)
)

var relayManagedEnvKeys = []string{
	"MGY_CUSTOM_RELAY_ENDPOINT",
	"MGY_CUSTOM_RELAY_TOKEN",
	"MGY_CUSTOM_RELAY_PUBLIC_URL",
	"MGY_RELAY_DISABLE_WEB",
	"MULTIGRAVITY_RELAY_DISABLE_WEB",
}

// relayEnvFilePath resolves the .env path matching config.LoadDotEnv():
// explicit MULTIGRAVITY_ENV first, then ~/.multigravity/.env, falling back to config.GetDataDir()/.env.
func relayEnvFilePath() string {
	if custom := strings.TrimSpace(os.Getenv("MULTIGRAVITY_ENV")); custom != "" {
		return custom
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".multigravity", ".env")
	}
	return filepath.Join(config.GetDataDir(), ".env")
}

func getGatewayEnvFilePath() string {
	return relayEnvFilePath()
}

func containsControlChars(s string) bool {
	for _, r := range s {
		if r == '\r' || r == '\n' || r == 0 || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func rejectUntrustedLANDevice(w http.ResponseWriter, r *http.Request) bool {
	if dev, ok := auth.DeviceFromContext(r.Context()); ok && dev != nil {
		if strings.HasPrefix(dev.DeviceID, "lan-") {
			writeJSONError(w, "forbidden: relay configuration requires a paired device or local admin", http.StatusForbidden)
			return true
		}
	}
	return false
}

func maskRelayToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	runes := []rune(tok)
	if len(runes) <= 4 {
		return "••••"
	}
	if len(runes) <= 14 {
		return string(runes[:4]) + "••••"
	}
	return string(runes[:10]) + "••••" + string(runes[len(runes)-4:])
}

func normalizeRelayEndpoint(raw string) (string, error) {
	if containsControlChars(raw) {
		return "", fmt.Errorf("中继控制端点包含非法控制字符")
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "wss://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || strings.TrimSpace(u.Hostname()) == "" {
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
	if containsControlChars(raw) {
		return "", fmt.Errorf("公网隧道域名包含非法控制字符")
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || strings.TrimSpace(u.Hostname()) == "" {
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
	for k, vPtr := range updates {
		if containsControlChars(k) || !dotEnvKeyRe.MatchString(k) {
			return fmt.Errorf("invalid .env key: %q", k)
		}
		if vPtr != nil && containsControlChars(*vPtr) {
			return fmt.Errorf("invalid control characters in .env value for key %s", k)
		}
	}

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
					// Deduplicate: keep only the first rewritten occurrence, drop later duplicates.
					if handled[key] {
						continue
					}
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
		"MULTIGRAVITY_RELAY_DISABLE_WEB",
	}
	knownOrder := make(map[string]bool, len(orderedKeys))
	for _, k := range orderedKeys {
		knownOrder[k] = true
	}
	var extraKeys []string
	for k := range updates {
		if !knownOrder[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	orderedKeys = append(orderedKeys, extraKeys...)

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
	_ = os.Chmod(tmpFile, 0600)
	if err := os.Rename(tmpFile, filePath); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
	return nil
}

func isTruthyEnvVal(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func detectRelayEnvOverrideWarning(envMap map[string]string) string {
	var overridden []string
	for _, k := range relayManagedEnvKeys {
		procVal := strings.TrimSpace(os.Getenv(k))
		if procVal == "" {
			continue
		}
		fileVal, inFile := envMap[k]
		if !inFile || strings.TrimSpace(fileVal) != procVal {
			overridden = append(overridden, k)
		}
	}
	if len(overridden) == 0 {
		return ""
	}
	return fmt.Sprintf("进程环境变量 %s 与 .env 配置不一致（可能来自外部 Shell 或 systemd Environment），重启后如仍未生效请检查外部环境变量。", strings.Join(overridden, ", "))
}

// readCustomRelayConfig reads BYO-Relay configuration.
// When dotEnvAuthoritative is true (e.g. after PUT/POST modified .env in this process),
// .env is treated as the sole source of truth so disabling BYO-Relay accurately reports
// enabled=false / mode="official" instead of falling back to stale process env vars.
func readCustomRelayConfigLocked(dotEnvAuthoritative bool) CustomRelayConfigResponse {
	envPath := relayEnvFilePath()
	envMap := parseDotEnvMap(envPath)

	getVal := func(key string) string {
		if v, ok := envMap[key]; ok {
			return strings.TrimSpace(v)
		}
		if dotEnvAuthoritative {
			return ""
		}
		return strings.TrimSpace(os.Getenv(key))
	}

	endpoint := getVal("MGY_CUSTOM_RELAY_ENDPOINT")
	token := getVal("MGY_CUSTOM_RELAY_TOKEN")
	publicURL := getVal("MGY_CUSTOM_RELAY_PUBLIC_URL")

	disableWebRaw := getVal("MGY_RELAY_DISABLE_WEB")
	if disableWebRaw == "" {
		disableWebRaw = getVal("MULTIGRAVITY_RELAY_DISABLE_WEB")
	}
	disableWeb := isTruthyEnvVal(disableWebRaw)

	enabled := endpoint != "" && token != ""
	mode := "official"
	if enabled {
		mode = "byo-relay"
	}

	return CustomRelayConfigResponse{
		Enabled:            enabled,
		Mode:               mode,
		Endpoint:           endpoint,
		PublicURL:          publicURL,
		TokenConfigured:    token != "",
		TokenPreview:       maskRelayToken(token),
		DisableWeb:         disableWeb,
		EnvFilePath:        envPath,
		RestartRequired:    relayConfigRestartPending,
		EnvOverrideWarning: detectRelayEnvOverrideWarning(envMap),
	}
}

func readCustomRelayConfig() CustomRelayConfigResponse {
	return readCustomRelayConfigLocked(relayConfigRestartPending)
}

func readCustomRelayConfigSafe() CustomRelayConfigResponse {
	relayConfigMu.Lock()
	defer relayConfigMu.Unlock()
	return readCustomRelayConfig()
}

// HandleRelayConfig handles GET and PUT/POST /gateway/relay-config.
func (p *Proxy) HandleRelayConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		resp := readCustomRelayConfigSafe()
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	case http.MethodPut, http.MethodPost:
		if rejectUntrustedLANDevice(w, r) {
			return
		}

		var req CustomRelayConfigUpdateRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
			writeJSONError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}

		if containsControlChars(req.Endpoint) || containsControlChars(req.Token) || containsControlChars(req.PublicURL) {
			writeJSONError(w, "配置字段不能包含换行符或控制字符", http.StatusBadRequest)
			return
		}

		relayConfigMu.Lock()
		defer relayConfigMu.Unlock()

		envPath := relayEnvFilePath()
		envMap := parseDotEnvMap(envPath)
		existingToken := strings.TrimSpace(envMap["MGY_CUSTOM_RELAY_TOKEN"])
		if existingToken == "" && !relayConfigRestartPending {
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
			if containsControlChars(tok) {
				writeJSONError(w, "接入令牌包含非法控制字符", http.StatusBadRequest)
				return
			}
			if _, err := relay.PeekTokenClaims(tok); err != nil {
				writeJSONError(w, "无效的中继接入令牌 (MGY_CUSTOM_RELAY_TOKEN): "+err.Error(), http.StatusBadRequest)
				return
			}

			normPub, err := normalizeRelayPublicURL(req.PublicURL)
			if err != nil {
				writeJSONError(w, err.Error(), http.StatusBadRequest)
				return
			}

			if normPub != "" {
				epURL, epErr := url.Parse(normEndpoint)
				pubURL, pubErr := url.Parse(normPub)
				if epErr == nil && pubErr == nil &&
					epURL.Hostname() != "" &&
					strings.EqualFold(epURL.Hostname(), pubURL.Hostname()) {
					writeJSONError(w, "控制端点域名与公网隧道域名不能相同，请使用不同主机名", http.StatusBadRequest)
					return
				}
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
				updates["MULTIGRAVITY_RELAY_DISABLE_WEB"] = nil
			} else {
				updates["MGY_RELAY_DISABLE_WEB"] = nil
				updates["MULTIGRAVITY_RELAY_DISABLE_WEB"] = nil
			}
		}

		if err := upsertDotEnvKeys(envPath, updates); err != nil {
			writeJSONError(w, "写入 .env 失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		relayConfigRestartPending = true
		resp := readCustomRelayConfigLocked(true)
		slog.Info("[RelayConfig] Updated self-hosted VPS relay configuration", "enabled", resp.Enabled, "endpoint", resp.Endpoint, "publicUrl", resp.PublicURL)
		writeWorkflowTemplatesJSON(w, http.StatusOK, resp)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func isBlockedRelayTestIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsUnspecified()
}

func newRelayTestTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 15 * time.Second,
	}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowPrivateRelayTestDial {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid dial address: %w", err)
			}
			cleanHost := strings.Trim(host, "[]")
			if ip := net.ParseIP(cleanHost); ip != nil {
				if isBlockedRelayTestIP(ip) {
					return nil, fmt.Errorf("refusing to probe private or local IP address %s", ip.String())
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, cleanHost)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for host %s", cleanHost)
			}
			for _, ipAddr := range ips {
				if isBlockedRelayTestIP(ipAddr.IP) {
					return nil, fmt.Errorf("refusing to probe private or local address %s for host %s", ipAddr.IP.String(), cleanHost)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		DisableKeepAlives:     true,
	}
}

func summarizeRelayTestErrorBody(body []byte) string {
	s := htmlTagStripR.ReplaceAllString(string(body), " ")
	var b strings.Builder
	b.Grow(200)
	prevSpace := false
	count := 0
	for _, r := range s {
		if r == 0 || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0x7f {
			continue
		}
		if unicode.IsSpace(r) {
			if b.Len() > 0 && !prevSpace {
				b.WriteByte(' ')
				count++
				prevSpace = true
			}
		} else {
			b.WriteRune(r)
			count++
			prevSpace = false
		}
		if count >= 200 {
			return strings.TrimSpace(b.String()) + "..."
		}
	}
	return strings.TrimSpace(b.String())
}

// HandleRelayConfigTest handles POST /gateway/relay-config/test.
// Probes the VPS mgy-relay /healthz endpoint directly from the computer running mgy.
func (p *Proxy) HandleRelayConfigTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if rejectUntrustedLANDevice(w, r) {
		return
	}

	var req CustomRelayTestRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)
	}

	if containsControlChars(req.Endpoint) {
		writeWorkflowTemplatesJSON(w, http.StatusOK, CustomRelayTestResponse{
			OK:    false,
			Error: "中继控制端点包含非法控制字符",
		})
		return
	}

	endpoint := strings.TrimSpace(req.Endpoint)
	if endpoint == "" {
		endpoint = readCustomRelayConfigSafe().Endpoint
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

	transport := newRelayTestTransport()
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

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
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			errMsg = fmt.Sprintf("HTTP %d: 重定向已禁止，请检查中继控制端点 URL", resp.StatusCode)
		} else {
			summary := summarizeRelayTestErrorBody(body)
			if summary != "" {
				errMsg = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, summary)
			} else {
				errMsg = fmt.Sprintf("HTTP %d", resp.StatusCode)
			}
		}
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

func syncRelayEnvFromDotEnv(filePath string) {
	envMap := parseDotEnvMap(filePath)
	for _, k := range relayManagedEnvKeys {
		if v, ok := envMap[k]; ok && strings.TrimSpace(v) != "" {
			_ = os.Setenv(k, strings.TrimSpace(v))
		} else {
			_ = os.Unsetenv(k)
		}
	}
}

// HandleRelayConfigRestart handles POST /gateway/relay-config/restart.
// Triggers a graceful restart of the background gateway service so updated .env values take effect.
func (p *Proxy) HandleRelayConfigRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if rejectUntrustedLANDevice(w, r) {
		return
	}

	restartFn, restartMode := p.selfRestartConfig()

	writeWorkflowTemplatesJSON(w, http.StatusOK, map[string]any{
		"status":      "restarting",
		"restartMode": restartMode,
		"message":     "网关正在重启以加载最新自建中继配置，请稍候 3-5 秒后自动重连。",
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	delay := relayRestartDelay
	envPath := relayEnvFilePath()
	go func() {
		time.Sleep(delay)
		if restartFn != nil {
			syncRelayEnvFromDotEnv(envPath)
			binPath, err := os.Executable()
			if err != nil || strings.TrimSpace(binPath) == "" {
				if len(os.Args) > 0 {
					binPath = os.Args[0]
				}
			}
			slog.Info("[RelayConfig] Triggering graceful restart via selfRestartFn", "mode", restartMode, "binary", binPath)
			restartFn(binPath)
			return
		}

		if runtime.GOOS == "linux" && os.Getenv("INVOCATION_ID") != "" {
			for _, unit := range []string{"multigravity.service", "mgy.service"} {
				if err := exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run(); err == nil {
					slog.Info("[RelayConfig] Restarting systemd user unit", "unit", unit)
					if err := exec.Command("systemctl", "--user", "restart", unit).Start(); err != nil {
						slog.Warn("[RelayConfig] Failed to restart systemd user unit", "unit", unit, "err", err)
						continue
					}
					return
				}
			}
		}

		if os.Getenv("INVOCATION_ID") != "" || os.Getenv("MGY_SUPERVISED") == "1" {
			slog.Info("[RelayConfig] Exiting supervised process to allow supervisor restart with updated .env")
			os.Exit(1)
		}

		slog.Warn("[RelayConfig] No systemd user unit or selfRestartFn available; skipping abrupt exit in interactive session — please restart mgy manually to apply updated .env")
	}()
}
