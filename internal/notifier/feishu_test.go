package notifier

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"antigravity-mobile/internal/config"
	"antigravity-mobile/internal/proxy"
)

func TestComputeFeishuSignMatchesSpec(t *testing.T) {
	ts := int64(1732944000)
	secret := "test-feishu-secret-123"
	gotTS, gotSign := computeFeishuSign(ts, secret)
	if gotTS != "1732944000" {
		t.Fatalf("ts = %q, want 1732944000", gotTS)
	}
	mac := hmac.New(sha256.New, []byte("1732944000\n"+secret))
	wantSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if gotSign != wantSign {
		t.Fatalf("sign = %q, want %q", gotSign, wantSign)
	}
}

func TestAlertPreferencesStore_FeishuPartialPatchAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notification_prefs.json")
	store := NewAlertPreferencesStore(path)

	initial := store.Get()
	if !initial.Feishu.Enabled || !initial.Feishu.SystemAlert || !initial.Feishu.TaskFailed || !initial.Feishu.QuotaAnomaly || !initial.Feishu.QuotaLow {
		t.Fatalf("expected anomaly alerts enabled by default on Feishu, got %+v", initial.Feishu)
	}
	if initial.Feishu.TaskCompleted || initial.Feishu.Approval || initial.Feishu.QuotaBonusReset {
		t.Fatalf("expected routine alerts disabled by default on Feishu, got %+v", initial.Feishu)
	}

	bTrue := true
	bFalse := false
	updated, err := store.Update(AlertPreferencesPatch{
		Feishu: &FeishuAlertPreferencesPatch{
			TaskCompleted: &bTrue,
			QuotaLow:      &bFalse,
		},
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if !updated.Feishu.TaskCompleted || updated.Feishu.QuotaLow {
		t.Fatalf("unexpected updated Feishu prefs: %+v", updated.Feishu)
	}
	// Unmentioned fields must retain their defaults.
	if !updated.Feishu.SystemAlert || !updated.Feishu.TaskFailed || !updated.TaskCompletion {
		t.Fatalf("partial patch clobbered unrelated fields: %+v", updated)
	}

	// Reload from disk to verify persistence.
	reloaded := NewAlertPreferencesStore(path).Get()
	if !reloaded.Feishu.TaskCompleted || reloaded.Feishu.QuotaLow || !reloaded.Feishu.SystemAlert {
		t.Fatalf("reloaded prefs mismatch: %+v", reloaded.Feishu)
	}
}

type feishuTestMobileSender struct {
	mu       sync.Mutex
	payloads []PushPayload
}

func (c *feishuTestMobileSender) Send(_ context.Context, p PushPayload) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.payloads = append(c.payloads, p)
	return nil
}

func (c *feishuTestMobileSender) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.payloads)
}

