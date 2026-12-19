package store

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"
)

const (
	// MicroUSDPerUSD is 1e6 micro-USD per 1 USD, eliminating float drift in billing.
	MicroUSDPerUSD int64 = 1_000_000
	// MultiplierScale is 10_000 units per 1x (supports up to 4 decimal places).
	MultiplierScale int64 = 10_000
	// DefaultBaseMicroUSD is $50.00 / week for 1x.
	DefaultBaseMicroUSD int64 = 50 * MicroUSDPerUSD
	// DefaultMultiplierUnits is 1x for newly created tokens.
	DefaultMultiplierUnits int64 = 10_000
	// BucketSeconds is the 5-minute time-series bucket granularity.
	BucketSeconds int64 = 300
	// BucketRetentionSeconds keeps 7 full days of time-series buckets.
	BucketRetentionSeconds int64 = 7 * 24 * 3600
	// DefaultTimezone is Asia/Shanghai (Monday 00:00 weekly reset).
	DefaultTimezone = "Asia/Shanghai"
)

var shanghaiLoc = func() *time.Location {
	loc, err := time.LoadLocation(DefaultTimezone)
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}()

// WeekBounds returns the Monday 00:00:00 Asia/Shanghai start and next Monday 00:00:00 reset
// unix timestamps (seconds) for the given instant.
func WeekBounds(now time.Time) (weekStart int64, resetsAt int64) {
	local := now.In(shanghaiLoc)
	// Go's time.Weekday: Sunday=0, Monday=1, ..., Saturday=6.
	daysSinceMonday := (int(local.Weekday()) + 6) % 7
	monday := time.Date(local.Year(), local.Month(), local.Day()-daysSinceMonday, 0, 0, 0, 0, shanghaiLoc)
	nextMonday := monday.AddDate(0, 0, 7)
	return monday.Unix(), nextMonday.Unix()
}

// DayIndexInWeek returns 0 for Monday .. 6 for Sunday in Asia/Shanghai.
func DayIndexInWeek(ts time.Time) int {
	local := ts.In(shanghaiLoc)
	return (int(local.Weekday()) + 6) % 7
}

// ComputeWeeklyLimitMicroUSD returns nil when multiplierUnits == 0 (unlimited),
// otherwise floor(baseMicroUSD * multiplierUnits / 10000) using exact integer math.
func ComputeWeeklyLimitMicroUSD(baseMicroUSD, multiplierUnits int64) *int64 {
	if multiplierUnits <= 0 {
		return nil
	}
	if baseMicroUSD <= 0 {
		zero := int64(0)
		return &zero
	}
	b := new(big.Int).Mul(big.NewInt(baseMicroUSD), big.NewInt(multiplierUnits))
	b.Quo(b, big.NewInt(MultiplierScale))
	v := b.Int64()
	return &v
}

// USDToMicroUSD converts a floating-point USD value into exact rounded micro-USD.
func USDToMicroUSD(usd float64) int64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd <= 0 {
		return 0
	}
	return int64(math.Round(usd * float64(MicroUSDPerUSD)))
}

// PluginConfig is decoded from CPA's config.yaml under plugins.configs.cpa-kaname.
type PluginConfig struct {
	Enabled                  bool    `yaml:"enabled"`
	StateFile                string  `yaml:"state_file"`
	BaseWeeklyUSD            float64 `yaml:"base_weekly_usd,omitempty"`
	GlobalWeightedRoundRobin *bool   `yaml:"global_weighted_round_robin,omitempty"`
}

func DefaultPluginConfig() PluginConfig {
	return PluginConfig{
		Enabled:   true,
		StateFile: "cpa-kaname-state.json",
	}
}

// ModelPrice defines per-model pricing in USD per 1M tokens (or fixed per-call USD).
type ModelPrice struct {
	Model                string  `json:"model" yaml:"model"`
	BillingMode          string  `json:"billing_mode,omitempty" yaml:"billing_mode,omitempty"` // "tokens" (default) | "per_call"
	InputPerMillion      float64 `json:"input_per_million" yaml:"input_per_million"`
	OutputPerMillion     float64 `json:"output_per_million" yaml:"output_per_million"`
	CacheReadPerMillion  float64 `json:"cache_read_per_million" yaml:"cache_read_per_million"`
	CacheWritePerMillion float64 `json:"cache_write_per_million" yaml:"cache_write_per_million"`
	PerCallUSD           float64 `json:"per_call_usd,omitempty" yaml:"per_call_usd,omitempty"`
}

