package notifier

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"antigravity-mobile/internal/config"
)

// FeishuClient dispatches notifications to a Feishu (Lark) custom bot webhook.
type FeishuClient struct {
	webhookURL string
	secret     string
	httpClient *http.Client
	prefsFn    func() FeishuAlertPreferences
	nowFn      func() time.Time
}

// NewFeishuClient constructs a Feishu webhook client from NotificationConfig.
// Returns nil when no webhook URL is configured.
func NewFeishuClient(cfg config.NotificationConfig, prefsFn func() FeishuAlertPreferences) *FeishuClient {
	webhook := strings.TrimSpace(cfg.FeishuWebhook)
	if webhook == "" {
		return nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxyRaw := strings.TrimSpace(cfg.FeishuProxy); proxyRaw != "" {
		if proxyURL, err := url.Parse(proxyRaw); err == nil && proxyURL.Scheme != "" && proxyURL.Host != "" {
			transport.Proxy = http.ProxyURL(proxyURL)
		}
	}
	return &FeishuClient{
		webhookURL: webhook,
		secret:     strings.TrimSpace(cfg.FeishuSecret),
		httpClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
		},
		prefsFn: prefsFn,
		nowFn:   time.Now,
	}
}

// IsConfigured reports whether this client has a non-empty webhook URL.
func (c *FeishuClient) IsConfigured() bool {
	return c != nil && c.webhookURL != ""
}

// RedactFeishuWebhook returns a log-safe version of a Feishu webhook URL.
func RedactFeishuWebhook(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return config.RedactFCMKey(raw)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 {
		last := parts[len(parts)-1]
		if len(last) > 6 {
			parts[len(parts)-1] = last[:3] + "..." + last[len(last)-3:]
		} else {
			parts[len(parts)-1] = "***"
		}
	}
	return fmt.Sprintf("%s://%s/%s", u.Scheme, u.Host, strings.Join(parts, "/"))
}

// resolvePayloadAlertKind determines the normalized alert kind for Feishu filtering.
func resolvePayloadAlertKind(payload PushPayload) string {
	if k := strings.ToLower(strings.TrimSpace(payload.AlertKind)); k != "" {
		return k
	}
	switch strings.ToLower(strings.TrimSpace(payload.Category)) {
	case "antigravity_action", "antigravity_action_high", "antigravity_proceed":
		return AlertKindApproval
	case "antigravity_complete":
		return AlertKindTaskCompleted
	case "antigravity_error":
		return AlertKindTaskFailed
	case "task_stall_alert":
		return AlertKindTaskStall
	case "cache_miss_alert":
		return AlertKindCacheMiss
	case "quota_alert":
		return AlertKindQuotaLow
	case "cockpit_alert", "system_alert":
		return AlertKindSystemAlert
	default:
		return AlertKindSystemAlert
	}
}

// computeFeishuSign implements Feishu custom bot webhook HMAC-SHA256 signing:
// key = fmt.Sprintf("%d\n%s", timestamp, secret), message = "".
func computeFeishuSign(timestamp int64, secret string) (string, string) {
	ts := strconv.FormatInt(timestamp, 10)
	stringToSign := ts + "\n" + secret
	mac := hmac.New(sha256.New, []byte(stringToSign))
	return ts, base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// Send formats and sends a PushPayload to Feishu if allowed by current FeishuAlertPreferences.
func (c *FeishuClient) Send(ctx context.Context, payload PushPayload) error {
	if !c.IsConfigured() {
		return nil
	}
	// Never forward silent mobile control pushes (e.g. dismiss_approval).
	if payload.Silent {
		return nil
	}
	if c.prefsFn != nil {
		prefs := c.prefsFn()
		if !prefs.Allows(resolvePayloadAlertKind(payload)) {
			return nil
		}
	}

	title := strings.TrimSpace(payload.Title)
	body := strings.TrimSpace(payload.Body)
	if payload.Localize != nil {
		if lt, lb := payload.Localize("zh"); strings.TrimSpace(lt) != "" || strings.TrimSpace(lb) != "" {
			title = strings.TrimSpace(lt)
			body = strings.TrimSpace(lb)
		}
	}
	if title == "" && body == "" {
		return nil
	}

	prefix := "[Multigravity]"
	if gw := strings.TrimSpace(payload.GatewayName); gw != "" {
		prefix = fmt.Sprintf("[Multigravity · %s]", gw)
	}
	var lines []string
	if title != "" {
		lines = append(lines, prefix+" "+title)
	} else {
		lines = append(lines, prefix)
	}
	if body != "" {
		lines = append(lines, body)
	}
	return c.sendRawText(ctx, strings.Join(lines, "\n"))
}

// SendTest dispatches an immediate test message to verify webhook connectivity and signing,
// bypassing category filters (but requiring the webhook to be configured).
func (c *FeishuClient) SendTest(ctx context.Context, gatewayName string) error {
	if !c.IsConfigured() {
		return fmt.Errorf("feishu webhook not configured on gateway")
	}
	prefix := "[Multigravity]"
	if gw := strings.TrimSpace(gatewayName); gw != "" {
		prefix = fmt.Sprintf("[Multigravity · %s]", gw)
	}
	now := c.nowFn().Format("2006-01-02 15:04:05")
	text := fmt.Sprintf("%s 飞书异常推送测试成功\n网关推送链路正常，可在 App / Web 设置页随时调整各分类的飞书推送开关。\n时间：%s", prefix, now)
	return c.sendRawText(ctx, text)
}

type feishuWebhookRequest struct {
	MsgType   string            `json:"msg_type"`
	Content   feishuTextContent `json:"content"`
	Timestamp string            `json:"timestamp,omitempty"`
	Sign      string            `json:"sign,omitempty"`
}

type feishuTextContent struct {
	Text string `json:"text"`
}

type feishuWebhookResponse struct {
	Code          int    `json:"code"`
	Msg           string `json:"msg"`
	StatusCode    int    `json:"StatusCode"`
	StatusMessage string `json:"StatusMessage"`
}

func (c *FeishuClient) sendRawText(ctx context.Context, text string) error {
	reqBody := feishuWebhookRequest{
		MsgType: "text",
		Content: feishuTextContent{Text: text},
	}
	if c.secret != "" {
		now := time.Now()
		if c.nowFn != nil {
			now = c.nowFn()
		}
		ts, sign := computeFeishuSign(now.Unix(), c.secret)
		reqBody.Timestamp = ts
		reqBody.Sign = sign
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("marshal feishu payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webhookURL, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("build feishu request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("feishu webhook request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("feishu webhook returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed feishuWebhookResponse
	if len(respBytes) > 0 && json.Unmarshal(respBytes, &parsed) == nil {
		if parsed.Code != 0 {
			return fmt.Errorf("feishu webhook error code %d: %s", parsed.Code, parsed.Msg)
		}
		if parsed.StatusCode != 0 {
			return fmt.Errorf("feishu webhook status %d: %s", parsed.StatusCode, parsed.StatusMessage)
		}
	}
	return nil
}