func TestNotifier_FeishuCategoryFilteringAndIndependence(t *testing.T) {
	var mu sync.Mutex
	var received []feishuWebhookRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body feishuWebhookRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"StatusCode":0,"StatusMessage":"success"}`))
	}))
	defer srv.Close()

	cfg := config.NotificationConfig{
		Enabled:       true,
		FeishuEnabled: true,
		FeishuWebhook: srv.URL,
		FeishuSecret:  "unit-test-secret",
	}
	n := NewNotifier(cfg)
	n.SetGatewayIdentity("gw-1", "DevBox")
	mobileCap := &feishuTestMobileSender{}
	n.SetSender(mobileCap)
	n.SetAlertPreferencesStore(NewAlertPreferencesStore(filepath.Join(t.TempDir(), "prefs.json")))

	if !n.HasFeishu() || !n.AlertPreferences().FeishuConfigured {
		t.Fatalf("expected FeishuConfigured=true")
	}

	// 1. Default routine alerts: sent to mobile, blocked on Feishu.
	if err := n.NotifyCompleted("c-1", "Routine Task", 5); err != nil {
		t.Fatalf("NotifyCompleted: %v", err)
	}
	if err := n.NotifyAction("c-2", "Need OK", &proxy.PendingInteraction{StepIndex: 1, Type: "ask_question", Title: "Choose"}); err != nil {
		t.Fatalf("NotifyAction: %v", err)
	}
	if err := n.NotifyQuotaAlertLocalized("bonus_reset", "k-bonus", "Bonus", "Reset early", nil); err != nil {
		t.Fatalf("NotifyQuotaAlertLocalized bonus_reset: %v", err)
	}
	if err := n.NotifyDismissApproval("c-2", "k1"); err != nil {
		t.Fatalf("NotifyDismissApproval: %v", err)
	}

	mu.Lock()
	gotRoutine := len(received)
	mu.Unlock()
	if gotRoutine != 0 {
		t.Fatalf("expected 0 routine Feishu messages by default, got %d", gotRoutine)
	}
	if mobileCap.count() != 4 {
		t.Fatalf("expected 4 mobile pushes for routine alerts, got %d", mobileCap.count())
	}

	// 2. Default anomaly alerts: sent to both mobile and Feishu.
	if err := n.NotifySystemAlert("ext-1", "外部切号告警", "账号已变更", nil); err != nil {
		t.Fatalf("NotifySystemAlert: %v", err)
	}
	if err := n.NotifyQuotaAlertLocalized("anomaly", "k-anom", "额度异常", "静默消耗", nil); err != nil {
		t.Fatalf("NotifyQuotaAlertLocalized anomaly: %v", err)
	}
	if err := n.NotifyStallAlert("c-3", "Stuck Task", 10, 3); err != nil {
		t.Fatalf("NotifyStallAlert: %v", err)
	}

	mu.Lock()
	if len(received) != 3 {
		t.Fatalf("expected 3 anomaly Feishu messages, got %d", len(received))
	}
	if received[0].Timestamp == "" || received[0].Sign == "" {
		t.Fatalf("expected signed Feishu request, got %+v", received[0])
	}
	if !strings.Contains(received[0].Content.Text, "[Multigravity · DevBox]") || !strings.Contains(received[0].Content.Text, "外部切号告警") {
		t.Fatalf("unexpected Feishu text: %q", received[0].Content.Text)
	}
	mu.Unlock()

	// 3. Disable mobile TaskCompletion while keeping Feishu TaskFailed enabled:
	// NotifyFailed must reach Feishu ONLY, not mobile!
	bFalse := false
	bTrue := true
	if _, err := n.UpdateAlertPreferences(AlertPreferencesPatch{
		TaskCompletion: &bFalse,
		Feishu: &FeishuAlertPreferencesPatch{
			TaskCompleted: &bTrue,
		},
	}); err != nil {
		t.Fatalf("UpdateAlertPreferences: %v", err)
	}

	mobileBefore := mobileCap.count()
	if err := n.NotifyFailed("c-4", "Broken Build", 7); err != nil {
		t.Fatalf("NotifyFailed: %v", err)
	}
	if err := n.NotifyCompleted("c-5", "Now Enabled For Feishu", 9); err != nil {
		t.Fatalf("NotifyCompleted: %v", err)
	}
	if mobileCap.count() != mobileBefore {
		t.Fatalf("expected mobile NOT to receive task completion/failure when TaskCompletion=false, before=%d after=%d", mobileBefore, mobileCap.count())
	}
	mu.Lock()
	if len(received) != 5 {
		t.Fatalf("expected Feishu to receive NotifyFailed and NotifyCompleted (total 5), got %d", len(received))
	}
	mu.Unlock()

	// 4. Disable Feishu master switch -> blocks normal alerts, but SendFeishuTest still succeeds.
	if _, err := n.UpdateAlertPreferences(AlertPreferencesPatch{
		Feishu: &FeishuAlertPreferencesPatch{Enabled: &bFalse},
	}); err != nil {
		t.Fatalf("disable feishu: %v", err)
	}
	if err := n.NotifySystemAlert("ext-2", "Blocked", "Should not send to Feishu", nil); err != nil {
		t.Fatalf("NotifySystemAlert while disabled: %v", err)
	}
	mu.Lock()
	if len(received) != 5 {
		t.Fatalf("disabled Feishu should not receive system alert, got %d", len(received))
	}
	mu.Unlock()

	if err := n.SendFeishuTest(context.Background()); err != nil {
		t.Fatalf("SendFeishuTest failed: %v", err)
	}
	mu.Lock()
	if len(received) != 6 || !strings.Contains(received[5].Content.Text, "飞书异常推送测试成功") {
		t.Fatalf("expected test message as 6th request, got %d: %+v", len(received), received[len(received)-1])
	}
	mu.Unlock()
}

func TestRedactFeishuWebhook(t *testing.T) {
	got := RedactFeishuWebhook("https://open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890")
	if strings.Contains(got, "abcdef1234567890") {
		t.Fatalf("webhook token leaked: %s", got)
	}
	if got != "https://open.feishu.cn/open-apis/bot/v2/hook/abc...890" {
		t.Fatalf("unexpected redacted webhook: %s", got)
	}
	_ = time.Second
}
