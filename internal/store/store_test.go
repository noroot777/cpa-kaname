package store

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func newTestStore(t *testing.T, now time.Time) (*Store, *time.Time) {
	t.Helper()
	clock := now
	st := NewStore()
	st.SetClock(func() time.Time { return clock })
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: statePath}); err != nil {
		t.Fatalf("configure store: %v", err)
	}
	return st, &clock
}

func TestWeekBoundsAsiaShanghai(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	// Sunday 2026-12-20 23:30 Asia/Shanghai belongs to the week starting Mon 2026-12-14 00:00 CST
	sun := time.Date(2026, 12, 20, 23, 30, 0, 0, loc)
	start, reset := WeekBounds(sun)
	wantStart := time.Date(2026, 12, 14, 0, 0, 0, 0, loc).Unix()
	wantReset := time.Date(2026, 12, 21, 0, 0, 0, 0, loc).Unix()
	if start != wantStart || reset != wantReset {
		t.Fatalf("Sunday bounds = (%d, %d), want (%d, %d)", start, reset, wantStart, wantReset)
	}

	// Monday 2026-12-21 00:00:01 Asia/Shanghai starts the new week
	mon := time.Date(2026, 12, 21, 0, 0, 1, 0, loc)
	start2, _ := WeekBounds(mon)
	if start2 != wantReset {
		t.Fatalf("Monday start = %d, want %d", start2, wantReset)
	}
}

func TestPricingAndCacheSemantics(t *testing.T) {
	prices := DefaultModelPrices()

	// Subset provider (OpenAI / Codex gpt-5.4): InputTokens=1_000_000 includes CachedTokens=800_000
	// Regular input = 200_000 @ $2.50/1M = $0.50
	// Cache read    = 800_000 @ $0.25/1M = $0.20
	// Output        = 100_000 @ $10/1M   = $1.00
	// Total         = $1.70 = 1_700_000 micro-USD
	cost, regIn, outTok, cacheR, cacheW := ComputeUsageCostMicroUSD(prices, "gpt-5.4", UsageDetail{
		InputTokens:  1_000_000,
		CachedTokens: 800_000,
		OutputTokens: 100_000,
	})
	if cost != 1_700_000 || regIn != 200_000 || outTok != 100_000 || cacheR != 800_000 || cacheW != 0 {
		t.Fatalf("subset billing = (%d, %d, %d, %d, %d), want (1700000, 200000, 100000, 800000, 0)",
			cost, regIn, outTok, cacheR, cacheW)
	}

	// Additive provider (Claude): InputTokens=200_000 is separate from CacheReadTokens=800_000 and CacheCreationTokens=100_000
	// claude-sonnet-4-20250514 matches claude-sonnet*: in=$3, out=$15, cacheR=$0.30, cacheW=$3.75
	// 200k*3 + 800k*0.30 + 100k*3.75 + 100k*15 = 600k + 240k + 375k + 1500k = 2_715_000 micro-USD
	costC, regInC, _, cacheRC, cacheWC := ComputeUsageCostMicroUSD(prices, "claude-sonnet-4-20250514", UsageDetail{
		InputTokens:         200_000,
		CacheReadTokens:     800_000,
		CacheCreationTokens: 100_000,
		OutputTokens:        100_000,
	})
	if costC != 2_715_000 || regInC != 200_000 || cacheRC != 800_000 || cacheWC != 100_000 {
		t.Fatalf("additive billing = (%d, %d, %d, %d), want (2715000, 200000, 800000, 100000)",
			costC, regInC, cacheRC, cacheWC)
	}

	// Per-call image model
	costImg, _, _, _, _ := ComputeUsageCostMicroUSD(prices, "gpt-image-1", UsageDetail{})
	if costImg != 80_000 {
		t.Fatalf("per_call billing = %d, want 80000", costImg)
	}
}

