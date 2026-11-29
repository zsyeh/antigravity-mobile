package cockpit

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func setupIsolatedAnalyticsEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MULTIGRAVITY_DATA_DIR", dir)
	t.Setenv("MGY_DISABLE_PRICING_SYNC", "1")
	ResetUsageAnalyticsForTest()
	ResetQuotaEstimateCaches()
	ResetDynamicPricingCache()
	ResetAutoSwitchForTest()
	t.Cleanup(func() {
		ResetUsageAnalyticsForTest()
		ResetQuotaEstimateCaches()
		ResetDynamicPricingCache()
		ResetAutoSwitchForTest()
	})
	return dir
}

func TestAccountSwitchHistoryAndDedup(t *testing.T) {
	dataDir := setupIsolatedAnalyticsEnv(t)
	base := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)

	// Initial active account observation establishes baseline without recording a switch.
	observeActiveAccountAt("acc-a", "alice@example.com", base)
	hist := GetAccountSwitchHistory(50, 0, "")
	if hist.Total != 0 || hist.Stats.TotalCount != 0 {
		t.Fatalf("baseline observation should not record a switch, got %+v", hist)
	}

	// 1. Manual switch A -> B.
	ev1 := RecordAccountSwitch(AccountSwitchEvent{
		TimestampMs:      base.Add(1 * time.Minute).UnixMilli(),
		FromAccountID:    "acc-a",
		FromEmail:        "alice@example.com",
		ToAccountID:      "acc-b",
		ToEmail:          "bob@example.com",
		Trigger:          SwitchTriggerManual,
		Reason:           "user_clicked",
		FromRemainingPct: 12.5,
		ToRemainingPct:   95.0,
	})
	if ev1.SwitchIndex != 1 || ev1.Trigger != SwitchTriggerManual {
		t.Fatalf("unexpected ev1: %+v", ev1)
	}

	// 2. External observation to B within 60s must NOT double-count.
	observeActiveAccountAt("acc-b", "bob@example.com", base.Add(1*time.Minute+15*time.Second))
	evDup := RecordAccountSwitch(AccountSwitchEvent{
		TimestampMs:   base.Add(1*time.Minute + 20*time.Second).UnixMilli(),
		FromAccountID: "acc-a",
		FromEmail:     "alice@example.com",
		ToAccountID:   "acc-b",
		ToEmail:       "bob@example.com",
		Trigger:       SwitchTriggerExternal,
		Reason:        "external_poll",
	})
	if evDup.SwitchIndex != 1 || evDup.Trigger != SwitchTriggerManual {
		t.Fatalf("external switch within 60s should dedup to ev1, got %+v", evDup)
	}

	// 3. Auto switch B -> C after 2 minutes.
	ev2 := RecordAccountSwitch(AccountSwitchEvent{
		TimestampMs:      base.Add(3 * time.Minute).UnixMilli(),
		FromAccountID:    "acc-b",
		FromEmail:        "bob@example.com",
		ToAccountID:      "acc-c",
		ToEmail:          "carol@example.com",
		Trigger:          SwitchTriggerAuto,
		Reason:           "threshold_below_10%",
		TargetBucket:     AutoSwitchBucketGemini5h,
		FromRemainingPct: 8.0,
		ToRemainingPct:   88.0,
	})
	if ev2.SwitchIndex != 2 || ev2.Trigger != SwitchTriggerAuto {
		t.Fatalf("unexpected ev2: %+v", ev2)
	}

	// 4. External switch C -> A detected via ObserveActiveAccount after > 60s.
	observeActiveAccountAt("acc-a", "alice@example.com", base.Add(5*time.Minute))

	hist = GetAccountSwitchHistory(50, 0, "")
	if hist.Total != 3 || hist.Stats.TotalCount != 3 {
		t.Fatalf("expected 3 total switches, got total=%d stats=%+v", hist.Total, hist.Stats)
	}
	if hist.Stats.ManualCount != 1 || hist.Stats.AutoCount != 1 || hist.Stats.ExternalCount != 1 {
		t.Fatalf("unexpected trigger breakdown: %+v", hist.Stats)
	}
	// Newest first ordering: ev3 (external -> alice), ev2 (auto -> carol), ev1 (manual -> bob).
	if hist.Events[0].Trigger != SwitchTriggerExternal || hist.Events[0].ToEmail != "alice@example.com" {
		t.Fatalf("expected newest event to be external->alice, got %+v", hist.Events[0])
	}
	if hist.Events[0].FromEmail != "carol@example.com" {
		t.Fatalf("expected external switch FromEmail=carol@example.com, got %+v", hist.Events[0])
	}

	// Trigger filter & pagination.
	autoOnly := GetAccountSwitchHistory(10, 0, SwitchTriggerAuto)
	if autoOnly.Total != 1 || len(autoOnly.Events) != 1 || autoOnly.Events[0].ToEmail != "carol@example.com" {
		t.Fatalf("unexpected auto filter result: %+v", autoOnly)
	}
	page1 := GetAccountSwitchHistory(2, 0, "")
	if len(page1.Events) != 2 || !page1.HasMore {
		t.Fatalf("expected page1 len=2 hasMore=true, got %+v", page1)
	}
	page2 := GetAccountSwitchHistory(2, 2, "")
	if len(page2.Events) != 1 || page2.HasMore {
		t.Fatalf("expected page2 len=1 hasMore=false, got %+v", page2)
	}

	// Verify 0600 file permissions & persistence across restart.
	histPath := filepath.Join(dataDir, accountSwitchHistoryFilename)
	fi, err := os.Stat(histPath)
	if err != nil {
		t.Fatalf("expected %s to exist: %v", histPath, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perms on %s, got %o", histPath, fi.Mode().Perm())
	}

	ResetUsageAnalyticsForTest()
	reloaded := GetAccountSwitchHistory(50, 0, "")
	if reloaded.Total != 3 || reloaded.Stats.ManualCount != 1 || reloaded.Stats.AutoCount != 1 || reloaded.Stats.ExternalCount != 1 {
		t.Fatalf("reloaded switch history mismatch: %+v", reloaded)
	}
}

