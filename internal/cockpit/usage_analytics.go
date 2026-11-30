package cockpit

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"antigravity-mobile/internal/config"
)

const (
	// Account switch trigger types.
	SwitchTriggerManual   = "manual"
	SwitchTriggerAuto     = "auto"
	SwitchTriggerExternal = "external"

	// Quota reset classifications.
	QuotaResetKindScheduled = "scheduled"
	QuotaResetKindBonus     = "bonus_early"
	QuotaResetKindRebound   = "rebound"

	accountSwitchHistoryFilename = "account_switch_history.json"
	quotaResetEventsFilename     = "quota_reset_events.json"
	quotaUsageLedgerFilename     = "quota_usage_ledger.json"

	maxSwitchHistoryEvents         = 500
	maxQuotaResetEvents            = 500
	switchDedupWindowMs            = 60 * 1000 // 60s
	usageLedgerFlushDebounce       = 20 * time.Second
	quotaResetTrackerFlushDebounce = 20 * time.Second
	usageLedgerRetentionDays       = 180
	maxLedgerSeenRIDs              = 16384
	persistedLedgerSeenRIDs        = 2048
	quotaResetShiftThresholdMs     = int64(10 * time.Minute / time.Millisecond)
	quotaResetJumpMinPct           = 4.0
	quotaConsumptionMinDeltaPct    = 0.01
	unattributedAccountKey         = "unattributed"
)

// canonicalBucketOrder defines stable display ordering for the 5 quota buckets.
var canonicalBucketOrder = []string{
	"gemini_5h",
	"gemini_weekly",
	"claude_5h",
	"claude_weekly",
	"gemini_4_argon",
}

// AccountSwitchEvent records a single account switch transition (manual, auto, or externally observed).
type AccountSwitchEvent struct {
	ID               string  `json:"id"`
	TimestampMs      int64   `json:"timestamp_ms"`
	FromAccountID    string  `json:"from_account_id,omitempty"`
	FromEmail        string  `json:"from_email,omitempty"`
	ToAccountID      string  `json:"to_account_id,omitempty"`
	ToEmail          string  `json:"to_email,omitempty"`
	Trigger          string  `json:"trigger"` // manual | auto | external
	Reason           string  `json:"reason,omitempty"`
	TargetBucket     string  `json:"target_bucket,omitempty"`
	FromRemainingPct float64 `json:"from_remaining_pct,omitempty"`
	ToRemainingPct   float64 `json:"to_remaining_pct,omitempty"`
	SwitchIndex      int     `json:"switch_index"`
}

// AccountSwitchHistoryState is persisted atomically to account_switch_history.json.
type AccountSwitchHistoryState struct {
	Version             int                  `json:"version"`
	TotalSwitchCount    int                  `json:"total_switch_count"`
	ManualSwitchCount   int                  `json:"manual_switch_count"`
	AutoSwitchCount     int                  `json:"auto_switch_count"`
	ExternalSwitchCount int                  `json:"external_switch_count"`
	LastKnownAccountID  string               `json:"last_known_account_id,omitempty"`
	LastKnownEmail      string               `json:"last_known_email,omitempty"`
	Events              []AccountSwitchEvent `json:"events"`
}

// QuotaResetEvent records a detected quota bucket reset or rebound together with prior window consumption.
type QuotaResetEvent struct {
	ID                 string  `json:"id"`
	TimestampMs        int64   `json:"timestamp_ms"`
	AccountID          string  `json:"account_id,omitempty"`
	AccountEmail       string  `json:"account_email,omitempty"`
	Bucket             string  `json:"bucket"`     // gemini_5h | gemini_weekly | claude_5h | claude_weekly | gemini_4_argon
	ResetKind          string  `json:"reset_kind"` // scheduled | bonus_early | rebound
	BeforePct          float64 `json:"before_pct"`
	AfterPct           float64 `json:"after_pct"`
	PrevResetTime      string  `json:"prev_reset_time,omitempty"`
	NewResetTime       string  `json:"new_reset_time,omitempty"`
	PriorWindowUsedPct float64 `json:"prior_window_used_pct"`
	PriorWindowTokens  int64   `json:"prior_window_tokens"`
	PriorWindowInput   int64   `json:"prior_window_input"`
	PriorWindowOutput  int64   `json:"prior_window_output"`
	PriorWindowCache   int64   `json:"prior_window_cache"`
	PriorWindowSteps   int     `json:"prior_window_steps"`
}

type bucketWindowTracker struct {
	AccountID             string  `json:"account_id,omitempty"`
	AccountEmail          string  `json:"account_email,omitempty"`
	Bucket                string  `json:"bucket"`
	HasQuotaReading       bool    `json:"has_quota_reading,omitempty"`
	LastPct               float64 `json:"last_pct"`
	LastResetMs           int64   `json:"last_reset_ms,omitempty"`
	LastResetRaw          string  `json:"last_reset_raw,omitempty"`
	LastObservedMs        int64   `json:"last_observed_ms,omitempty"`
	LastMetricUpdatedAtMs int64   `json:"last_metric_updated_at_ms,omitempty"`
	WindowStartMs         int64   `json:"window_start_ms,omitempty"`
	WindowConsumedPct     float64 `json:"window_consumed_pct"`
	WindowTokens          int64   `json:"window_tokens"`
	WindowInput           int64   `json:"window_input"`
	WindowOutput          int64   `json:"window_output"`
	WindowCache           int64   `json:"window_cache"`
	WindowSteps           int     `json:"window_steps"`
}

type quotaResetDiskState struct {
	Version         int                             `json:"version"`
	TotalResetCount int                             `json:"total_reset_count"`
	ScheduledCount  int                             `json:"scheduled_count"`
	BonusCount      int                             `json:"bonus_count"`
	ReboundCount    int                             `json:"rebound_count"`
	Trackers        map[string]*bucketWindowTracker `json:"trackers"`
	Events          []QuotaResetEvent               `json:"events"`
}

// AccountModelUsageStats aggregates token usage and estimated API cost for a single model.
type AccountModelUsageStats struct {
	Model           string  `json:"model"`
	Pool            string  `json:"pool,omitempty"`
	TotalTokens     int64   `json:"total_tokens"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	ThinkingTokens  int64   `json:"thinking_tokens"`
	Steps           int     `json:"steps"`
	CostUSD         float64 `json:"cost_usd"`
}

// BucketQuotaUsageStats correlates actual token usage with quota % consumption for a bucket.
type BucketQuotaUsageStats struct {
	Bucket              string  `json:"bucket"`
	Pool                string  `json:"pool,omitempty"`
	QuotaPctConsumed    float64 `json:"quota_pct_consumed"`
	TokensConsumed      int64   `json:"tokens_consumed"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	ThinkingTokens      int64   `json:"thinking_tokens"`
	Steps               int     `json:"steps"`
	TokensPer1Pct       int64   `json:"tokens_per_1pct,omitempty"`
	CalibratedTotalToks int64   `json:"calibrated_total_tokens,omitempty"`
	ResetCount          int     `json:"reset_count"`
}

// DailyAccountUsageRecord stores one day's token and quota consumption for a single account.
type DailyAccountUsageRecord struct {
	Date            string                             `json:"date"` // YYYY-MM-DD (local time)
	AccountKey      string                             `json:"account_key"`
	AccountID       string                             `json:"account_id,omitempty"`
	AccountEmail    string                             `json:"account_email,omitempty"`
	TotalTokens     int64                              `json:"total_tokens"`
	InputTokens     int64                              `json:"input_tokens"`
	OutputTokens    int64                              `json:"output_tokens"`
	CacheReadTokens int64                              `json:"cache_read_tokens"`
	ThinkingTokens  int64                              `json:"thinking_tokens"`
	Steps           int                                `json:"steps"`
	CostUSD         float64                            `json:"cost_usd"`
	Models          map[string]*AccountModelUsageStats `json:"models,omitempty"`
	Buckets         map[string]*BucketQuotaUsageStats  `json:"buckets,omitempty"`
	UpdatedAtMs     int64                              `json:"updated_at_ms"`
}

type usageLedgerDiskState struct {
	Version      int                                 `json:"version"`
	Bootstrapped bool                                `json:"bootstrapped,omitempty"`
	Records      map[string]*DailyAccountUsageRecord `json:"records"` // key: YYYY-MM-DD|accountKey
	RecentRIDs   []string                            `json:"recent_rids,omitempty"`
}

// AccountUsageSummary aggregates multi-day usage, quota consumption, resets, and switches per account.
type AccountUsageSummary struct {
	AccountKey      string                   `json:"account_key"`
	AccountID       string                   `json:"account_id,omitempty"`
	AccountEmail    string                   `json:"account_email,omitempty"`
	TotalTokens     int64                    `json:"total_tokens"`
	InputTokens     int64                    `json:"input_tokens"`
	OutputTokens    int64                    `json:"output_tokens"`
	CacheReadTokens int64                    `json:"cache_read_tokens"`
	ThinkingTokens  int64                    `json:"thinking_tokens"`
	Steps           int                      `json:"steps"`
	CostUSD         float64                  `json:"cost_usd"`
	TotalQuotaPct   float64                  `json:"total_quota_pct"`
	ResetCount      int                      `json:"reset_count"`
	SwitchInCount   int                      `json:"switch_in_count"`
	SwitchOutCount  int                      `json:"switch_out_count"`
	ActiveDays      int                      `json:"active_days"`
	Models          []AccountModelUsageStats `json:"models"`
	Buckets         []BucketQuotaUsageStats  `json:"buckets"`
}