// AliasTarget defines an optional upstream mapping target for a model alias.
type AliasTarget struct {
	Provider    string `json:"provider" yaml:"provider"`
	TargetModel string `json:"target_model" yaml:"target_model"`
	Group       string `json:"group,omitempty" yaml:"group,omitempty"`
}

// AliasMapping optionally maps a requested alias to upstream provider/model targets.
type AliasMapping struct {
	Alias    string        `json:"alias" yaml:"alias"`
	Dispatch string        `json:"dispatch,omitempty" yaml:"dispatch,omitempty"` // "priority" | "round-robin"
	Targets  []AliasTarget `json:"targets" yaml:"targets"`
}

// BillingSettings holds global quota base, scheduling mode, pricing table, and optional aliases.
type BillingSettings struct {
	Revision                 int            `json:"revision"`
	BaseMicroUSD             int64          `json:"base_micro_usd"`
	Timezone                 string         `json:"timezone"`
	DefaultCredentialGroup   string         `json:"default_credential_group,omitempty"`
	GlobalWeightedRoundRobin bool           `json:"global_weighted_round_robin"`
	Models                   []ModelPrice   `json:"models"`
	Aliases                  []AliasMapping `json:"aliases,omitempty"`
}

// TokenStatus is either "active" or "disabled".
type TokenStatus string

const (
	TokenStatusActive   TokenStatus = "active"
	TokenStatusDisabled TokenStatus = "disabled"
)

// TokenRecord represents one managed downstream API key.
type TokenRecord struct {
	ID                  string      `json:"id"`
	SeqID               int         `json:"seq_id"`
	Name                string      `json:"name"`
	Status              TokenStatus `json:"status"`
	Revision            int         `json:"revision"`
	KeyHash             string      `json:"key_hash"`
	PlainKey            string      `json:"plain_key,omitempty"`
	KeyPreview          string      `json:"key_preview"`
	MultiplierUnits     int64       `json:"multiplier_units"` // 10000 = 1x, 0 = unlimited
	RPM                 int         `json:"rpm"`              // 0 = unlimited
	CredentialGroup     string      `json:"credential_group,omitempty"`
	AllowedModels       []string    `json:"allowed_models,omitempty"`
	BlockedModels       []string    `json:"blocked_models,omitempty"`
	AllowedAccounts     []string    `json:"allowed_accounts,omitempty"`
	BlockedAccounts     []string    `json:"blocked_accounts,omitempty"`
	AllowModelsEndpoint bool        `json:"allow_models_endpoint"`
	CreatedAt           time.Time   `json:"created_at"`
	UpdatedAt           time.Time   `json:"updated_at"`
}