func TestAutoSwitchRecordsAnalyticsEvent(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	enabled := true
	bucket := AutoSwitchBucketClaude5h
	thresh := 15.0
	waitIdle := false
	debounce := 0
	cooldown := 60
	if _, err := UpdateAutoSwitchConfig(AutoSwitchConfigPatch{
		Enabled:          &enabled,
		TargetBucket:     &bucket,
		ThresholdPercent: &thresh,
		WaitUntilIdle:    &waitIdle,
		DebounceSec:      &debounce,
		CooldownSec:      &cooldown,
	}); err != nil {
		t.Fatalf("UpdateAutoSwitchConfig: %v", err)
	}

	cur := AccountQuota{
		ID: "a1", Email: "primary@example.com", IsCurrent: true, SubscriptionTier: "PRO",
		Claude5h: &QuotaMetric{RemainingPercent: 7, RemainingFraction: 0.07},
	}
	backup := AccountQuota{
		ID: "b1", Email: "backup@example.com", SubscriptionTier: "ULTRA",
		Claude5h: &QuotaMetric{RemainingPercent: 92, RemainingFraction: 0.92},
	}
	resp := &CockpitQuotaResponse{
		CockpitInstalled: true,
		CurrentAccount:   &cur,
		Accounts:         []AccountQuota{cur, backup},
	}
	now := time.Now().UTC().Truncate(time.Second)
	st := EvaluateAutoSwitch(resp, "primary@example.com", AutoSwitchRuntime{
		SwitchAccount: func(id string) error { return nil },
		Now:           func() time.Time { return now },
	})
	if st.State != "switched" {
		t.Fatalf("expected switched, got %+v", st)
	}

	hist := GetAccountSwitchHistory(10, 0, SwitchTriggerAuto)
	if hist.Total != 1 || len(hist.Events) != 1 {
		t.Fatalf("expected 1 auto switch event, got %+v", hist)
	}
	ev := hist.Events[0]
	if ev.FromAccountID != "a1" || ev.FromEmail != "primary@example.com" ||
		ev.ToAccountID != "b1" || ev.ToEmail != "backup@example.com" ||
		ev.TargetBucket != AutoSwitchBucketClaude5h ||
		math.Abs(ev.FromRemainingPct-7.0) > 0.01 ||
		math.Abs(ev.ToRemainingPct-92.0) > 0.01 {
		t.Fatalf("unexpected auto switch analytics event: %+v", ev)
	}
}

