package cockpit

import (
	"testing"
	"time"
)

func TestObserveQuotaSnapshot_SkipsFallbackExternalSwitch(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	now := time.Now().UTC().Truncate(time.Second)

	// Initial verified live observation sets baseline to isnoteh@gmail.com.
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		Source: "cockpit",
		CurrentAccount: &AccountQuota{
			ID:        "acc-1",
			Email:     "isnoteh@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.UnixMilli(),
		},
		CurrentAccountFallback: false,
	}, now)

	// A fallback snapshot (live Language Server transiently unreachable) claiming a different account
	// MUST NOT record an external_account_change.
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		Source: "cockpit",
		CurrentAccount: &AccountQuota{
			ID:        "acc-2",
			Email:     "backup@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.Add(2 * time.Minute).UnixMilli(),
		},
		CurrentAccountFallback: true,
	}, now.Add(2*time.Minute))

	hist := GetAccountSwitchHistory(20, 0, "")
	if hist.Stats.ExternalCount != 0 || hist.Total != 0 {
		t.Fatalf("fallback snapshot must not record external switch, got total=%d external=%d", hist.Total, hist.Stats.ExternalCount)
	}
}

func TestObserveQuotaSnapshot_SkipsStaleMetricTimestamp(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	now := time.Now().UTC().Truncate(time.Second)
	resetStr := now.Add(4 * time.Hour).Format(time.RFC3339)

	// Fresh live snapshot: 91.68% remaining at T+10m.
	f91 := 0.9168
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:        "acc-1",
			Email:     "isnoteh@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.Add(10 * time.Minute).UnixMilli(),
			Gemini5h:  makeMetric(&f91, resetStr),
		},
	}, now.Add(10*time.Minute))

	// Stale Cockpit remote cache snapshot: 98.99% remaining at T+2m (older UpdatedAt!).
	f98 := 0.9899
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:        "acc-1",
			Email:     "isnoteh@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.Add(2 * time.Minute).UnixMilli(),
			Gemini5h:  makeMetric(&f98, resetStr),
		},
	}, now.Add(11*time.Minute))

	// Next fresh live snapshot: 89.93% remaining at T+12m.
	f89 := 0.8993
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:        "acc-1",
			Email:     "isnoteh@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.Add(12 * time.Minute).UnixMilli(),
			Gemini5h:  makeMetric(&f89, resetStr),
		},
	}, now.Add(12*time.Minute))

	resets := GetQuotaResetHistory(20, 0, "", "")
	if resets.Total != 0 {
		t.Fatalf("stale cached snapshot must not trigger fake rebound reset, got %d resets: %+v", resets.Total, resets.Events)
	}

	analytics := GetUsageAnalytics("today", "isnoteh@gmail.com", 0)
	if len(analytics.Accounts) != 1 {
		t.Fatalf("expected 1 account summary, got %d", len(analytics.Accounts))
	}
	var g5hConsumed float64
	for _, b := range analytics.Accounts[0].Buckets {
		if b.Bucket == "gemini_5h" {
			g5hConsumed = b.QuotaPctConsumed
		}
	}
	// Expected delta is 91.68 - 89.93 = 1.75%, NOT 98.99 - 89.93 = 9.06%.
	if g5hConsumed < 1.70 || g5hConsumed > 1.80 {
		t.Fatalf("expected gemini_5h consumed ~1.75%% (no double count from stale cache), got %.2f%%", g5hConsumed)
	}
}

func TestObserveQuotaSnapshot_DecreaseWithResetShiftRecordsConsumptionNotBonusReset(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	now := time.Now().UTC().Truncate(time.Second)
	oldReset := now.Add(72 * time.Hour).Format(time.RFC3339)
	newReset := now.Add(168 * time.Hour).Format(time.RFC3339)

	// Start at 100% with an older reset timestamp.
	f100 := 1.0
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:           "acc-1",
			Email:        "isnoteh@gmail.com",
			IsCurrent:    true,
			UpdatedAt:    now.UnixMilli(),
			ClaudeWeekly: makeMetric(&f100, oldReset),
		},
	}, now)

	// Record some token usage in the window.
	RecordAccountTokenUsage(now.Add(1*time.Minute), "isnoteh@gmail.com", "Claude Opus 5.5 (Medium)", 10000, 38000, 1000, 0, "rid-cw-1")

	// First spend drops 100% -> 98.46% and starts a new 7-day rolling window.
	f9846 := 0.9846
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:           "acc-1",
			Email:        "isnoteh@gmail.com",
			IsCurrent:    true,
			UpdatedAt:    now.Add(2 * time.Minute).UnixMilli(),
			ClaudeWeekly: makeMetric(&f9846, newReset),
		},
	}, now.Add(2*time.Minute))

	resets := GetQuotaResetHistory(20, 0, "", "")
	if resets.Total != 0 {
		t.Fatalf("decrease from 100%% -> 98.46%% with shifted reset must NOT emit bonus_early reset, got %+v", resets.Events)
	}

	analytics := GetUsageAnalytics("today", "isnoteh@gmail.com", 0)
	if len(analytics.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(analytics.Accounts))
	}
	var cwConsumed float64
	for _, b := range analytics.Accounts[0].Buckets {
		if b.Bucket == "claude_weekly" {
			cwConsumed = b.QuotaPctConsumed
		}
	}
	if cwConsumed < 1.50 || cwConsumed > 1.58 {
		t.Fatalf("expected claude_weekly consumed ~1.54%%, got %.2f%%", cwConsumed)
	}
}