// ModelUsageStats tracks token & USD totals for one model.
type ModelUsageStats struct {
	Model            string `json:"model"`
	Requests         int64  `json:"requests"`
	Failed           int64  `json:"failed,omitempty"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	ReasoningTokens  int64  `json:"reasoning_tokens,omitempty"`
	CostMicroUSD     int64  `json:"cost_micro_usd"`
}

// WeeklySourceLedger holds weekly spend and usage attributed to a single origin
// (runtime requests observed by this plugin, or a migrated legacy baseline).
type WeeklySourceLedger struct {
	UsedMicroUSD     int64                       `json:"used_micro_usd"`
	Requests         int64                       `json:"requests"`
	Failed           int64                       `json:"failed,omitempty"`
	InputTokens      int64                       `json:"input_tokens"`
	OutputTokens     int64                       `json:"output_tokens"`
	CacheReadTokens  int64                       `json:"cache_read_tokens"`
	CacheWriteTokens int64                       `json:"cache_write_tokens"`
	ReasoningTokens  int64                       `json:"reasoning_tokens,omitempty"`
	DailyMicroUSD    [7]int64                    `json:"daily_micro_usd,omitempty"`
	ByModel          map[string]*ModelUsageStats `json:"by_model,omitempty"`
}

// WeeklyLedgerEntry holds current-week usage for one token (reset every Mon 00:00 Asia/Shanghai).
// Top-level totals are always materialized from Runtime + LegacyBaseline + Unattributed via syncWeeklyTotals.
type WeeklyLedgerEntry struct {
	WeekStart        int64                       `json:"week_start"`
	UsedMicroUSD     int64                       `json:"used_micro_usd"`
	Requests         int64                       `json:"requests"`
	Failed           int64                       `json:"failed,omitempty"`
	InputTokens      int64                       `json:"input_tokens"`
	OutputTokens     int64                       `json:"output_tokens"`
	CacheReadTokens  int64                       `json:"cache_read_tokens"`
	CacheWriteTokens int64                       `json:"cache_write_tokens"`
	ReasoningTokens  int64                       `json:"reasoning_tokens,omitempty"`
	DailyMicroUSD    [7]int64                    `json:"daily_micro_usd"`
	ByModel          map[string]*ModelUsageStats `json:"by_model,omitempty"`
	Runtime          *WeeklySourceLedger         `json:"runtime,omitempty"`
	LegacyBaseline   *WeeklySourceLedger         `json:"legacy_baseline,omitempty"`
	Unattributed     *WeeklySourceLedger         `json:"unattributed,omitempty"`
}

// TimeBucket aggregates requests and tokens for one 5-minute window for one key.
type TimeBucket struct {
	StartTS          int64                       `json:"start_ts"`
	Total            int64                       `json:"total"`
	Success          int64                       `json:"success"`
	Failed           int64                       `json:"failed,omitempty"`
	InputTokens      int64                       `json:"input_tokens"`
	OutputTokens     int64                       `json:"output_tokens"`
	CacheReadTokens  int64                       `json:"cache_read_tokens"`
	CacheWriteTokens int64                       `json:"cache_write_tokens"`
	ReasoningTokens  int64                       `json:"reasoning_tokens,omitempty"`
	CostMicroUSD     int64                       `json:"cost_micro_usd"`
	ByModel          map[string]*ModelUsageStats `json:"by_model,omitempty"`
}

// WeeklyHistory holds the previous week's aggregate daily micro-USD totals and
// per-token non-timestamped weekly summaries so 7-day analytics survive Monday rollover.
type WeeklyHistory struct {
	WeekStart         int64                   `json:"week_start"`
	ProvenanceVersion int                     `json:"provenance_version,omitempty"`
	DailyMicroUSD     [7]int64                `json:"daily_micro_usd"`
	LegacyWeekly      []LegacyWeeklyUsageItem `json:"legacy_weekly,omitempty"`
}

// PersistedState is the on-disk JSON state file.
type PersistedState struct {
	Version      int                           `json:"version"`
	NextSeqID    int                           `json:"next_seq_id"`
	Settings     BillingSettings               `json:"settings"`
	Tokens       []TokenRecord                 `json:"tokens"`
	Weekly       map[string]*WeeklyLedgerEntry `json:"weekly,omitempty"`
	PreviousWeek *WeeklyHistory                `json:"previous_week,omitempty"`
	Buckets      map[string][]*TimeBucket      `json:"buckets,omitempty"`
	UpdatedAt    time.Time                     `json:"updated_at"`
}

// UsageDetail mirrors CPA's usage.handle token payload.
type UsageDetail struct {
	InputTokens         int64 `json:"InputTokens"`
	OutputTokens        int64 `json:"OutputTokens"`
	ReasoningTokens     int64 `json:"ReasoningTokens"`
	CachedTokens        int64 `json:"CachedTokens"`
	CacheReadTokens     int64 `json:"CacheReadTokens"`
	CacheCreationTokens int64 `json:"CacheCreationTokens"`
	TotalTokens         int64 `json:"TotalTokens"`
}

// QuotaView is the public quota + weekly usage view returned to the management UI.
type QuotaView struct {
	TokenID             string      `json:"token_id"`
	SeqID               int         `json:"seq_id"`
	Name                string      `json:"name"`
	Status              TokenStatus `json:"status"`
	Revision            int         `json:"revision"`
	KeyPreview          string      `json:"key_preview"`
	PlainKey            string      `json:"plain_key,omitempty"`
	Copyable            bool        `json:"copyable"`
	MultiplierUnits     int64       `json:"multiplier_units"`
	BaseMicroUSD        int64       `json:"base_micro_usd"`
	LimitMicroUSD       *int64      `json:"limit_micro_usd"`
	UsedMicroUSD        int64       `json:"used_micro_usd"`
	RemainingMicroUSD   *int64      `json:"remaining_micro_usd"`
	OverageMicroUSD     int64       `json:"overage_micro_usd"`
	WeeklyRequests      int64       `json:"weekly_requests"`
	WeeklyFailed        int64       `json:"weekly_failed"`
	WeeklyTokens        int64       `json:"weekly_tokens"`
	WeeklyInputTokens   int64       `json:"weekly_input_tokens"`
	WeeklyOutputTokens  int64       `json:"weekly_output_tokens"`
	WeeklyCacheRead     int64       `json:"weekly_cache_read_tokens"`
	WeeklyCacheWrite    int64       `json:"weekly_cache_write_tokens"`
	WeekStart           int64       `json:"week_start"`
	ResetsAt            int64       `json:"resets_at"`
	RPM                 int         `json:"rpm"`
	CredentialGroup     string      `json:"credential_group,omitempty"`
	AllowedModels       []string    `json:"allowed_models,omitempty"`
	BlockedModels       []string    `json:"blocked_models,omitempty"`
	AllowedAccounts     []string    `json:"allowed_accounts,omitempty"`
	BlockedAccounts     []string    `json:"blocked_accounts,omitempty"`
	AllowModelsEndpoint bool        `json:"allow_models_endpoint"`
	CreatedAt           time.Time   `json:"created_at"`
	UpdatedAt           time.Time   `json:"updated_at"`
}

// TokenDetailView is returned for the right-side detail drawer and personal usage page.
type TokenDetailView struct {
	Quota      QuotaView         `json:"quota"`
	ModelCosts []ModelUsageStats `json:"model_costs"`
}

// KeyUsageSeries represents one token's time-range usage breakdown (matching /bbb/usage).
type KeyUsageSeries struct {
	TokenID          string            `json:"token_id"`
	SeqID            int               `json:"seq_id"`
	TokenName        string            `json:"token_name"`
	Total            int64             `json:"total"`
	Success          int64             `json:"success"`
	Failed           int64             `json:"failed"`
	InputTokens      int64             `json:"input_tokens"`
	OutputTokens     int64             `json:"output_tokens"`
	CacheReadTokens  int64             `json:"cache_read_tokens"`
	CacheWriteTokens int64             `json:"cache_write_tokens"`
	ReasoningTokens  int64             `json:"reasoning_tokens"`
	CostMicroUSD     int64             `json:"cost_micro_usd"`
	Buckets          []TimeBucket      `json:"buckets"`
	Models           []ModelUsageStats `json:"models"`
}

// LegacyWeeklyUsageItem represents non-timestamped weekly-granularity spend
// (either migrated from cpa-key-policy or carried over from a pre-upgrade state file)
// that cannot be plotted on 5-minute buckets.
type LegacyWeeklyUsageItem struct {
	TokenID          string            `json:"token_id"`
	SeqID            int               `json:"seq_id"`
	TokenName        string            `json:"token_name"`
	WeekStart        int64             `json:"week_start"`
	Source           string            `json:"source,omitempty"` // "legacy_migration" | "unattributed"
	Requests         int64             `json:"requests"`
	InputTokens      int64             `json:"input_tokens"`
	OutputTokens     int64             `json:"output_tokens"`
	CacheReadTokens  int64             `json:"cache_read_tokens"`
	CacheWriteTokens int64             `json:"cache_write_tokens"`
	CostMicroUSD              int64             `json:"cost_micro_usd"`
	OverlapUncertain          bool              `json:"overlap_uncertain,omitempty"`
	OverlapBucketCostMicroUSD int64             `json:"overlap_bucket_cost_micro_usd,omitempty"`
	Models                    []ModelUsageStats `json:"models,omitempty"`
}

// UsageReportResponse is returned by GET .../usage.
type UsageReportResponse struct {
	StartTS      int64                   `json:"start_ts"`
	EndTS        int64                   `json:"end_ts"`
	IntervalSecs int64                   `json:"interval_secs"`
	Keys         []KeyUsageSeries        `json:"keys"`
	LegacyWeekly []LegacyWeeklyUsageItem `json:"legacy_weekly,omitempty"`
}

// NormalizeStringList trims, deduplicates (case-preserving, case-insensitive dedup), and drops blanks.
func NormalizeStringList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MatchesModelPattern supports exact match (case-insensitive) and trailing wildcard ("gpt-5*").
func MatchesModelPattern(model, pattern string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	p := strings.ToLower(strings.TrimSpace(pattern))
	if m == "" || p == "" {
		return false
	}
	if p == "*" {
		return true
	}
	if strings.HasSuffix(p, "*") {
		return strings.HasPrefix(m, strings.TrimSuffix(p, "*"))
	}
	return m == p
}

// FormatScopeSummary formats a short human-readable scope tag.
func FormatScopeSummary(t TokenRecord) string {
	parts := make([]string, 0, 3)
	if len(t.AllowedModels) > 0 {
		parts = append(parts, fmt.Sprintf("%d models", len(t.AllowedModels)))
	}
	if t.CredentialGroup != "" {
		parts = append(parts, t.CredentialGroup)
	}
	if len(t.AllowedAccounts) > 0 {
		parts = append(parts, fmt.Sprintf("%d accounts", len(t.AllowedAccounts)))
	}
	if len(parts) == 0 {
		return "all"
	}
	return strings.Join(parts, " · ")
}