func TestQuotaResetDetectionKindsAndFiltering(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	now := time.Now().UTC().Truncate(time.Second)
	resetG5 := now.Add(3 * time.Hour).Format(time.RFC3339)
	resetC5 := now.Add(4 * time.Hour).Format(time.RFC3339)
	resetCW := now.Add(48 * time.Hour).Format(time.RFC3339)
	resetIdle := now.Add(1 * time.Hour).Format(time.RFC3339)

	// Initial snapshot:
	// - gemini_5h: 80%
	// - claude_5h: 50%
	// - claude_weekly: 40%
	// - gemini_4_argon: mirrors gemini_5h (MUST be ignored!)
	// - gemini_weekly: placeholder 100% (MUST be ignored!)
	// - backup idle account: gemini_5h at 100%
	snap1 := &CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:    "acc-1",
			Email: "dev@example.com",
			Gemini5h: &QuotaMetric{
				RemainingFraction: 0.80,
				RemainingPercent:  80,
				ResetTime:         resetG5,
			},
			GeminiWeekly: &QuotaMetric{
				RemainingFraction: 1.0,
				RemainingPercent:  100,
				IsPlaceholder:     true,
			},
			Claude5h: &QuotaMetric{
				RemainingFraction: 0.50,
				RemainingPercent:  50,
				ResetTime:         resetC5,
			},
			ClaudeWeekly: &QuotaMetric{
				RemainingFraction: 0.40,
				RemainingPercent:  40,
				ResetTime:         resetCW,
			},
			Gemini4Argon: &QuotaMetric{
				RemainingFraction: 0.80,
				RemainingPercent:  80,
				ResetTime:         resetG5,
			},
		},
		Accounts: []AccountQuota{
			{
				ID:    "acc-idle",
				Email: "idle@example.com",
				Gemini5h: &QuotaMetric{
					RemainingFraction: 1.0,
					RemainingPercent:  100,
					ResetTime:         resetIdle,
				},
			},
		},
	}
	ObserveQuotaSnapshot(snap1, now)

	// Record token usage for dev@example.com in gemini_main and claude pools.
	RecordPoolUsageEventForAccount(now.Add(10*time.Minute), "dev@example.com", "Gemini 4 Neon", 100_000, 150_000, 50_000, 10_000, "r-g1")
	RecordPoolUsageEventForAccount(now.Add(15*time.Minute), "dev@example.com", "Claude Sonnet 5.5", 60_000, 100_000, 40_000, 5_000, "r-c1")

	// Consume quota: gemini_5h drops 80% -> 50% (delta 30%), claude_5h drops 50% -> 20% (delta 30%).
	snap2 := &CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:    "acc-1",
			Email: "dev@example.com",
			Gemini5h: &QuotaMetric{
				RemainingFraction: 0.50,
				RemainingPercent:  50,
				ResetTime:         resetG5,
			},
			GeminiWeekly: &QuotaMetric{
				RemainingFraction: 0.20,
				RemainingPercent:  20,
				IsPlaceholder:     true, // still placeholder -> ignored
			},
			Claude5h: &QuotaMetric{
				RemainingFraction: 0.20,
				RemainingPercent:  20,
				ResetTime:         resetC5,
			},
			ClaudeWeekly: &QuotaMetric{
				RemainingFraction: 0.40,
				RemainingPercent:  40,
				ResetTime:         resetCW,
			},
			Gemini4Argon: &QuotaMetric{
				RemainingFraction: 0.50,
				RemainingPercent:  50,
				ResetTime:         resetG5, // mirrored -> ignored
			},
		},
	}
	ObserveQuotaSnapshot(snap2, now.Add(30*time.Minute))

	// Now trigger all 3 reset kinds:
	// 1. claude_5h -> bonus_early: jumps 20% -> 100% while 3h before resetC5!
	// 2. claude_weekly -> rebound: jumps 40% -> 55% (partial recovery, < 95%, same resetCW)
	// 3. gemini_5h -> scheduled: at resetG5 + 5m, reset time shifts +5h, 50% -> 100%
	// 4. idle@example.com gemini_5h: stays 100% with shifted reset time -> NO spam reset event
	snap3 := &CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:    "acc-1",
			Email: "dev@example.com",
			Gemini5h: &QuotaMetric{
				RemainingFraction: 0.50,
				RemainingPercent:  50,
				ResetTime:         resetG5,
			},
			Claude5h: &QuotaMetric{
				RemainingFraction: 1.0,
				RemainingPercent:  100,
				ResetTime:         resetC5,
			},
			ClaudeWeekly: &QuotaMetric{
				RemainingFraction: 0.55,
				RemainingPercent:  55,
				ResetTime:         resetCW,
			},
			Gemini4Argon: &QuotaMetric{
				RemainingFraction: 0.50,
				RemainingPercent:  50,
				ResetTime:         resetG5,
			},
		},
	}
	ObserveQuotaSnapshot(snap3, now.Add(1*time.Hour))

	snap4 := &CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:    "acc-1",
			Email: "dev@example.com",
			Gemini5h: &QuotaMetric{
				RemainingFraction: 1.0,
				RemainingPercent:  100,
				ResetTime:         now.Add(8 * time.Hour).Format(time.RFC3339),
			},
			Gemini4Argon: &QuotaMetric{
				RemainingFraction: 1.0,
				RemainingPercent:  100,
				ResetTime:         now.Add(8 * time.Hour).Format(time.RFC3339), // mirrored!
			},
		},
		Accounts: []AccountQuota{
			{
				ID:    "acc-idle",
				Email: "idle@example.com",
				Gemini5h: &QuotaMetric{
					RemainingFraction: 1.0,
					RemainingPercent:  100,
					ResetTime:         now.Add(6 * time.Hour).Format(time.RFC3339),
				},
			},
		},
	}
	ObserveQuotaSnapshot(snap4, now.Add(3*time.Hour+5*time.Minute))

	resets := GetQuotaResetHistory(50, 0, "", "")
	if resets.Total != 3 {
		t.Fatalf("expected 3 reset events (bonus_early, rebound, scheduled; no mirrored/placeholder/idle), got %d: %+v", resets.Total, resets.Events)
	}
	if resets.Stats.ScheduledCount != 1 || resets.Stats.BonusCount != 1 || resets.Stats.ReboundCount != 1 {
		t.Fatalf("unexpected reset kind counts: %+v", resets.Stats)
	}

	byBucket := make(map[string]QuotaResetEvent)
	for _, ev := range resets.Events {
		byBucket[ev.Bucket] = ev
	}

	g5ev, ok := byBucket["gemini_5h"]
	if !ok || g5ev.ResetKind != QuotaResetKindScheduled {
		t.Fatalf("expected scheduled reset for gemini_5h, got %+v", g5ev)
	}
	if math.Abs(g5ev.PriorWindowUsedPct-30.0) > 0.01 || g5ev.PriorWindowTokens != 300_000 || g5ev.PriorWindowSteps != 1 {
		t.Fatalf("unexpected gemini_5h prior window stats: %+v", g5ev)
	}

	c5ev, ok := byBucket["claude_5h"]
	if !ok || c5ev.ResetKind != QuotaResetKindBonus {
		t.Fatalf("expected bonus_early reset for claude_5h, got %+v", c5ev)
	}
	if math.Abs(c5ev.PriorWindowUsedPct-30.0) > 0.01 || c5ev.PriorWindowTokens != 200_000 {
		t.Fatalf("unexpected claude_5h prior window stats: %+v", c5ev)
	}

	cwev, ok := byBucket["claude_weekly"]
	if !ok || cwev.ResetKind != QuotaResetKindRebound || math.Abs(cwev.BeforePct-40.0) > 0.01 || math.Abs(cwev.AfterPct-55.0) > 0.01 {
		t.Fatalf("expected rebound reset for claude_weekly, got %+v", cwev)
	}

	if _, hasArgon := byBucket["gemini_4_argon"]; hasArgon {
		t.Fatalf("mirrored gemini_4_argon should not emit reset event")
	}
	if _, hasGW := byBucket["gemini_weekly"]; hasGW {
		t.Fatalf("placeholder gemini_weekly should not emit reset event")
	}

	// Filter by account & bucket.
	onlyC5 := GetQuotaResetHistory(10, 0, "dev@example.com", "claude_5h")
	if onlyC5.Total != 1 || onlyC5.Events[0].Bucket != "claude_5h" {
		t.Fatalf("unexpected filtered reset history: %+v", onlyC5)
	}
}