func TestApplyQuotaTokenEstimates_IsolatesAccounts(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	now := time.Now().UTC().Truncate(time.Second)
	resetStr := now.Add(4 * time.Hour).Format(time.RFC3339)

	RecordPoolUsageEventForAccount(now.Add(-20*time.Minute), "alice@gmail.com", "Gemini 4 Neon", 500_000, 0, 0, 0, "rid-a1")
	RecordPoolUsageEventForAccount(now.Add(-10*time.Minute), "bob@gmail.com", "Gemini 4 Neon", 2_000_000, 0, 0, 0, "rid-b1")

	f80 := 0.80
	resp := &CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:        "acc-a",
			Email:     "alice@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.UnixMilli(),
			Gemini5h:  makeMetric(&f80, resetStr),
		},
	}
	ApplyQuotaTokenEstimates(resp, now)

	if resp.CurrentAccount.Gemini5h.EstCycleUsedTokens != 500_000 {
		t.Fatalf("alice EstCycleUsedTokens = %d, want 500000 (must not include bob's 2M tokens)", resp.CurrentAccount.Gemini5h.EstCycleUsedTokens)
	}
}

func TestQuotaAlerter_IgnoresFallbackAccountFlipAndStaleTimestamp(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var alerts []QuotaAlert
	a := newQuotaAlerter(QuotaAlertConfig{
		Now: func() time.Time { return now },
		HostIdleSince: func() (time.Time, bool) {
			return now.Add(-30 * time.Minute), true
		},
		Notify: func(al QuotaAlert) {
			alerts = append(alerts, al)
		},
	})

	resetA := now.Add(4 * time.Hour).Format(time.RFC3339)
	f90 := 0.90
	a.Observe(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:        "acc-a",
			Email:     "alice@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.UnixMilli(),
			Gemini5h:  makeMetric(&f90, resetA),
		},
	}, "alice@gmail.com")

	// Fallback snapshot with different account and 0% quota while liveEmail is "".
	f0 := 0.0
	a.Observe(&CockpitQuotaResponse{
		CurrentAccountFallback: true,
		CurrentAccount: &AccountQuota{
			ID:        "acc-b",
			Email:     "bob@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.Add(1 * time.Minute).UnixMilli(),
			Gemini5h:  makeMetric(&f0, resetA),
		},
	}, "")

	// Stale snapshot for alice (older UpdatedAt) with lower fraction.
	f50 := 0.50
	a.Observe(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:        "acc-a",
			Email:     "alice@gmail.com",
			IsCurrent: true,
			UpdatedAt: now.Add(-5 * time.Minute).UnixMilli(),
			Gemini5h:  makeMetric(&f50, resetA),
		},
	}, "alice@gmail.com")

	if len(alerts) != 0 {
		t.Fatalf("expected 0 alerts for fallback flip and stale timestamp, got %d: %+v", len(alerts), alerts)
	}
}

func TestParseCompetingAgyProcesses(t *testing.T) {
	psOut := `
1115819 agy --dangerously-skip-permissions
1121973 /home/eh/.local/bin/agy --dangerously-skip-permissions
3603636 /home/eh/.local/bin/agy --csrf_token=00000000-0000-0000-0000-000000000001 remote-control serve
3604000 /usr/bin/language_server_linux_x64 --standalone
3604100 /home/eh/.local/bin/agy --version
3604200 /usr/bin/python3 /home/eh/.local/bin/agy-monitor run
`
	procs := parseCompetingAgyProcesses(psOut, 999999)
	if len(procs) != 2 {
		t.Fatalf("expected 2 competing interactive agy processes, got %d: %+v", len(procs), procs)
	}
	if procs[0].PID != 1115819 || procs[1].PID != 1121973 {
		t.Fatalf("unexpected PIDs: %+v", procs)
	}
}