func TestQuotaEnforcementAndImmediateAdjustment(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	st, clock := newTestStore(t, now)

	// Set 1x base = $10.00
	cfg := st.Settings()
	cfg.BaseMicroUSD = 10 * MicroUSDPerUSD
	if _, err := st.UpdateSettings(cfg, &cfg.Revision); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	// Create 1x token (limit = $10.00)
	view, plain, err := st.CreateToken(CreateTokenInput{Name: "Alice"})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if view.LimitMicroUSD == nil || *view.LimitMicroUSD != 10*MicroUSDPerUSD {
		t.Fatalf("initial limit = %v, want 10 USD", view.LimitMicroUSD)
	}

	headers := http.Header{"Authorization": []string{"Bearer " + plain}}
	body := []byte(`{"model":"gpt-5.4"}`)

	// Allowed initially
	dec := st.Authenticate(http.MethodPost, "/v1/responses", headers, nil, body)
	if !dec.Allowed {
		t.Fatalf("expected allowed initially, got reason=%s", dec.Reason)
	}

	// Record $10.50 usage (output 1_050_000 @ $10/1M = $10.50)
	ok := st.RecordUsage(plain, "gpt-5.4", "gpt-5.4", false, UsageDetail{OutputTokens: 1_050_000})
	if !ok {
		t.Fatalf("RecordUsage returned false")
	}

	// Generation request should now be blocked for weekly_quota_exceeded
	dec = st.Authenticate(http.MethodPost, "/v1/responses", headers, nil, body)
	if dec.Allowed || !dec.QuotaExceeded {
		t.Fatalf("expected quota exceeded, got allowed=%v reason=%s", dec.Allowed, dec.Reason)
	}

	// GET /v1/models should still be allowed even when quota exhausted!
	decModels := st.Authenticate(http.MethodGet, "/v1/models", headers, nil, nil)
	if !decModels.Allowed || !decModels.ModelList {
		t.Fatalf("expected /v1/models allowed when exhausted, got allowed=%v reason=%s", decModels.Allowed, decModels.Reason)
	}

	// Raise multiplier to 2x ($20.00) -> takes effect immediately, used ($10.50) preserved!
	twoX := int64(20_000)
	updated, err := st.UpdateToken(UpdateTokenInput{
		ID:               view.TokenID,
		ExpectedRevision: &view.Revision,
		MultiplierUnits:  &twoX,
	})
	if err != nil {
		t.Fatalf("update multiplier: %v", err)
	}
	if updated.UsedMicroUSD != 10_500_000 || updated.RemainingMicroUSD == nil || *updated.RemainingMicroUSD != 9_500_000 {
		t.Fatalf("after 2x: used=%d rem=%v, want used=10500000 rem=9500000", updated.UsedMicroUSD, updated.RemainingMicroUSD)
	}
	dec = st.Authenticate(http.MethodPost, "/v1/responses", headers, nil, body)
	if !dec.Allowed {
		t.Fatalf("expected allowed after raising quota, got reason=%s", dec.Reason)
	}

	// Advance clock to next Monday 00:01 Asia/Shanghai -> weekly quota resets to 0!
	*clock = time.Date(2026, 12, 21, 0, 1, 0, 0, loc)
	detail, err := st.TokenDetail(view.TokenID)
	if err != nil {
		t.Fatalf("token detail: %v", err)
	}
	if detail.Quota.UsedMicroUSD != 0 {
		t.Fatalf("expected weekly used reset to 0 on Monday, got %d", detail.Quota.UsedMicroUSD)
	}
}