func TestUsageLedgerCorrelationPersistenceAndReload(t *testing.T) {
	dataDir := setupIsolatedAnalyticsEnv(t)

	now := time.Now().Truncate(time.Second)
	resetAt := now.Add(4 * time.Hour).Format(time.RFC3339)

	// Initial quota observation: 90% remaining.
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:    "acc-u1",
			Email: "alice@example.com",
			Gemini5h: &QuotaMetric{
				RemainingFraction: 0.90,
				RemainingPercent:  90,
				ResetTime:         resetAt,
			},
			GeminiWeekly: &QuotaMetric{
				RemainingFraction: 0.95,
				RemainingPercent:  95,
				ResetTime:         now.Add(120 * time.Hour).Format(time.RFC3339),
			},
		},
	}, now)

	// Record 2 distinct steps + 1 duplicate responseID on Gemini 4 Neon (total = 500,000 tokens).
	RecordPoolUsageEventForAccount(now.Add(1*time.Minute), "alice@example.com", "Gemini 4 Neon", 100_000, 150_000, 50_000, 12_000, "rid-1")
	RecordPoolUsageEventForAccount(now.Add(2*time.Minute), "alice@example.com", "Gemini 4 Neon", 80_000, 100_000, 20_000, 8_000, "rid-2")
	RecordPoolUsageEventForAccount(now.Add(3*time.Minute), "alice@example.com", "Gemini 4 Neon", 999_999, 0, 0, 0, "rid-2") // duplicate!

	// Quota drops 90% -> 65% (25% consumed on gemini_5h) and 95% -> 90% (5% consumed on gemini_weekly).
	ObserveQuotaSnapshot(&CockpitQuotaResponse{
		CurrentAccount: &AccountQuota{
			ID:    "acc-u1",
			Email: "alice@example.com",
			Gemini5h: &QuotaMetric{
				RemainingFraction: 0.65,
				RemainingPercent:  65,
				ResetTime:         resetAt,
			},
			GeminiWeekly: &QuotaMetric{
				RemainingFraction: 0.90,
				RemainingPercent:  90,
				ResetTime:         now.Add(120 * time.Hour).Format(time.RFC3339),
			},
		},
	}, now.Add(5*time.Minute))

	// Also record a historical usage event 12 days ago for range testing.
	RecordPoolUsageEventForAccount(now.AddDate(0, 0, -12), "bob@example.com", "Claude Opus 5.5", 50_000, 50_000, 20_000, 0, "rid-old")

	FlushUsageAnalytics()

	// Verify files exist with 0600 permissions.
	for _, fn := range []string{quotaUsageLedgerFilename, quotaResetEventsFilename, accountSwitchHistoryFilename} {
		p := filepath.Join(dataDir, fn)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected persisted file %s: %v", p, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 perms on %s, got %o", p, fi.Mode().Perm())
		}
	}

	// Simulate full gateway restart by wiping in-memory caches and reloading from disk.
	ResetUsageAnalyticsForTest()
	ResetQuotaEstimateCaches()

	// Duplicate RID after restart must STILL be ignored!
	RecordPoolUsageEventForAccount(now.Add(6*time.Minute), "alice@example.com", "Gemini 4 Neon", 777_777, 0, 0, 0, "rid-1")

	respToday := GetUsageAnalytics("today", "", 50)
	if respToday.Range != "today" {
		t.Fatalf("expected range=today, got %q", respToday.Range)
	}
	if respToday.Summary.TotalTokens != 500_000 || respToday.Summary.TotalSteps != 2 || respToday.Summary.ThinkingTokens != 20_000 {
		t.Fatalf("unexpected today summary after reload: %+v", respToday.Summary)
	}
	if respToday.Summary.TotalCostUSD <= 0 {
		t.Fatalf("expected positive estimated cost USD, got %v", respToday.Summary.TotalCostUSD)
	}
	if len(respToday.Accounts) != 1 || respToday.Accounts[0].AccountEmail != "alice@example.com" {
		t.Fatalf("expected 1 today account (alice), got %+v", respToday.Accounts)
	}

	// Check TokensPer1Pct correlation:
	// gemini_5h: 500,000 tokens / 25% = 20,000 tokens per 1%.
	// gemini_weekly: 500,000 tokens / 5% = 100,000 tokens per 1%.
	bucketMap := make(map[string]BucketQuotaUsageStats)
	for _, b := range respToday.Accounts[0].Buckets {
		bucketMap[b.Bucket] = b
	}
	g5 := bucketMap["gemini_5h"]
	if math.Abs(g5.QuotaPctConsumed-25.0) > 0.01 || g5.TokensConsumed != 500_000 || g5.TokensPer1Pct != 20_000 {
		t.Fatalf("unexpected gemini_5h bucket correlation: %+v", g5)
	}
	gw := bucketMap["gemini_weekly"]
	if math.Abs(gw.QuotaPctConsumed-5.0) > 0.01 || gw.TokensConsumed != 500_000 || gw.TokensPer1Pct != 100_000 {
		t.Fatalf("unexpected gemini_weekly bucket correlation: %+v", gw)
	}

	// 7d excludes the 12-day-old event, whereas 30d and all include it.
	resp7d := GetUsageAnalytics("7d", "", 50)
	if resp7d.Summary.TotalTokens != 500_000 {
		t.Fatalf("expected 7d tokens=500000, got %d", resp7d.Summary.TotalTokens)
	}
	resp30d := GetUsageAnalytics("30d", "", 50)
	if resp30d.Summary.TotalTokens != 620_000 || resp30d.Summary.AccountCount != 2 {
		t.Fatalf("expected 30d tokens=620000 accounts=2, got %+v", resp30d.Summary)
	}

	// Account filter isolates bob.
	respBob := GetUsageAnalytics("30d", "bob@example.com", 50)
	if respBob.Summary.TotalTokens != 120_000 || len(respBob.Accounts) != 1 {
		t.Fatalf("expected filtered bob tokens=120000, got %+v", respBob)
	}
}