// AnalyticsSummary provides top-level KPI totals for the selected analytics window.
type AnalyticsSummary struct {
	TotalTokens     int64   `json:"total_tokens"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	ThinkingTokens  int64   `json:"thinking_tokens"`
	TotalSteps      int     `json:"total_steps"`
	TotalCostUSD    float64 `json:"total_cost_usd"`
	TotalQuotaPct   float64 `json:"total_quota_pct"`
	AccountCount    int     `json:"account_count"`
	ActiveDays      int     `json:"active_days"`
	TotalSwitches   int     `json:"total_switches"`
	TotalResets     int     `json:"total_resets"`
}

// AccountSwitchStats summarizes cumulative and in-range account switch counts.
type AccountSwitchStats struct {
	TotalCount    int    `json:"total_count"`
	ManualCount   int    `json:"manual_count"`
	AutoCount     int    `json:"auto_count"`
	ExternalCount int    `json:"external_count"`
	RangeCount    int    `json:"range_count"`
	LastSwitchAt  int64  `json:"last_switch_at,omitempty"`
	LastFromEmail string `json:"last_from_email,omitempty"`
	LastToEmail   string `json:"last_to_email,omitempty"`
}

// QuotaResetStats summarizes cumulative and in-range quota reset counts by kind.
type QuotaResetStats struct {
	TotalCount     int   `json:"total_count"`
	ScheduledCount int   `json:"scheduled_count"`
	BonusCount     int   `json:"bonus_count"`
	ReboundCount   int   `json:"rebound_count"`
	RangeCount     int   `json:"range_count"`
	LastResetAt    int64 `json:"last_reset_at,omitempty"`
}

// CockpitAnalyticsResponse is returned by GET /api/v1/cockpit/analytics.
type CockpitAnalyticsResponse struct {
	Range         string                    `json:"range"` // today | 7d | 30d | all
	AccountFilter string                    `json:"account_filter,omitempty"`
	UpdatedAt     int64                     `json:"updated_at"`
	Summary       AnalyticsSummary          `json:"summary"`
	SwitchStats   AccountSwitchStats        `json:"switch_stats"`
	ResetStats    QuotaResetStats           `json:"reset_stats"`
	Accounts      []AccountUsageSummary     `json:"accounts"`
	Buckets       []BucketQuotaUsageStats   `json:"buckets"`
	Daily         []DailyAccountUsageRecord `json:"daily"`
	Switches      []AccountSwitchEvent      `json:"switches"`
	Resets        []QuotaResetEvent         `json:"resets"`
}

// AccountSwitchHistoryResponse is returned by GetAccountSwitchHistory.
type AccountSwitchHistoryResponse struct {
	Total   int                  `json:"total"`
	Limit   int                  `json:"limit"`
	Offset  int                  `json:"offset"`
	HasMore bool                 `json:"has_more"`
	Stats   AccountSwitchStats   `json:"stats"`
	Events  []AccountSwitchEvent `json:"events"`
}

// QuotaResetHistoryResponse is returned by GetQuotaResetHistory.
type QuotaResetHistoryResponse struct {
	Total   int               `json:"total"`
	Limit   int               `json:"limit"`
	Offset  int               `json:"offset"`
	HasMore bool              `json:"has_more"`
	Stats   QuotaResetStats   `json:"stats"`
	Events  []QuotaResetEvent `json:"events"`
}

type switchHistoryStore struct {
	mu     sync.Mutex
	loaded bool
	path   string
	state  AccountSwitchHistoryState
}

type quotaResetStore struct {
	mu        sync.Mutex
	loaded    bool
	path      string
	dirty     bool
	lastFlush time.Time
	state     quotaResetDiskState
}

type usageLedgerStore struct {
	mu        sync.Mutex
	loaded    bool
	path      string
	dirty     bool
	lastFlush time.Time
	state     usageLedgerDiskState
	seenRIDs  map[string]struct{}
	ridRing   []string
}

var (
	defaultSwitchHistory = &switchHistoryStore{}
	defaultQuotaResets   = &quotaResetStore{}
	defaultUsageLedger   = &usageLedgerStore{}
)

// ResetUsageAnalyticsForTest clears all in-memory analytics caches so unit tests start isolated.
func ResetUsageAnalyticsForTest() {
	defaultSwitchHistory.mu.Lock()
	defaultSwitchHistory.loaded = false
	defaultSwitchHistory.path = ""
	defaultSwitchHistory.state = AccountSwitchHistoryState{}
	defaultSwitchHistory.mu.Unlock()

	defaultQuotaResets.mu.Lock()
	defaultQuotaResets.loaded = false
	defaultQuotaResets.path = ""
	defaultQuotaResets.dirty = false
	defaultQuotaResets.lastFlush = time.Time{}
	defaultQuotaResets.state = quotaResetDiskState{}
	defaultQuotaResets.mu.Unlock()

	defaultUsageLedger.mu.Lock()
	defaultUsageLedger.loaded = false
	defaultUsageLedger.path = ""
	defaultUsageLedger.dirty = false
	defaultUsageLedger.lastFlush = time.Time{}
	defaultUsageLedger.state = usageLedgerDiskState{}
	defaultUsageLedger.seenRIDs = nil
	defaultUsageLedger.ridRing = nil
	defaultUsageLedger.mu.Unlock()
}

func analyticsDataFilePath(filename string) string {
	dir := strings.TrimSpace(config.GetDataDir())
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, filename)
}

func roundPct2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func canonicalAccountKey(email, accountID string) string {
	if e := strings.ToLower(strings.TrimSpace(email)); e != "" {
		return e
	}
	if id := strings.ToLower(strings.TrimSpace(accountID)); id != "" {
		return id
	}
	return ""
}

func sameAccountIdentity(idA, emailA, idB, emailB string) bool {
	eA := strings.ToLower(strings.TrimSpace(emailA))
	eB := strings.ToLower(strings.TrimSpace(emailB))
	if eA != "" && eB != "" {
		return eA == eB
	}
	iA := strings.ToLower(strings.TrimSpace(idA))
	iB := strings.ToLower(strings.TrimSpace(idB))
	if iA != "" && iB != "" {
		return iA == iB
	}
	return false
}

func normalizeSwitchTrigger(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case SwitchTriggerAuto:
		return SwitchTriggerAuto
	case SwitchTriggerExternal:
		return SwitchTriggerExternal
	case SwitchTriggerManual:
		return SwitchTriggerManual
	default:
		return SwitchTriggerManual
	}
}

func poolForBucket(bucket string) string {
	switch bucket {
	case "gemini_5h", "gemini_weekly":
		return "gemini_main"
	case "claude_5h", "claude_weekly":
		return "claude"
	case "gemini_4_argon":
		return "gemini_4_argon"
	default:
		return ""
	}
}

func bucketsForPool(pool string) []string {
	switch pool {
	case "gemini_main":
		return []string{"gemini_5h", "gemini_weekly"}
	case "claude":
		return []string{"claude_5h", "claude_weekly"}
	case "gemini_4_argon":
		return []string{"gemini_4_argon"}
	default:
		return nil
	}
}

func bucketRank(bucket string) int {
	for i, b := range canonicalBucketOrder {
		if b == bucket {
			return i
		}
	}
	return len(canonicalBucketOrder)
}

func computeTokensPer1Pct(tokens int64, quotaPct float64, calibratedTotal int64) int64 {
	if quotaPct >= 0.05 && tokens > 0 {
		return int64(math.Round(float64(tokens) / quotaPct))
	}
	if calibratedTotal > 0 {
		return int64(math.Round(float64(calibratedTotal) / 100.0))
	}
	return 0
}

// ---------------------------------------------------------------------------
// 1. Account Switch History
// ---------------------------------------------------------------------------

func (s *switchHistoryStore) ensureLoadedLocked() {
	want := analyticsDataFilePath(accountSwitchHistoryFilename)
	if s.loaded && s.path == want {
		return
	}
	s.loaded = true
	s.path = want
	s.state = AccountSwitchHistoryState{
		Version: 1,
		Events:  []AccountSwitchEvent{},
	}
	if want == "" {
		return
	}
	raw, err := os.ReadFile(want)
	if err != nil {
		return
	}
	var disk AccountSwitchHistoryState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Version == 0 {
		disk.Version = 1
	}
	if disk.Events == nil {
		disk.Events = []AccountSwitchEvent{}
	}
	if len(disk.Events) > maxSwitchHistoryEvents {
		disk.Events = disk.Events[len(disk.Events)-maxSwitchHistoryEvents:]
	}
	s.state = disk
}

func (s *switchHistoryStore) saveLocked() {
	if s.path == "" {
		return
	}
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic0600(s.path, append(b, '\n'))
}

func (s *switchHistoryStore) adjustTriggerCountLocked(trigger string, delta int) {
	switch trigger {
	case SwitchTriggerAuto:
		s.state.AutoSwitchCount += delta
		if s.state.AutoSwitchCount < 0 {
			s.state.AutoSwitchCount = 0
		}
	case SwitchTriggerExternal:
		s.state.ExternalSwitchCount += delta
		if s.state.ExternalSwitchCount < 0 {
			s.state.ExternalSwitchCount = 0
		}
	default:
		s.state.ManualSwitchCount += delta
		if s.state.ManualSwitchCount < 0 {
			s.state.ManualSwitchCount = 0
		}
	}
}

func (s *switchHistoryStore) recordLocked(ev AccountSwitchEvent) AccountSwitchEvent {
	s.ensureLoadedLocked()

	ev.FromAccountID = strings.TrimSpace(ev.FromAccountID)
	ev.FromEmail = strings.TrimSpace(ev.FromEmail)
	ev.ToAccountID = strings.TrimSpace(ev.ToAccountID)
	ev.ToEmail = strings.TrimSpace(ev.ToEmail)
	ev.Reason = strings.TrimSpace(ev.Reason)
	ev.TargetBucket = strings.TrimSpace(ev.TargetBucket)
	ev.Trigger = normalizeSwitchTrigger(ev.Trigger)
	if ev.TimestampMs <= 0 {
		ev.TimestampMs = time.Now().UnixMilli()
	}
	if ev.ToEmail == "" && ev.ToAccountID == "" {
		return ev
	}

	// Fill missing "from" metadata from the last known active account when distinct.
	if ev.FromEmail == "" && s.state.LastKnownEmail != "" &&
		!sameAccountIdentity(s.state.LastKnownAccountID, s.state.LastKnownEmail, ev.ToAccountID, ev.ToEmail) {
		ev.FromEmail = s.state.LastKnownEmail
		if ev.FromAccountID == "" {
			ev.FromAccountID = s.state.LastKnownAccountID
		}
	} else if ev.FromAccountID == "" && s.state.LastKnownAccountID != "" &&
		!sameAccountIdentity(s.state.LastKnownAccountID, s.state.LastKnownEmail, ev.ToAccountID, ev.ToEmail) {
		ev.FromAccountID = s.state.LastKnownAccountID
	}

	// 60s dedup window against the most recent recorded switch to the same destination.
	if n := len(s.state.Events); n > 0 {
		last := &s.state.Events[n-1]
		diff := ev.TimestampMs - last.TimestampMs
		if diff < 0 {
			diff = -diff
		}
		if diff <= switchDedupWindowMs &&
			sameAccountIdentity(last.ToAccountID, last.ToEmail, ev.ToAccountID, ev.ToEmail) {
			// External observation shortly after manual/auto switch: do not double-count.
			if ev.Trigger == SwitchTriggerExternal {
				changed := false
				if last.ToAccountID == "" && ev.ToAccountID != "" {
					last.ToAccountID = ev.ToAccountID
					changed = true
				}
				if last.ToEmail == "" && ev.ToEmail != "" {
					last.ToEmail = ev.ToEmail
					changed = true
				}
				if s.state.LastKnownAccountID == "" && ev.ToAccountID != "" {
					s.state.LastKnownAccountID = ev.ToAccountID
					changed = true
				}
				if s.state.LastKnownEmail == "" && ev.ToEmail != "" {
					s.state.LastKnownEmail = ev.ToEmail
					changed = true
				}
				if changed {
					s.saveLocked()
				}
				return *last
			}
			// Manual/auto recorded right after an external poll caught the transition: upgrade in-place.
			if last.Trigger == SwitchTriggerExternal {
				s.adjustTriggerCountLocked(SwitchTriggerExternal, -1)
				s.adjustTriggerCountLocked(ev.Trigger, 1)
				last.Trigger = ev.Trigger
				if ev.Reason != "" {
					last.Reason = ev.Reason
				}
				if ev.TargetBucket != "" {
					last.TargetBucket = ev.TargetBucket
				}
				if ev.FromAccountID != "" {
					last.FromAccountID = ev.FromAccountID
				}
				if ev.FromEmail != "" {
					last.FromEmail = ev.FromEmail
				}
				if ev.ToAccountID != "" {
					last.ToAccountID = ev.ToAccountID
				}
				if ev.ToEmail != "" {
					last.ToEmail = ev.ToEmail
				}
				if ev.FromRemainingPct != 0 {
					last.FromRemainingPct = roundPct2(ev.FromRemainingPct)
				}
				if ev.ToRemainingPct != 0 {
					last.ToRemainingPct = roundPct2(ev.ToRemainingPct)
				}
				s.state.LastKnownAccountID = last.ToAccountID
				s.state.LastKnownEmail = last.ToEmail
				s.saveLocked()
				return *last
			}
			// Exact same trigger and same source->destination within 60s: deduplicate.
			if last.Trigger == ev.Trigger &&
				sameAccountIdentity(last.FromAccountID, last.FromEmail, ev.FromAccountID, ev.FromEmail) {
				return *last
			}
		}
	}

	ev.FromRemainingPct = roundPct2(ev.FromRemainingPct)
	ev.ToRemainingPct = roundPct2(ev.ToRemainingPct)

	s.state.TotalSwitchCount++
	s.adjustTriggerCountLocked(ev.Trigger, 1)
	ev.SwitchIndex = s.state.TotalSwitchCount
	if strings.TrimSpace(ev.ID) == "" {
		ev.ID = fmt.Sprintf("sw-%d-%d", ev.TimestampMs, ev.SwitchIndex)
	}

	s.state.LastKnownAccountID = ev.ToAccountID
	s.state.LastKnownEmail = ev.ToEmail
	s.state.Events = append(s.state.Events, ev)
	if len(s.state.Events) > maxSwitchHistoryEvents {
		s.state.Events = s.state.Events[len(s.state.Events)-maxSwitchHistoryEvents:]
	}
	s.saveLocked()
	return ev
}

// RecordAccountSwitch records an account switch event with 60s dedup and flushes atomically to disk.
func RecordAccountSwitch(ev AccountSwitchEvent) AccountSwitchEvent {
	defaultSwitchHistory.mu.Lock()
	defer defaultSwitchHistory.mu.Unlock()
	return defaultSwitchHistory.recordLocked(ev)
}

var (
	externalSwitchCbMu sync.RWMutex
	externalSwitchCb   func(ev AccountSwitchEvent, competing []CompetingAgyProcess)
)

// SetExternalSwitchCallback registers a hook invoked asynchronously when a verified external
// account switch is recorded (along with any competing interactive agy processes detected).
func SetExternalSwitchCallback(fn func(ev AccountSwitchEvent, competing []CompetingAgyProcess)) {
	externalSwitchCbMu.Lock()
	externalSwitchCb = fn
	externalSwitchCbMu.Unlock()
}

func observeActiveAccountAt(accountID, email string, now time.Time) {
	accountID = strings.TrimSpace(accountID)
	email = strings.TrimSpace(email)
	if accountID == "" && email == "" {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	defaultSwitchHistory.mu.Lock()
	defaultSwitchHistory.ensureLoadedLocked()

	prevID := defaultSwitchHistory.state.LastKnownAccountID
	prevEmail := defaultSwitchHistory.state.LastKnownEmail

	// First ever observation establishes baseline without recording a switch.
	if prevID == "" && prevEmail == "" {
		defaultSwitchHistory.state.LastKnownAccountID = accountID
		defaultSwitchHistory.state.LastKnownEmail = email
		defaultSwitchHistory.saveLocked()
		defaultSwitchHistory.mu.Unlock()
		return
	}

	if sameAccountIdentity(prevID, prevEmail, accountID, email) {
		changed := false
		if prevID == "" && accountID != "" {
			defaultSwitchHistory.state.LastKnownAccountID = accountID
			changed = true
		}
		if prevEmail == "" && email != "" {
			defaultSwitchHistory.state.LastKnownEmail = email
			changed = true
		}
		if changed {
			defaultSwitchHistory.saveLocked()
		}
		defaultSwitchHistory.mu.Unlock()
		return
	}

	prevCount := defaultSwitchHistory.state.TotalSwitchCount
	ev := defaultSwitchHistory.recordLocked(AccountSwitchEvent{
		TimestampMs:   now.UnixMilli(),
		FromAccountID: prevID,
		FromEmail:     prevEmail,
		ToAccountID:   accountID,
		ToEmail:       email,
		Trigger:       SwitchTriggerExternal,
		Reason:        "external_account_change",
	})
	recordedNew := defaultSwitchHistory.state.TotalSwitchCount > prevCount && ev.Trigger == SwitchTriggerExternal
	defaultSwitchHistory.mu.Unlock()

	if recordedNew {
		externalSwitchCbMu.RLock()
		cb := externalSwitchCb
		externalSwitchCbMu.RUnlock()
		if cb != nil {
			go func(switchEv AccountSwitchEvent) {
				cb(switchEv, DetectCompetingAgyProcesses())
			}(ev)
		}
	}
}

// ObserveActiveAccount tracks the active account and records an external switch when it changes
// without a recent manual/auto switch having already been recorded.
func ObserveActiveAccount(accountID, email string) {
	observeActiveAccountAt(accountID, email, time.Now())
}

func getLastKnownActiveAccount() (string, string) {
	defaultSwitchHistory.mu.Lock()
	defer defaultSwitchHistory.mu.Unlock()
	defaultSwitchHistory.ensureLoadedLocked()
	return defaultSwitchHistory.state.LastKnownAccountID, defaultSwitchHistory.state.LastKnownEmail
}

func snapshotSwitchHistory() AccountSwitchHistoryState {
	defaultSwitchHistory.mu.Lock()
	defer defaultSwitchHistory.mu.Unlock()
	defaultSwitchHistory.ensureLoadedLocked()
	cp := defaultSwitchHistory.state
	cp.Events = append([]AccountSwitchEvent(nil), defaultSwitchHistory.state.Events...)
	return cp
}

// GetAccountSwitchHistory returns paginated account switch events (newest first) and summary stats.
func GetAccountSwitchHistory(limit, offset int, triggerFilter string) AccountSwitchHistoryResponse {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	trig := strings.ToLower(strings.TrimSpace(triggerFilter))

	st := snapshotSwitchHistory()
	filtered := make([]AccountSwitchEvent, 0, len(st.Events))
	for i := len(st.Events) - 1; i >= 0; i-- {
		ev := st.Events[i]
		if trig != "" && !strings.EqualFold(ev.Trigger, trig) {
			continue
		}
		filtered = append(filtered, ev)
	}

	total := len(filtered)
	page := []AccountSwitchEvent{}
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = append(page, filtered[offset:end]...)
	}

	stats := AccountSwitchStats{
		TotalCount:    st.TotalSwitchCount,
		ManualCount:   st.ManualSwitchCount,
		AutoCount:     st.AutoSwitchCount,
		ExternalCount: st.ExternalSwitchCount,
		RangeCount:    total,
	}
	if len(st.Events) > 0 {
		last := st.Events[len(st.Events)-1]
		stats.LastSwitchAt = last.TimestampMs
		stats.LastFromEmail = last.FromEmail
		stats.LastToEmail = last.ToEmail
	}

	return AccountSwitchHistoryResponse{
		Total:   total,
		Limit:   limit,
		Offset:  offset,
		HasMore: offset+len(page) < total,
		Stats:   stats,
		Events:  page,
	}
}

// ---------------------------------------------------------------------------
// 2. Quota Reset Records & Window Tracker
// ---------------------------------------------------------------------------

func (s *quotaResetStore) ensureLoadedLocked() {
	want := analyticsDataFilePath(quotaResetEventsFilename)
	if s.loaded && s.path == want {
		return
	}
	s.loaded = true
	s.path = want
	s.dirty = false
	s.lastFlush = time.Time{}
	s.state = quotaResetDiskState{
		Version:  1,
		Trackers: make(map[string]*bucketWindowTracker),
		Events:   []QuotaResetEvent{},
	}
	if want == "" {
		return
	}
	raw, err := os.ReadFile(want)
	if err != nil {
		return
	}
	var disk quotaResetDiskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Version == 0 {
		disk.Version = 1
	}
	if disk.Trackers == nil {
		disk.Trackers = make(map[string]*bucketWindowTracker)
	}
	for _, tr := range disk.Trackers {
		if tr != nil && !tr.HasQuotaReading && tr.LastObservedMs > 0 {
			tr.HasQuotaReading = true
		}
	}
	if disk.Events == nil {
		disk.Events = []QuotaResetEvent{}
	}
	if len(disk.Events) > maxQuotaResetEvents {
		disk.Events = disk.Events[len(disk.Events)-maxQuotaResetEvents:]
	}
	// Backfill kind counters if loading an older file without them.
	if disk.TotalResetCount == 0 && len(disk.Events) > 0 {
		disk.TotalResetCount = len(disk.Events)
	}
	if disk.ScheduledCount == 0 && disk.BonusCount == 0 && disk.ReboundCount == 0 && len(disk.Events) > 0 {
		for _, ev := range disk.Events {
			switch ev.ResetKind {
			case QuotaResetKindBonus:
				disk.BonusCount++
			case QuotaResetKindRebound:
				disk.ReboundCount++
			default:
				disk.ScheduledCount++
			}
		}
	}
	s.state = disk
}

func (s *quotaResetStore) saveLocked(force bool) {
	if s.path == "" || (!force && !s.dirty) {
		return
	}
	if !force && !s.lastFlush.IsZero() && time.Since(s.lastFlush) < quotaResetTrackerFlushDebounce {
		return
	}
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return
	}
	if writeFileAtomic0600(s.path, append(b, '\n')) == nil {
		s.dirty = false
		s.lastFlush = time.Now()
	}
}

func classifyQuotaResetKind(bucket string, prevPct, curPct float64, prevResetMs, nowMs int64, resetShifted bool) string {
	earlyMargin := bonusEarlyMarginShort
	if bucket == "gemini_weekly" || bucket == "claude_weekly" {
		earlyMargin = bonusEarlyMarginWeekly
	}
	jump := curPct - prevPct
	isEarly := prevResetMs > 0 && nowMs < prevResetMs-earlyMargin.Milliseconds()

	if isEarly && curPct >= 95.0 && jump >= quotaResetJumpMinPct && (jump >= 20.0 || resetShifted) {
		return QuotaResetKindBonus
	}
	if resetShifted {
		return QuotaResetKindScheduled
	}
	if prevResetMs > 0 && nowMs >= prevResetMs-earlyMargin.Milliseconds() && curPct >= 95.0 {
		return QuotaResetKindScheduled
	}
	return QuotaResetKindRebound
}

type ledgerQuotaDelta struct {
	date         string
	accountKey   string
	accountID    string
	accountEmail string
	bucket       string
	pctDelta     float64
	resetDelta   int
	tsMs         int64
}

func collectAccountsFromSnapshot(resp *CockpitQuotaResponse) []*AccountQuota {
	if resp == nil {
		return nil
	}
	byKey := make(map[string]int, len(resp.Accounts)+1)
	list := make([]*AccountQuota, 0, len(resp.Accounts)+1)
	for i := range resp.Accounts {
		acc := resp.Accounts[i]
		key := canonicalAccountKey(acc.Email, acc.ID)
		if key == "" {
			continue
		}
		accCopy := acc
		if idx, exists := byKey[key]; exists {
			list[idx] = &accCopy
		} else {
			byKey[key] = len(list)
			list = append(list, &accCopy)
		}
	}
	if resp.CurrentAccount != nil {
		key := canonicalAccountKey(resp.CurrentAccount.Email, resp.CurrentAccount.ID)
		if key != "" {
			accCopy := *resp.CurrentAccount
			if idx, exists := byKey[key]; exists {
				list[idx] = &accCopy
			} else {
				byKey[key] = len(list)
				list = append(list, &accCopy)
			}
		}
	}
	return list
}

// ObserveQuotaSnapshot inspects all accounts and non-placeholder, non-mirrored quota buckets in resp:
// - detects external active-account switches,
// - records quota % consumption deltas into the daily ledger and per-bucket window trackers,
// - detects scheduled, bonus_early, and rebound resets and flushes reset events immediately.
func ObserveQuotaSnapshot(resp *CockpitQuotaResponse, now time.Time) {
	if resp == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	// 1. Observe active account for external switch detection (skip when CurrentAccount was only
	// resolved from Cockpit fallback files because live Language Server identity was unavailable).
	if !resp.CurrentAccountFallback {
		if resp.CurrentAccount != nil {
			observeActiveAccountAt(resp.CurrentAccount.ID, resp.CurrentAccount.Email, now)
		} else {
			for i := range resp.Accounts {
				if resp.Accounts[i].IsCurrent {
					observeActiveAccountAt(resp.Accounts[i].ID, resp.Accounts[i].Email, now)
					break
				}
			}
		}
	}

	accounts := collectAccountsFromSnapshot(resp)
	if len(accounts) == 0 {
		return
	}

	nowMs := now.UnixMilli()
	dateStr := now.Format("2006-01-02")
	var ledgerDeltas []ledgerQuotaDelta
	mustFlushResets := false

	type bucketMetricRef struct {
		key    string
		metric *QuotaMetric
	}

	defaultQuotaResets.mu.Lock()
	defaultQuotaResets.ensureLoadedLocked()

	for _, acc := range accounts {
		acctKey := canonicalAccountKey(acc.Email, acc.ID)
		if acctKey == "" {
			continue
		}
		metrics := []bucketMetricRef{
			{key: "gemini_5h", metric: acc.Gemini5h},
			{key: "gemini_weekly", metric: acc.GeminiWeekly},
			{key: "claude_5h", metric: acc.Claude5h},
			{key: "claude_weekly", metric: acc.ClaudeWeekly},
			{key: "gemini_4_argon", metric: acc.Gemini4Argon},
		}
		for _, item := range metrics {
			m := item.metric
			if m == nil || m.IsPlaceholder {
				continue
			}
			// Suppress mirrored Gemini 4 Argon when upstream folds Argon into the main Gemini pool.
			if item.key == "gemini_4_argon" &&
				(isQuotaMetricMirrored(m, acc.Gemini5h) || isQuotaMetricMirrored(m, acc.GeminiWeekly)) {
				continue
			}

			curPct := roundPct2(effectiveQuotaFraction(m) * 100.0)
			resetAt, hasReset := parseQuotaResetTime(m.ResetTime)
			var resetMs int64
			if hasReset {
				resetMs = resetAt.UnixMilli()
			}

			trackerKey := acctKey + "|" + item.key
			prev := defaultQuotaResets.state.Trackers[trackerKey]
			if prev == nil || !prev.HasQuotaReading {
				if prev == nil {
					prev = &bucketWindowTracker{
						Bucket:        item.key,
						WindowStartMs: nowMs,
					}
					defaultQuotaResets.state.Trackers[trackerKey] = prev
				}
				prev.AccountID = acc.ID
				prev.AccountEmail = acc.Email
				prev.HasQuotaReading = true
				prev.LastPct = curPct
				prev.LastObservedMs = nowMs
				if acc.UpdatedAt > 0 {
					prev.LastMetricUpdatedAtMs = acc.UpdatedAt
				}
				if hasReset {
					prev.LastResetMs = resetMs
					prev.LastResetRaw = m.ResetTime
				}
				if prev.WindowStartMs == 0 {
					prev.WindowStartMs = nowMs
				}
				defaultQuotaResets.dirty = true
				continue
			}

			// Guard against out-of-order / stale cached snapshots arriving after a fresher live reading
			// (e.g. during daemon restart when BuildQuotaResponse falls back to an older remote cache).
			if acc.UpdatedAt > 0 && prev.LastMetricUpdatedAtMs > 0 && acc.UpdatedAt < prev.LastMetricUpdatedAtMs {
				continue
			}

			if acc.ID != "" {
				prev.AccountID = acc.ID
			}
			if acc.Email != "" {
				prev.AccountEmail = acc.Email
			}

			resetShifted := hasReset && prev.LastResetMs > 0 && (resetMs-prev.LastResetMs) > quotaResetShiftThresholdMs
			deltaDown := prev.LastPct - curPct
			jumpedUp := (curPct - prev.LastPct) >= quotaResetJumpMinPct

			if resetShifted && deltaDown > quotaConsumptionMinDeltaPct {
				// Quota decreased while the reset timestamp moved forward (e.g. a full 100% bucket
				// had its first spend and opened a new rolling window: 100% -> 98.46%).
				// Never misclassify a decrease as a bonus/scheduled reset, and never lose the delta.
				if prev.LastPct >= 99.5 {
					prev.WindowStartMs = nowMs
					prev.WindowConsumedPct = 0
					if prev.LastResetMs > 0 && prev.LastResetMs < nowMs {
						prev.WindowTokens = 0
						prev.WindowInput = 0
						prev.WindowOutput = 0
						prev.WindowCache = 0
						prev.WindowSteps = 0
					}
				}
				prev.WindowConsumedPct += deltaDown
				ledgerDeltas = append(ledgerDeltas, ledgerQuotaDelta{
					date:         dateStr,
					accountKey:   acctKey,
					accountID:    prev.AccountID,
					accountEmail: prev.AccountEmail,
					bucket:       item.key,
					pctDelta:     deltaDown,
					tsMs:         nowMs,
				})
				defaultQuotaResets.dirty = true
			} else if resetShifted || jumpedUp {
				// Emit a reset event whenever quota actually jumped or the prior window had usage
				// (and remaining quota did not decrease).
				// This avoids spamming noise for untouched 100% idle backup accounts whose clock rolls over.
				hasPriorActivity := jumpedUp || prev.LastPct < 99.5 || prev.WindowConsumedPct > quotaConsumptionMinDeltaPct || prev.WindowTokens > 0
				if hasPriorActivity {
					kind := classifyQuotaResetKind(item.key, prev.LastPct, curPct, prev.LastResetMs, nowMs, resetShifted)
					defaultQuotaResets.state.TotalResetCount++
					switch kind {
					case QuotaResetKindBonus:
						defaultQuotaResets.state.BonusCount++
					case QuotaResetKindRebound:
						defaultQuotaResets.state.ReboundCount++
					default:
						defaultQuotaResets.state.ScheduledCount++
					}
					ev := QuotaResetEvent{
						ID:                 fmt.Sprintf("qr-%d-%d", nowMs, defaultQuotaResets.state.TotalResetCount),
						TimestampMs:        nowMs,
						AccountID:          prev.AccountID,
						AccountEmail:       prev.AccountEmail,
						Bucket:             item.key,
						ResetKind:          kind,
						BeforePct:          roundPct2(prev.LastPct),
						AfterPct:           curPct,
						PrevResetTime:      prev.LastResetRaw,
						NewResetTime:       m.ResetTime,
						PriorWindowUsedPct: roundPct2(prev.WindowConsumedPct),
						PriorWindowTokens:  prev.WindowTokens,
						PriorWindowInput:   prev.WindowInput,
						PriorWindowOutput:  prev.WindowOutput,
						PriorWindowCache:   prev.WindowCache,
						PriorWindowSteps:   prev.WindowSteps,
					}
					defaultQuotaResets.state.Events = append(defaultQuotaResets.state.Events, ev)
					if len(defaultQuotaResets.state.Events) > maxQuotaResetEvents {
						defaultQuotaResets.state.Events = defaultQuotaResets.state.Events[len(defaultQuotaResets.state.Events)-maxQuotaResetEvents:]
					}
					ledgerDeltas = append(ledgerDeltas, ledgerQuotaDelta{
						date:         dateStr,
						accountKey:   acctKey,
						accountID:    prev.AccountID,
						accountEmail: prev.AccountEmail,
						bucket:       item.key,
						resetDelta:   1,
						tsMs:         nowMs,
					})
					mustFlushResets = true
				}

				// Reset per-window accumulators for the new cycle.
				prev.WindowStartMs = nowMs
				prev.WindowConsumedPct = 0
				prev.WindowTokens = 0
				prev.WindowInput = 0
				prev.WindowOutput = 0
				prev.WindowCache = 0
				prev.WindowSteps = 0
				defaultQuotaResets.dirty = true
			} else if deltaDown > quotaConsumptionMinDeltaPct {
				prev.WindowConsumedPct += deltaDown
				ledgerDeltas = append(ledgerDeltas, ledgerQuotaDelta{
					date:         dateStr,
					accountKey:   acctKey,
					accountID:    prev.AccountID,
					accountEmail: prev.AccountEmail,
					bucket:       item.key,
					pctDelta:     deltaDown,
					tsMs:         nowMs,
				})
				defaultQuotaResets.dirty = true
			}

			if prev.LastPct != curPct || (hasReset && prev.LastResetMs != resetMs) {
				defaultQuotaResets.dirty = true
			}
			prev.LastPct = curPct
			prev.LastObservedMs = nowMs
			if acc.UpdatedAt > prev.LastMetricUpdatedAtMs {
				prev.LastMetricUpdatedAtMs = acc.UpdatedAt
			}
			if hasReset {
				prev.LastResetMs = resetMs
				prev.LastResetRaw = m.ResetTime
			}
		}
	}

	defaultQuotaResets.saveLocked(mustFlushResets)
	defaultQuotaResets.mu.Unlock()

	if len(ledgerDeltas) > 0 {
		applyQuotaDeltasToLedger(ledgerDeltas)
	}
}

func addTokensToWindowTrackers(acctKey, pool string, total, input, output, cacheRead int64) {
	if acctKey == "" || acctKey == unattributedAccountKey || pool == "" || total <= 0 {
		return
	}
	buckets := bucketsForPool(pool)
	if len(buckets) == 0 {
		return
	}

	defaultQuotaResets.mu.Lock()
	defer defaultQuotaResets.mu.Unlock()
	defaultQuotaResets.ensureLoadedLocked()

	updated := false
	for _, b := range buckets {
		key := acctKey + "|" + b
		tr := defaultQuotaResets.state.Trackers[key]
		if tr == nil || !tr.HasQuotaReading {
			continue
		}
		tr.WindowTokens += total
		tr.WindowInput += input
		tr.WindowOutput += output
		tr.WindowCache += cacheRead
		tr.WindowSteps++
		updated = true
	}
	if updated {
		defaultQuotaResets.dirty = true
		defaultQuotaResets.saveLocked(false)
	}
}

func snapshotQuotaResets() quotaResetDiskState {
	defaultQuotaResets.mu.Lock()
	defer defaultQuotaResets.mu.Unlock()
	defaultQuotaResets.ensureLoadedLocked()
	cp := defaultQuotaResets.state
	cp.Events = append([]QuotaResetEvent(nil), defaultQuotaResets.state.Events...)
	return cp
}

// GetQuotaResetHistory returns paginated quota reset events (newest first) and summary stats.
func GetQuotaResetHistory(limit, offset int, accountFilter, bucketFilter string) QuotaResetHistoryResponse {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	acctFilt := strings.ToLower(strings.TrimSpace(accountFilter))
	bucketFilt := strings.ToLower(strings.TrimSpace(bucketFilter))

	st := snapshotQuotaResets()
	filtered := make([]QuotaResetEvent, 0, len(st.Events))
	var fSched, fBonus, fRebound int
	for i := len(st.Events) - 1; i >= 0; i-- {
		ev := st.Events[i]
		if acctFilt != "" &&
			!strings.EqualFold(ev.AccountEmail, acctFilt) &&
			!strings.EqualFold(ev.AccountID, acctFilt) {
			continue
		}
		if bucketFilt != "" && !strings.EqualFold(ev.Bucket, bucketFilt) {
			continue
		}
		filtered = append(filtered, ev)
		switch ev.ResetKind {
		case QuotaResetKindBonus:
			fBonus++
		case QuotaResetKindRebound:
			fRebound++
		default:
			fSched++
		}
	}

	total := len(filtered)
	page := []QuotaResetEvent{}
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = append(page, filtered[offset:end]...)
	}

	stats := QuotaResetStats{
		TotalCount:     st.TotalResetCount,
		ScheduledCount: st.ScheduledCount,
		BonusCount:     st.BonusCount,
		ReboundCount:   st.ReboundCount,
		RangeCount:     total,
	}
	if acctFilt != "" || bucketFilt != "" {
		stats.TotalCount = total
		stats.ScheduledCount = fSched
		stats.BonusCount = fBonus
		stats.ReboundCount = fRebound
	}
	if len(filtered) > 0 {
		stats.LastResetAt = filtered[0].TimestampMs
	} else if len(st.Events) > 0 && acctFilt == "" && bucketFilt == "" {
		stats.LastResetAt = st.Events[len(st.Events)-1].TimestampMs
	}

	return QuotaResetHistoryResponse{
		Total:   total,
		Limit:   limit,
		Offset:  offset,
		HasMore: offset+len(page) < total,
		Stats:   stats,
		Events:  page,
	}
}

// ---------------------------------------------------------------------------
// 3. Daily Account / Model / Bucket Usage Ledger
// ---------------------------------------------------------------------------

func (s *usageLedgerStore) markRIDSeenLocked(rid string) bool {
	if rid == "" {
		return false
	}
	if s.seenRIDs == nil {
		s.seenRIDs = make(map[string]struct{}, 256)
	}
	if _, dup := s.seenRIDs[rid]; dup {
		return true
	}
	s.seenRIDs[rid] = struct{}{}
	s.ridRing = append(s.ridRing, rid)
	if len(s.ridRing) > maxLedgerSeenRIDs {
		evict := s.ridRing[0]
		s.ridRing = s.ridRing[1:]
		delete(s.seenRIDs, evict)
	}
	return false
}

func (s *usageLedgerStore) getOrCreateRecordLocked(dateStr, acctKey, accountID, accountEmail string, tsMs int64) *DailyAccountUsageRecord {
	recKey := dateStr + "|" + acctKey
	rec := s.state.Records[recKey]
	if rec == nil {
		rec = &DailyAccountUsageRecord{
			Date:         dateStr,
			AccountKey:   acctKey,
			AccountID:    accountID,
			AccountEmail: accountEmail,
			Models:       make(map[string]*AccountModelUsageStats),
			Buckets:      make(map[string]*BucketQuotaUsageStats),
			UpdatedAtMs:  tsMs,
		}
		s.state.Records[recKey] = rec
	} else {
		if rec.Models == nil {
			rec.Models = make(map[string]*AccountModelUsageStats)
		}
		if rec.Buckets == nil {
			rec.Buckets = make(map[string]*BucketQuotaUsageStats)
		}
		if rec.AccountID == "" && accountID != "" {
			rec.AccountID = accountID
		}
		if rec.AccountEmail == "" && accountEmail != "" {
			rec.AccountEmail = accountEmail
		}
		if tsMs > rec.UpdatedAtMs {
			rec.UpdatedAtMs = tsMs
		}
	}
	return rec
}

func (s *usageLedgerStore) bootstrapFromLegacyPoolEventsLocked() {
	legacyPath := poolUsageFilePath()
	if legacyPath == "" {
		return
	}
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		return
	}
	var st poolUsageDiskState
	if err := json.Unmarshal(raw, &st); err != nil || len(st.Events) == 0 {
		return
	}
	for _, ev := range st.Events {
		if ev.TS <= 0 || ev.Tokens <= 0 {
			continue
		}
		rid := strings.TrimSpace(ev.ResponseID)
		if rid != "" && s.markRIDSeenLocked(rid) {
			continue
		}
		ts := time.UnixMilli(ev.TS)
		dateStr := ts.Format("2006-01-02")
		email := strings.TrimSpace(ev.AccountEmail)
		acctKey := canonicalAccountKey(email, "")
		if acctKey == "" {
			acctKey = unattributedAccountKey
		}

		modelName := strings.TrimSpace(ev.Model)
		if modelName != "" {
			if resolved := resolveGenMetadataModelName("", modelName, modelName); resolved != "" && !strings.EqualFold(resolved, "default") {
				modelName = resolved
			}
		} else {
			switch ev.Pool {
			case "gemini_main":
				modelName = "Gemini"
			case "claude":
				modelName = "Claude"
			case "gemini_4_argon":
				modelName = "Gemini 4 Argon"
			default:
				modelName = "Unknown"
			}
		}

		input := ev.InputTokens
		output := ev.OutputTokens
		cacheRead := ev.CacheReadTokens
		thinking := ev.ThinkingTokens
		total := ev.Tokens
		var cost float64
		if input > 0 || output > 0 || cacheRead > 0 {
			cost = CalculateCostUSD(modelName, input, cacheRead, output)
		}

		s.addTokenStatsLocked(dateStr, acctKey, "", email, modelName, ev.Pool, total, input, cacheRead, output, thinking, cost, ev.TS)
		s.dirty = true
	}
}

func (s *usageLedgerStore) ensureLoadedLocked() {
	want := analyticsDataFilePath(quotaUsageLedgerFilename)
	if s.loaded && s.path == want {
		return
	}
	s.loaded = true
	s.path = want
	s.dirty = false
	s.lastFlush = time.Time{}
	s.seenRIDs = make(map[string]struct{}, 256)
	s.ridRing = nil
	s.state = usageLedgerDiskState{
		Version: 1,
		Records: make(map[string]*DailyAccountUsageRecord),
	}
	if want == "" {
		return
	}
	raw, err := os.ReadFile(want)
	if err != nil {
		// Ledger file does not exist yet: bootstrap once from existing quota_usage_events.json.
		s.bootstrapFromLegacyPoolEventsLocked()
		s.state.Bootstrapped = true
		return
	}
	var disk usageLedgerDiskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		s.state.Bootstrapped = true
		return
	}
	if disk.Version == 0 {
		disk.Version = 1
	}
	if disk.Records == nil {
		disk.Records = make(map[string]*DailyAccountUsageRecord)
	}
	for _, rid := range disk.RecentRIDs {
		s.markRIDSeenLocked(strings.TrimSpace(rid))
	}
	s.state = disk
	if !s.state.Bootstrapped && len(s.state.Records) == 0 {
		s.bootstrapFromLegacyPoolEventsLocked()
		s.state.Bootstrapped = true
	}
}

func (s *usageLedgerStore) addTokenStatsLocked(
	dateStr, acctKey, acctID, acctEmail, modelName, pool string,
	total, input, cacheRead, output, thinking int64,
	cost float64,
	tsMs int64,
) {
	rec := s.getOrCreateRecordLocked(dateStr, acctKey, acctID, acctEmail, tsMs)
	rec.TotalTokens += total
	rec.InputTokens += input
	rec.OutputTokens += output
	rec.CacheReadTokens += cacheRead
	rec.ThinkingTokens += thinking
	rec.Steps++
	rec.CostUSD = roundCost4(rec.CostUSD + cost)

	m := rec.Models[modelName]
	if m == nil {
		m = &AccountModelUsageStats{
			Model: modelName,
			Pool:  pool,
		}
		rec.Models[modelName] = m
	}
	m.TotalTokens += total
	m.InputTokens += input
	m.OutputTokens += output
	m.CacheReadTokens += cacheRead
	m.ThinkingTokens += thinking
	m.Steps++
	m.CostUSD = roundCost4(m.CostUSD + cost)

	for _, b := range bucketsForPool(pool) {
		bs := rec.Buckets[b]
		if bs == nil {
			bs = &BucketQuotaUsageStats{
				Bucket: b,
				Pool:   pool,
			}
			rec.Buckets[b] = bs
		}
		bs.TokensConsumed += total
		bs.InputTokens += input
		bs.OutputTokens += output
		bs.CacheReadTokens += cacheRead
		bs.ThinkingTokens += thinking
		bs.Steps++
		bs.TokensPer1Pct = computeTokensPer1Pct(bs.TokensConsumed, bs.QuotaPctConsumed, bs.CalibratedTotalToks)
	}
}

func (s *usageLedgerStore) pruneRetentionLocked(now time.Time) {
	cutoffDate := now.AddDate(0, 0, -usageLedgerRetentionDays).Format("2006-01-02")
	for k, rec := range s.state.Records {
		if rec == nil || (rec.Date != "" && rec.Date < cutoffDate) {
			delete(s.state.Records, k)
		}
	}
}

func (s *usageLedgerStore) saveLocked(force bool) {
	if s.path == "" || (!force && !s.dirty) {
		return
	}
	if !force && !s.lastFlush.IsZero() && time.Since(s.lastFlush) < usageLedgerFlushDebounce {
		return
	}
	s.pruneRetentionLocked(time.Now())
	if len(s.ridRing) > persistedLedgerSeenRIDs {
		s.state.RecentRIDs = append([]string(nil), s.ridRing[len(s.ridRing)-persistedLedgerSeenRIDs:]...)
	} else if len(s.ridRing) > 0 {
		s.state.RecentRIDs = append([]string(nil), s.ridRing...)
	} else {
		s.state.RecentRIDs = nil
	}
	b, err := json.Marshal(s.state)
	if err != nil {
		return
	}
	if writeFileAtomic0600(s.path, b) == nil {
		s.dirty = false
		s.lastFlush = time.Now()
	}
}

func applyQuotaDeltasToLedger(deltas []ledgerQuotaDelta) {
	if len(deltas) == 0 {
		return
	}
	defaultUsageLedger.mu.Lock()
	defaultUsageLedger.ensureLoadedLocked()
	for _, d := range deltas {
		rec := defaultUsageLedger.getOrCreateRecordLocked(d.date, d.accountKey, d.accountID, d.accountEmail, d.tsMs)
		bs := rec.Buckets[d.bucket]
		if bs == nil {
			bs = &BucketQuotaUsageStats{
				Bucket: d.bucket,
				Pool:   poolForBucket(d.bucket),
			}
			rec.Buckets[d.bucket] = bs
		}
		if d.pctDelta > 0 {
			bs.QuotaPctConsumed = roundPct2(bs.QuotaPctConsumed + d.pctDelta)
		}
		if d.resetDelta > 0 {
			bs.ResetCount += d.resetDelta
		}
		bs.TokensPer1Pct = computeTokensPer1Pct(bs.TokensConsumed, bs.QuotaPctConsumed, bs.CalibratedTotalToks)
		defaultUsageLedger.dirty = true
	}
	defaultUsageLedger.saveLocked(false)
	defaultUsageLedger.mu.Unlock()
}

// RecordAccountTokenUsage records per-account, per-model, and per-bucket token usage with
// responseID deduplication, updates active quota window trackers, and debounces ledger persistence.
func RecordAccountTokenUsage(ts time.Time, accountEmail, model string, input, cacheRead, output, thinking int64, responseID string) {
	if input < 0 {
		input = 0
	}
	if cacheRead < 0 {
		cacheRead = 0
	}
	if output < 0 {
		output = 0
	}
	if thinking < 0 {
		thinking = 0
	}
	total := input + cacheRead + output
	if total <= 0 {
		if thinking <= 0 {
			return
		}
		total = thinking
	}
	if ts.IsZero() {
		ts = time.Now()
	}

	email := strings.TrimSpace(accountEmail)
	var acctID string
	// For live unattributed events (within 5 minutes of now), fall back to the active account if known.
	if email == "" {
		age := time.Since(ts)
		if age < 0 {
			age = -age
		}
		if age <= 5*time.Minute {
			acctID, email = getLastKnownActiveAccount()
		}
	}
	acctKey := canonicalAccountKey(email, acctID)
	if acctKey == "" {
		acctKey = unattributedAccountKey
	}

	resolved := resolveGenMetadataModelName("", model, model)
	modelName := strings.TrimSpace(resolved)
	if modelName == "" || strings.EqualFold(modelName, "default") {
		modelName = strings.TrimSpace(model)
	}
	if modelName == "" {
		modelName = "Unknown"
	}

	pool := PoolKeyForModel(modelName)
	if pool == "" {
		pool = PoolKeyForModel(model)
	}

	rid := strings.TrimSpace(responseID)
	cost := CalculateCostUSD(modelName, input, cacheRead, output)
	dateStr := ts.Format("2006-01-02")
	tsMs := ts.UnixMilli()

	defaultUsageLedger.mu.Lock()
	defaultUsageLedger.ensureLoadedLocked()
	if rid != "" && defaultUsageLedger.markRIDSeenLocked(rid) {
		defaultUsageLedger.mu.Unlock()
		return
	}
	defaultUsageLedger.addTokenStatsLocked(dateStr, acctKey, acctID, email, modelName, pool, total, input, cacheRead, output, thinking, cost, tsMs)
	defaultUsageLedger.dirty = true
	defaultUsageLedger.saveLocked(false)
	defaultUsageLedger.mu.Unlock()

	addTokensToWindowTrackers(acctKey, pool, total, input, output, cacheRead)
}

// FlushUsageAnalytics immediately persists any pending usage ledger and quota tracker state to disk.
func FlushUsageAnalytics() {
	defaultUsageLedger.mu.Lock()
	if defaultUsageLedger.loaded && defaultUsageLedger.dirty {
		defaultUsageLedger.saveLocked(true)
	}
	defaultUsageLedger.mu.Unlock()

	defaultQuotaResets.mu.Lock()
	if defaultQuotaResets.loaded && defaultQuotaResets.dirty {
		defaultQuotaResets.saveLocked(true)
	}
	defaultQuotaResets.mu.Unlock()
}

// ---------------------------------------------------------------------------
// 4. Unified Analytics Query
// ---------------------------------------------------------------------------

func resolveAnalyticsRange(rangeKey string, now time.Time) (canonicalRange string, minDate string, minTsMs int64) {
	loc := now.Location()
	y, m, d := now.Date()
	startOfToday := time.Date(y, m, d, 0, 0, 0, 0, loc)

	switch strings.ToLower(strings.TrimSpace(rangeKey)) {
	case "today", "1d":
		return "today", startOfToday.Format("2006-01-02"), startOfToday.UnixMilli()
	case "30d":
		start := startOfToday.AddDate(0, 0, -29)
		return "30d", start.Format("2006-01-02"), start.UnixMilli()
	case "all":
		return "all", "", 0
	default:
		start := startOfToday.AddDate(0, 0, -6)
		return "7d", start.Format("2006-01-02"), start.UnixMilli()
	}
}

func accountMatchesFilter(filter, acctKey, acctID, acctEmail string) bool {
	if filter == "" {
		return true
	}
	return strings.EqualFold(acctKey, filter) ||
		strings.EqualFold(acctEmail, filter) ||
		strings.EqualFold(acctID, filter)
}

// GetUsageAnalytics returns aggregated account/model/bucket usage, quota % vs token correlation,
// account switch history, and quota reset records for the requested time window.
func GetUsageAnalytics(rangeKey, accountFilter string, limit int) CockpitAnalyticsResponse {
	now := time.Now()
	canonRange, minDate, minTsMs := resolveAnalyticsRange(rangeKey, now)
	acctFilt := strings.ToLower(strings.TrimSpace(accountFilter))
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	// Snapshot each store independently (no nested locks).
	defaultUsageLedger.mu.Lock()
	defaultUsageLedger.ensureLoadedLocked()
	rawRecords := make([]DailyAccountUsageRecord, 0, len(defaultUsageLedger.state.Records))
	for _, rec := range defaultUsageLedger.state.Records {
		if rec == nil {
			continue
		}
		if minDate != "" && rec.Date < minDate {
			continue
		}
		if !accountMatchesFilter(acctFilt, rec.AccountKey, rec.AccountID, rec.AccountEmail) {
			continue
		}
		// Deep copy record so callers cannot mutate store state.
		cp := *rec
		if len(rec.Models) > 0 {
			cp.Models = make(map[string]*AccountModelUsageStats, len(rec.Models))
			for mk, mv := range rec.Models {
				if mv != nil {
					mvCopy := *mv
					cp.Models[mk] = &mvCopy
				}
			}
		}
		if len(rec.Buckets) > 0 {
			cp.Buckets = make(map[string]*BucketQuotaUsageStats, len(rec.Buckets))
			for bk, bv := range rec.Buckets {
				if bv != nil {
					bvCopy := *bv
					cp.Buckets[bk] = &bvCopy
				}
			}
		}
		rawRecords = append(rawRecords, cp)
	}
	defaultUsageLedger.mu.Unlock()

	calSnapshot := snapshotQuotaCalibration()
	switchState := snapshotSwitchHistory()
	resetState := snapshotQuotaResets()

	// Sort daily records newest date first, then highest tokens.
	sort.Slice(rawRecords, func(i, j int) bool {
		if rawRecords[i].Date != rawRecords[j].Date {
			return rawRecords[i].Date > rawRecords[j].Date
		}
		if rawRecords[i].TotalTokens != rawRecords[j].TotalTokens {
			return rawRecords[i].TotalTokens > rawRecords[j].TotalTokens
		}
		return rawRecords[i].AccountKey < rawRecords[j].AccountKey
	})

	// Enrich daily record buckets with calibration fallback and TokensPer1Pct.
	for i := range rawRecords {
		rec := &rawRecords[i]
		for bKey, bs := range rec.Buckets {
			if cal, ok := calSnapshot[rec.AccountKey+"|"+bKey]; ok && cal.CalibratedTotalToks > 0 {
				bs.CalibratedTotalToks = cal.CalibratedTotalToks
			}
			bs.QuotaPctConsumed = roundPct2(bs.QuotaPctConsumed)
			bs.TokensPer1Pct = computeTokensPer1Pct(bs.TokensConsumed, bs.QuotaPctConsumed, bs.CalibratedTotalToks)
		}
	}

	// Aggregate per-account summaries, global bucket summaries, and active days.
	type acctAgg struct {
		summary AccountUsageSummary
		days    map[string]struct{}
		models  map[string]*AccountModelUsageStats
		buckets map[string]*BucketQuotaUsageStats
	}
	acctAggs := make(map[string]*acctAgg)
	getAcctAgg := func(key, id, email string) *acctAgg {
		if key == "" {
			key = canonicalAccountKey(email, id)
		}
		if key == "" {
			key = unattributedAccountKey
		}
		a := acctAggs[key]
		if a == nil {
			a = &acctAgg{
				summary: AccountUsageSummary{
					AccountKey:   key,
					AccountID:    id,
					AccountEmail: email,
				},
				days:    make(map[string]struct{}),
				models:  make(map[string]*AccountModelUsageStats),
				buckets: make(map[string]*BucketQuotaUsageStats),
			}
			acctAggs[key] = a
		} else {
			if a.summary.AccountID == "" && id != "" {
				a.summary.AccountID = id
			}
			if a.summary.AccountEmail == "" && email != "" {
				a.summary.AccountEmail = email
			}
		}
		return a
	}

	globalBuckets := make(map[string]*BucketQuotaUsageStats)
	activeDays := make(map[string]struct{})
	var summary AnalyticsSummary

	for _, rec := range rawRecords {
		if rec.Date != "" {
			activeDays[rec.Date] = struct{}{}
		}
		agg := getAcctAgg(rec.AccountKey, rec.AccountID, rec.AccountEmail)
		if rec.Date != "" {
			agg.days[rec.Date] = struct{}{}
		}

		agg.summary.TotalTokens += rec.TotalTokens
		agg.summary.InputTokens += rec.InputTokens
		agg.summary.OutputTokens += rec.OutputTokens
		agg.summary.CacheReadTokens += rec.CacheReadTokens
		agg.summary.ThinkingTokens += rec.ThinkingTokens
		agg.summary.Steps += rec.Steps
		agg.summary.CostUSD = roundCost4(agg.summary.CostUSD + rec.CostUSD)

		summary.TotalTokens += rec.TotalTokens
		summary.InputTokens += rec.InputTokens
		summary.OutputTokens += rec.OutputTokens
		summary.CacheReadTokens += rec.CacheReadTokens
		summary.ThinkingTokens += rec.ThinkingTokens
		summary.TotalSteps += rec.Steps
		summary.TotalCostUSD = roundCost4(summary.TotalCostUSD + rec.CostUSD)

		for mName, mv := range rec.Models {
			if mv == nil {
				continue
			}
			am := agg.models[mName]
			if am == nil {
				am = &AccountModelUsageStats{Model: mv.Model, Pool: mv.Pool}
				agg.models[mName] = am
			}
			am.TotalTokens += mv.TotalTokens
			am.InputTokens += mv.InputTokens
			am.OutputTokens += mv.OutputTokens
			am.CacheReadTokens += mv.CacheReadTokens
			am.ThinkingTokens += mv.ThinkingTokens
			am.Steps += mv.Steps
			am.CostUSD = roundCost4(am.CostUSD + mv.CostUSD)
		}

		for bKey, bv := range rec.Buckets {
			if bv == nil {
				continue
			}
			ab := agg.buckets[bKey]
			if ab == nil {
				ab = &BucketQuotaUsageStats{Bucket: bv.Bucket, Pool: bv.Pool}
				agg.buckets[bKey] = ab
			}
			ab.QuotaPctConsumed = roundPct2(ab.QuotaPctConsumed + bv.QuotaPctConsumed)
			ab.TokensConsumed += bv.TokensConsumed
			ab.InputTokens += bv.InputTokens
			ab.OutputTokens += bv.OutputTokens
			ab.CacheReadTokens += bv.CacheReadTokens
			ab.ThinkingTokens += bv.ThinkingTokens
			ab.Steps += bv.Steps
			ab.ResetCount += bv.ResetCount
			if bv.CalibratedTotalToks > ab.CalibratedTotalToks {
				ab.CalibratedTotalToks = bv.CalibratedTotalToks
			}

			gb := globalBuckets[bKey]
			if gb == nil {
				gb = &BucketQuotaUsageStats{Bucket: bv.Bucket, Pool: bv.Pool}
				globalBuckets[bKey] = gb
			}
			gb.QuotaPctConsumed = roundPct2(gb.QuotaPctConsumed + bv.QuotaPctConsumed)
			gb.TokensConsumed += bv.TokensConsumed
			gb.InputTokens += bv.InputTokens
			gb.OutputTokens += bv.OutputTokens
			gb.CacheReadTokens += bv.CacheReadTokens
			gb.ThinkingTokens += bv.ThinkingTokens
			gb.Steps += bv.Steps
			gb.ResetCount += bv.ResetCount
		}
	}

	// Filter switches by range & accountFilter (newest first).
	switchesInRange := make([]AccountSwitchEvent, 0)
	var swMatchedAll, swManualAll, swAutoAll, swExternalAll int
	var lastMatchedSw *AccountSwitchEvent
	for i := len(switchState.Events) - 1; i >= 0; i-- {
		ev := switchState.Events[i]
		matchFrom := accountMatchesFilter(acctFilt, canonicalAccountKey(ev.FromEmail, ev.FromAccountID), ev.FromAccountID, ev.FromEmail)
		matchTo := accountMatchesFilter(acctFilt, canonicalAccountKey(ev.ToEmail, ev.ToAccountID), ev.ToAccountID, ev.ToEmail)
		if acctFilt != "" && !matchFrom && !matchTo {
			continue
		}
		swMatchedAll++
		if lastMatchedSw == nil {
			evCopy := ev
			lastMatchedSw = &evCopy
		}
		switch ev.Trigger {
		case SwitchTriggerAuto:
			swAutoAll++
		case SwitchTriggerExternal:
			swExternalAll++
		default:
			swManualAll++
		}
		if minTsMs > 0 && ev.TimestampMs < minTsMs {
			continue
		}
		switchesInRange = append(switchesInRange, ev)
		if toKey := canonicalAccountKey(ev.ToEmail, ev.ToAccountID); toKey != "" && accountMatchesFilter(acctFilt, toKey, ev.ToAccountID, ev.ToEmail) {
			getAcctAgg(toKey, ev.ToAccountID, ev.ToEmail).summary.SwitchInCount++
		}
		if fromKey := canonicalAccountKey(ev.FromEmail, ev.FromAccountID); fromKey != "" && accountMatchesFilter(acctFilt, fromKey, ev.FromAccountID, ev.FromEmail) {
			getAcctAgg(fromKey, ev.FromAccountID, ev.FromEmail).summary.SwitchOutCount++
		}
	}

	switchStats := AccountSwitchStats{
		TotalCount:    switchState.TotalSwitchCount,
		ManualCount:   switchState.ManualSwitchCount,
		AutoCount:     switchState.AutoSwitchCount,
		ExternalCount: switchState.ExternalSwitchCount,
		RangeCount:    len(switchesInRange),
	}
	if acctFilt != "" {
		switchStats.TotalCount = swMatchedAll
		switchStats.ManualCount = swManualAll
		switchStats.AutoCount = swAutoAll
		switchStats.ExternalCount = swExternalAll
	}
	if lastMatchedSw != nil {
		switchStats.LastSwitchAt = lastMatchedSw.TimestampMs
		switchStats.LastFromEmail = lastMatchedSw.FromEmail
		switchStats.LastToEmail = lastMatchedSw.ToEmail
	}

	// Filter resets by range & accountFilter (newest first).
	resetsInRange := make([]QuotaResetEvent, 0)
	var qrMatchedAll, qrSchedAll, qrBonusAll, qrReboundAll int
	var lastMatchedReset *QuotaResetEvent
	for i := len(resetState.Events) - 1; i >= 0; i-- {
		ev := resetState.Events[i]
		key := canonicalAccountKey(ev.AccountEmail, ev.AccountID)
		if !accountMatchesFilter(acctFilt, key, ev.AccountID, ev.AccountEmail) {
			continue
		}
		qrMatchedAll++
		if lastMatchedReset == nil {
			evCopy := ev
			lastMatchedReset = &evCopy
		}
		switch ev.ResetKind {
		case QuotaResetKindBonus:
			qrBonusAll++
		case QuotaResetKindRebound:
			qrReboundAll++
		default:
			qrSchedAll++
		}
		if minTsMs > 0 && ev.TimestampMs < minTsMs {
			continue
		}
		resetsInRange = append(resetsInRange, ev)
		if key != "" {
			getAcctAgg(key, ev.AccountID, ev.AccountEmail)
		}
	}

	resetStats := QuotaResetStats{
		TotalCount:     resetState.TotalResetCount,
		ScheduledCount: resetState.ScheduledCount,
		BonusCount:     resetState.BonusCount,
		ReboundCount:   resetState.ReboundCount,
		RangeCount:     len(resetsInRange),
	}
	if acctFilt != "" {
		resetStats.TotalCount = qrMatchedAll
		resetStats.ScheduledCount = qrSchedAll
		resetStats.BonusCount = qrBonusAll
		resetStats.ReboundCount = qrReboundAll
	}
	if lastMatchedReset != nil {
		resetStats.LastResetAt = lastMatchedReset.TimestampMs
	}

	// Merge calibration totals into any account buckets that exist or have calibration data.
	accountsOut := make([]AccountUsageSummary, 0, len(acctAggs))
	for _, agg := range acctAggs {
		agg.summary.ActiveDays = len(agg.days)
		modelsSlice := make([]AccountModelUsageStats, 0, len(agg.models))
		for _, mv := range agg.models {
			modelsSlice = append(modelsSlice, *mv)
		}
		sort.Slice(modelsSlice, func(i, j int) bool {
			if modelsSlice[i].TotalTokens != modelsSlice[j].TotalTokens {
				return modelsSlice[i].TotalTokens > modelsSlice[j].TotalTokens
			}
			return modelsSlice[i].Model < modelsSlice[j].Model
		})
		agg.summary.Models = modelsSlice

		bucketsSlice := make([]BucketQuotaUsageStats, 0, len(agg.buckets))
		var acctQuotaPct float64
		var acctResets int
		for bKey, bv := range agg.buckets {
			if cal, ok := calSnapshot[agg.summary.AccountKey+"|"+bKey]; ok && cal.CalibratedTotalToks > 0 {
				bv.CalibratedTotalToks = cal.CalibratedTotalToks
			}
			bv.QuotaPctConsumed = roundPct2(bv.QuotaPctConsumed)
			bv.TokensPer1Pct = computeTokensPer1Pct(bv.TokensConsumed, bv.QuotaPctConsumed, bv.CalibratedTotalToks)
			acctQuotaPct += bv.QuotaPctConsumed
			acctResets += bv.ResetCount
			bucketsSlice = append(bucketsSlice, *bv)
		}
		sort.Slice(bucketsSlice, func(i, j int) bool {
			ri, rj := bucketRank(bucketsSlice[i].Bucket), bucketRank(bucketsSlice[j].Bucket)
			if ri != rj {
				return ri < rj
			}
			return bucketsSlice[i].Bucket < bucketsSlice[j].Bucket
		})
		agg.summary.Buckets = bucketsSlice
		agg.summary.TotalQuotaPct = roundPct2(acctQuotaPct)
		agg.summary.ResetCount = acctResets
		accountsOut = append(accountsOut, agg.summary)
	}
	sort.Slice(accountsOut, func(i, j int) bool {
		if accountsOut[i].TotalTokens != accountsOut[j].TotalTokens {
			return accountsOut[i].TotalTokens > accountsOut[j].TotalTokens
		}
		if accountsOut[i].TotalQuotaPct != accountsOut[j].TotalQuotaPct {
			return accountsOut[i].TotalQuotaPct > accountsOut[j].TotalQuotaPct
		}
		return accountsOut[i].AccountKey < accountsOut[j].AccountKey
	})

	bucketsOut := make([]BucketQuotaUsageStats, 0, len(globalBuckets))
	var totalQuotaPct float64
	for _, gb := range globalBuckets {
		gb.QuotaPctConsumed = roundPct2(gb.QuotaPctConsumed)
		gb.TokensPer1Pct = computeTokensPer1Pct(gb.TokensConsumed, gb.QuotaPctConsumed, gb.CalibratedTotalToks)
		totalQuotaPct += gb.QuotaPctConsumed
		bucketsOut = append(bucketsOut, *gb)
	}
	sort.Slice(bucketsOut, func(i, j int) bool {
		ri, rj := bucketRank(bucketsOut[i].Bucket), bucketRank(bucketsOut[j].Bucket)
		if ri != rj {
			return ri < rj
		}
		return bucketsOut[i].Bucket < bucketsOut[j].Bucket
	})

	summary.TotalQuotaPct = roundPct2(totalQuotaPct)
	summary.AccountCount = len(accountsOut)
	summary.ActiveDays = len(activeDays)
	summary.TotalSwitches = len(switchesInRange)
	summary.TotalResets = len(resetsInRange)

	if len(switchesInRange) > limit {
		switchesInRange = switchesInRange[:limit]
	}
	if len(resetsInRange) > limit {
		resetsInRange = resetsInRange[:limit]
	}

	return CockpitAnalyticsResponse{
		Range:         canonRange,
		AccountFilter: strings.TrimSpace(accountFilter),
		UpdatedAt:     now.UnixMilli(),
		Summary:       summary,
		SwitchStats:   switchStats,
		ResetStats:    resetStats,
		Accounts:      accountsOut,
		Buckets:       bucketsOut,
		Daily:         rawRecords,
		Switches:      switchesInRange,
		Resets:        resetsInRange,
	}
}