func TestUnlimitedMultiplierZeroAndModelScope(t *testing.T) {
	st, _ := newTestStore(t, time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	zero := int64(0)
	view, plain, err := st.CreateToken(CreateTokenInput{
		Name:            "Unlimited Member",
		MultiplierUnits: &zero,
		AllowedModels:   []string{"gpt-5*"},
		BlockedModels:   []string{"gpt-5.4-pro"},
		RPM:             2,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if view.LimitMicroUSD != nil || view.RemainingMicroUSD != nil {
		t.Fatalf("0x token must have nil limit and nil remaining")
	}

	headers := http.Header{"Authorization": []string{"Bearer " + plain}}

	// Blocked model rejected
	if d := st.Authenticate("POST", "/v1/chat/completions", headers, nil, []byte(`{"model":"gpt-5.4-pro"}`)); d.Allowed {
		t.Fatalf("expected blocked model rejected")
	}
	// Out-of-allowlist model rejected
	if d := st.Authenticate("POST", "/v1/chat/completions", headers, nil, []byte(`{"model":"claude-sonnet-4"}`)); d.Allowed {
		t.Fatalf("expected non-allowed model rejected")
	}
	// Allowed wildcard model succeeds twice, 3rd hits RPM=2
	if d := st.Authenticate("POST", "/v1/chat/completions", headers, nil, []byte(`{"model":"gpt-5.4"}`)); !d.Allowed {
		t.Fatalf("call 1 failed: %s", d.Reason)
	}
	if d := st.Authenticate("POST", "/v1/chat/completions", headers, nil, []byte(`{"model":"gpt-5.4"}`)); !d.Allowed {
		t.Fatalf("call 2 failed: %s", d.Reason)
	}
	if d := st.Authenticate("POST", "/v1/chat/completions", headers, nil, []byte(`{"model":"gpt-5.4"}`)); d.Allowed || !d.RateLimited {
		t.Fatalf("call 3 expected RPM limited, got allowed=%v reason=%s", d.Allowed, d.Reason)
	}
}

func TestTimeSeriesBucketsAndLegacyMigration(t *testing.T) {
	baseTime := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	st, clock := newTestStore(t, baseTime)

	// Import a legacy cpa-key-policy-state.json payload with real sha256 hash
	legacyPlain := "cpa_legacy_secret_value_12345"
	legacyHash, _ := HashKey(legacyPlain)
	rawJSON := `{
		"version": 1,
		"keys": [{
			"id": "alice",
			"name": "Alice",
			"enabled": true,
			"key_hash": "` + legacyHash + `",
			"key_preview": "cpa_leg…2345",
			"rpm": 30,
			"allow_models_endpoint": true
		}],
		"aliases": [{
			"alias": "gpt-5.4",
			"dispatch": "round-robin",
			"targets": [{"provider":"codex","target_model":"gpt-5.4","group":"pro"}]
		}]
	}`

	res, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: rawJSON})
	if err != nil {
		t.Fatalf("import legacy: %v", err)
	}
	if res.ImportedKeys != 1 || res.DetectedGroup != "pro" {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// Imported legacy key authenticates immediately without reissuing!
	headers := http.Header{"Authorization": []string{"Bearer " + legacyPlain}}
	dec := st.Authenticate("POST", "/v1/responses", headers, nil, []byte(`{"model":"gpt-5.4"}`))
	if !dec.Allowed || dec.CredentialGroup != "pro" {
		t.Fatalf("legacy key auth failed: allowed=%v group=%s reason=%s", dec.Allowed, dec.CredentialGroup, dec.Reason)
	}

	// Record usage across two 5-minute buckets and query report
	st.RecordUsage(legacyPlain, "gpt-5.4", "gpt-5.4", false, UsageDetail{InputTokens: 10000, OutputTokens: 2000})
	*clock = baseTime.Add(10 * time.Minute)
	st.RecordUsage(legacyPlain, "gpt-5.4-mini", "gpt-5.4-mini", true, UsageDetail{})

	report := st.QueryUsage("alice", baseTime.Add(-5*time.Minute).Unix(), clock.Add(5*time.Minute).Unix())
	if len(report.Keys) != 1 || report.Keys[0].Total != 2 || report.Keys[0].Failed != 1 || len(report.Keys[0].Buckets) != 2 {
		t.Fatalf("unexpected usage report: %+v", report)
	}

	// Persistence round-trip preserves tokens and buckets
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	st2 := NewStore()
	st2.SetClock(func() time.Time { return *clock })
	if err := st2.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("reload store: %v", err)
	}
	list, _ := st2.ListQuotas()
	if len(list) != 1 || list[0].Name != "Alice" || !list[0].Copyable || list[0].PlainKey != legacyPlain {
		t.Fatalf("reloaded tokens unexpected (expected backfilled plain key): %+v", list)
	}
}

func TestNoKeyOrEmptyStoreNeverAuthenticates(t *testing.T) {
	st, _ := newTestStore(t, time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC))

	// 1. Empty store (no tokens configured) + no key header -> Known=false, Allowed=false
	d1 := st.Authenticate("POST", "/v1/responses", http.Header{}, nil, []byte(`{"model":"gpt-5.4"}`))
	if d1.Known || d1.Allowed {
		t.Fatalf("empty store + no key should not auth: %+v", d1)
	}

	// 2. Empty store + external/native key -> Known=false, Allowed=false, OwnsRequestKey=false
	nativeHeaders := http.Header{"Authorization": []string{"Bearer sk-native-key"}}
	d2 := st.Authenticate("POST", "/v1/responses", nativeHeaders, nil, []byte(`{"model":"gpt-5.4"}`))
	if d2.Known || d2.Allowed || st.OwnsRequestKey(nativeHeaders) {
		t.Fatalf("empty store + native key should not be owned or authenticated: %+v", d2)
	}

	// 3. Even after creating a managed token, requests with NO key must never authenticate
	if _, _, err := st.CreateToken(CreateTokenInput{Name: "Bob"}); err != nil {
		t.Fatalf("create token: %v", err)
	}
	d3 := st.Authenticate("POST", "/v1/responses", http.Header{}, nil, []byte(`{"model":"gpt-5.4"}`))
	if d3.Known || d3.Allowed {
		t.Fatalf("missing key header must never authenticate: %+v", d3)
	}
	d4 := st.Authenticate("POST", "/v1/responses", nativeHeaders, nil, []byte(`{"model":"gpt-5.4"}`))
	if d4.Known || d4.Allowed || st.OwnsRequestKey(nativeHeaders) {
		t.Fatalf("unknown/native key must never be owned by plugin: %+v", d4)
	}
}