func TestUsageLedgerBootstrapFromLegacyPoolEvents(t *testing.T) {
	dataDir := setupIsolatedAnalyticsEnv(t)

	// Pre-populate legacy quota_usage_events.json (without quota_usage_ledger.json).
	now := time.Now().Truncate(time.Second)
	legacy := poolUsageDiskState{
		Version:         1,
		CoverageStartMs: now.Add(-1 * time.Hour).UnixMilli(),
		Events: []poolUsageEvent{
			{
				TS:         now.Add(-30 * time.Minute).UnixMilli(),
				Pool:       "gemini_main",
				Tokens:     250_000,
				ResponseID: "legacy-1",
			},
			{
				TS:              now.Add(-10 * time.Minute).UnixMilli(),
				Pool:            "claude",
				Tokens:          150_000,
				ResponseID:      "legacy-2",
				AccountEmail:    "alice@example.com",
				Model:           "Claude Sonnet 5.5",
				InputTokens:     50_000,
				CacheReadTokens: 80_000,
				OutputTokens:    20_000,
			},
		},
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic0600(filepath.Join(dataDir, poolUsageEventsFilename), b); err != nil {
		t.Fatal(err)
	}

	// Recording a new event with empty RID must NOT double-count itself during bootstrap.
	RecordPoolUsageEventForAccount(now, "alice@example.com", "Gemini 4 Neon", 10_000, 20_000, 10_000, 0, "")

	resp := GetUsageAnalytics("today", "", 50)
	// 250,000 + 150,000 + 40,000 = 440,000
	if resp.Summary.TotalTokens != 440_000 {
		t.Fatalf("expected bootstrapped + new total tokens = 440000, got %d", resp.Summary.TotalTokens)
	}
}

func TestUsageAnalyticsConcurrentRaceFree(t *testing.T) {
	setupIsolatedAnalyticsEnv(t)

	now := time.Now().UTC()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				pct := 100.0 - float64(j*3)
				if pct < 5 {
					pct = 100.0
				}
				ObserveQuotaSnapshot(&CockpitQuotaResponse{
					CurrentAccount: &AccountQuota{
						ID:    "acc-race",
						Email: "race@example.com",
						Gemini5h: &QuotaMetric{
							RemainingFraction: pct / 100.0,
							RemainingPercent:  pct,
							ResetTime:         now.Add(4 * time.Hour).Format(time.RFC3339),
						},
					},
				}, now.Add(time.Duration(j)*time.Minute))

				RecordPoolUsageEventForAccount(
					now.Add(time.Duration(j)*time.Minute),
					"race@example.com",
					"Gemini 4 Neon",
					1000, 2000, 500, 100,
					"",
				)
				if j%5 == 0 {
					_ = GetUsageAnalytics("7d", "", 20)
					_ = GetAccountSwitchHistory(10, 0, "")
					_ = GetQuotaResetHistory(10, 0, "", "")
				}
			}
		}(i)
	}
	wg.Wait()
	FlushUsageAnalytics()
}