func TestRecordUsageMatchesPrincipalTokenID(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 45, 0, 0, time.UTC)
	st, _ := newTestStore(t, now)

	view, _, err := st.CreateToken(CreateTokenInput{ID: "alice", Name: "Alice"})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// CPA passes Principal (TokenID) in usage.handle's APIKey field, NOT the plaintext secret.
	if ok := st.RecordUsage(view.TokenID, "", "gpt-5.4", false, UsageDetail{
		InputTokens:  100_000,
		CachedTokens: 80_000,
		OutputTokens: 10_000,
	}); !ok {
		t.Fatalf("RecordUsage by Principal TokenID returned false")
	}

	report := st.QueryUsage("", now.Add(-time.Hour).Unix(), now.Add(time.Minute).Unix())
	if len(report.Keys) != 1 || report.Keys[0].TokenID != "alice" || report.Keys[0].Total != 1 || len(report.Keys[0].Buckets) != 1 {
		t.Fatalf("expected usage report populated via Principal ID, got %+v", report)
	}
	if report.Keys[0].CostMicroUSD <= 0 {
		t.Fatalf("expected positive cost_micro_usd, got %d", report.Keys[0].CostMicroUSD)
	}
}

func TestLegacyImportedKeyBackfillsPlainKeyOnAuth(t *testing.T) {
	st, _ := newTestStore(t, time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC))
	secret := "cpa_legacy_backfill_secret_987654321"
	hash, _ := HashKey(secret)
	raw := `{"version":1,"keys":[{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_leg…4321","allow_models_endpoint":true}]}`

	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw}); err != nil {
		t.Fatalf("import legacy: %v", err)
	}
	listBefore, _ := st.ListQuotas()
	if listBefore[0].Copyable || listBefore[0].PlainKey != "" {
		t.Fatalf("expected not copyable before first auth")
	}

	// Authenticate with the real client key -> plugin automatically backfills plain_key.
	headers := http.Header{"Authorization": []string{"Bearer " + secret}}
	dec := st.Authenticate("POST", "/v1/responses", headers, nil, []byte(`{"model":"gpt-5.4"}`))
	if !dec.Allowed {
		t.Fatalf("expected allowed, got %s", dec.Reason)
	}

	listAfter, _ := st.ListQuotas()
	if !listAfter[0].Copyable || listAfter[0].PlainKey != secret {
		t.Fatalf("expected plain_key backfilled after auth, got copyable=%v plain=%q", listAfter[0].Copyable, listAfter[0].PlainKey)
	}

	// Personal usage query using the same secret succeeds.
	detail, tokID, err := st.PersonalDetailBySecret(secret)
	if err != nil || tokID != "alice" || detail.Quota.Name != "Alice" {
		t.Fatalf("personal detail lookup failed: err=%v tokID=%s detail=%+v", err, tokID, detail)
	}
}
