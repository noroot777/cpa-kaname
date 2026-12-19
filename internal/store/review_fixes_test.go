package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTransactionalPersistRollbackAndDirtyRetry(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	st, _ := newTestStore(t, now)

	tok, plain, err := st.CreateToken(CreateTokenInput{ID: "alice", Name: "Alice"})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Simulate pending in-memory usage before storage breaks.
	if ok := st.RecordUsage(tok.TokenID, "", "gpt-5.4", false, UsageDetail{
		InputTokens:  100_000,
		OutputTokens: 20_000,
	}); !ok {
		t.Fatalf("RecordUsage failed")
	}

	// Break storage by replacing state file with a non-empty directory so rename fails.
	statePath := st.statePath
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove state file: %v", err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatalf("mkdir blocking path: %v", err)
	}
	if err := os.WriteFile(filepath.Join(statePath, "blocker"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}

	// 1. UpdateToken (disable) must fail AND leave in-memory status unchanged (still active).
	disabled := TokenStatusDisabled
	if _, err := st.UpdateToken(UpdateTokenInput{
		ID:               tok.TokenID,
		ExpectedRevision: &tok.Revision,
		Status:           &disabled,
	}); err == nil {
		t.Fatalf("expected UpdateToken to fail while statePath is blocked")
	}
	detail, err := st.TokenDetail(tok.TokenID)
	if err != nil {
		t.Fatalf("TokenDetail after failed disable: %v", err)
	}
	if detail.Quota.Status != TokenStatusActive {
		t.Fatalf("status mutated on failed persist: got %s, want active", detail.Quota.Status)
	}

	// 2. DeleteToken must fail AND keep token intact.
	if err := st.DeleteToken(tok.TokenID); err == nil {
		t.Fatalf("expected DeleteToken to fail while statePath is blocked")
	}
	if _, err := st.TokenDetail(tok.TokenID); err != nil {
		t.Fatalf("token disappeared on failed delete: %v", err)
	}

	// 3. PersistNow fails but MUST preserve pending dirty state for retry after recovery.
	if err := st.PersistNow(); err == nil {
		t.Fatalf("expected PersistNow to fail while statePath is blocked")
	}
	if !st.hasPendingDirty() {
		t.Fatalf("expected dirty state preserved after failed PersistNow")
	}

	// 4. Restore path and verify retry flushes pending usage to disk cleanly.
	if err := os.RemoveAll(statePath); err != nil {
		t.Fatalf("remove blocker dir: %v", err)
	}
	if err := st.PersistNow(); err != nil {
		t.Fatalf("retry PersistNow failed after recovery: %v", err)
	}
	if st.hasPendingDirty() {
		t.Fatalf("expected dirty state cleared after successful retry")
	}

	// Reload from disk to confirm usage & active token survived.
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return now })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: statePath}); err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	rDetail, _, err := reloaded.PersonalDetailBySecret(plain)
	if err != nil {
		t.Fatalf("reloaded PersonalDetailBySecret: %v", err)
	}
	if rDetail.Quota.Status != TokenStatusActive || rDetail.Quota.UsedMicroUSD <= 0 {
		t.Fatalf("unexpected reloaded quota: %+v", rDetail.Quota)
	}
}

func TestReconfigureFailurePreservesStateAndFlusher(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	st, _ := newTestStore(t, now)
	st.StartFlusher()
	defer st.StopFlusher()

	if _, _, err := st.CreateToken(CreateTokenInput{ID: "alice", Name: "Alice"}); err != nil {
		t.Fatalf("create token: %v", err)
	}

	badFile := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(badFile, []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}

	if err := st.Configure(PluginConfig{Enabled: true, StateFile: badFile}); err == nil {
		t.Fatalf("expected Configure to fail on corrupt JSON")
	}
	if !st.FlusherRunning() {
		t.Fatalf("background flusher must stay running after failed reconfigure")
	}
	if _, err := st.TokenDetail("alice"); err != nil {
		t.Fatalf("existing token must remain intact after failed reconfigure: %v", err)
	}
}

func TestZeroCachePricingAndClaudeAliasSemantics(t *testing.T) {
	prices := []ModelPrice{
		{
			Model:                "custom-zero*",
			BillingMode:          "tokens",
			InputPerMillion:      2.0,
			OutputPerMillion:     10.0,
			CacheReadPerMillion:  0,
			CacheWritePerMillion: 0,
		},
		{
			Model:                "quick",
			BillingMode:          "tokens",
			InputPerMillion:      3.0,
			OutputPerMillion:     15.0,
			CacheReadPerMillion:  0.3,
			CacheWritePerMillion: 3.75,
		},
	}

	// Explicit $0 cache read/write must NOT fall back to InputPerMillion ($2).
	cost, regIn, _, cacheR, cacheW := ComputeUsageCostMicroUSD(prices, "custom-zero-1", UsageDetail{
		InputTokens:         1_000_000,
		CachedTokens:        1_000_000,
		CacheCreationTokens: 500_000,
	})
	if cost != 0 || regIn != 0 || cacheR != 1_000_000 || cacheW != 500_000 {
		t.Fatalf("zero cache pricing billed %d (regIn=%d cacheR=%d cacheW=%d), want 0", cost, regIn, cacheR, cacheW)
	}

	// Alias "quick" backed by upstream "claude-sonnet-4" keeps additive cache semantics.
	costAlias, regInA, _, cacheRA, _ := ComputeUsageCostWithSemantics(prices, "quick", "claude-sonnet-4", UsageDetail{
		InputTokens:     100_000,
		CacheReadTokens: 900_000,
	})
	// 100k * $3 + 900k * $0.30 = 300_000 + 270_000 = 570_000 micro-USD
	if costAlias != 570_000 || regInA != 100_000 || cacheRA != 900_000 {
		t.Fatalf("claude alias semantics = (%d, %d, %d), want (570000, 100000, 900000)", costAlias, regInA, cacheRA)
	}
}

func TestLegacyMigrationVerifiesWeeklyWindowAndOverwriteInvariants(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, loc) // Wed in week starting 2026-12-14 00:00+08:00
	st, _ := newTestStore(t, now)

	hCur, _ := HashKey("cpa_cur_week_secret_111111")
	hOld, _ := HashKey("cpa_old_week_secret_222222")
	hNoTS, _ := HashKey("cpa_nots_week_secret_333333")

	raw := `{
		"keys": [
			{"id":"cur","name":"Current","enabled":true,"key_hash":"` + hCur + `","key_preview":"cpa_cur…1111","weekly_limit_usd":50},
			{"id":"old","name":"Stale","enabled":true,"key_hash":"` + hOld + `","key_preview":"cpa_old…2222","weekly_limit_usd":50},
			{"id":"nots","name":"NoTimestamp","enabled":true,"key_hash":"` + hNoTS + `","key_preview":"cpa_not…3333","weekly_limit_usd":50}
		],
		"usage": {
			"cur":  {"weekly": {"total_usd": 12.5, "call_count": 10, "window_start": "2026-12-14T08:00:00+08:00"}},
			"old":  {"weekly": {"total_usd": 45.0, "call_count": 90, "window_start": "2026-12-08T08:00:00+08:00"}},
			"nots": {"weekly": {"total_usd": 30.0, "call_count": 50}}
		}
	}`

	res, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw})
	if err != nil {
		t.Fatalf("import legacy: %v", err)
	}
	if res.ImportedKeys != 3 || res.ImportedUsage != 1 || res.SkippedUsage != 2 {
		t.Fatalf("unexpected import counts: %+v", res)
	}

	dCur, _ := st.TokenDetail("cur")
	dOld, _ := st.TokenDetail("old")
	dNoTS, _ := st.TokenDetail("nots")
	if dCur.Quota.UsedMicroUSD != 12_500_000 {
		t.Fatalf("cur week spend = %d, want 12500000", dCur.Quota.UsedMicroUSD)
	}
	if dOld.Quota.UsedMicroUSD != 0 || dNoTS.Quota.UsedMicroUSD != 0 {
		t.Fatalf("stale/unverified spend leaked into current week: old=%d nots=%d", dOld.Quota.UsedMicroUSD, dNoTS.Quota.UsedMicroUSD)
	}

	// OverwriteExisting preserves monotonic Revision and enforces hash uniqueness across IDs.
	overwriteRaw := `{
		"keys": [
			{"id":"cur","name":"Current Updated","enabled":true,"key_hash":"` + hCur + `","key_preview":"cpa_cur…1111","weekly_limit_usd":50},
			{"id":"dup_id","name":"DupHash","enabled":true,"key_hash":"` + hCur + `","key_preview":"cpa_cur…1111","weekly_limit_usd":50}
		]
	}`
	res2, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: overwriteRaw, OverwriteExisting: true})
	if err != nil {
		t.Fatalf("overwrite import: %v", err)
	}
	if res2.ImportedKeys != 1 || res2.SkippedKeys != 1 {
		t.Fatalf("expected dup hash skipped on overwrite: %+v", res2)
	}
	dCurAfter, _ := st.TokenDetail("cur")
	if dCurAfter.Quota.Revision <= dCur.Quota.Revision {
		t.Fatalf("expected monotonic revision > %d, got %d", dCur.Quota.Revision, dCurAfter.Quota.Revision)
	}
}

func TestDeleteTokenCleansWeeklyAndBuckets(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	st, _ := newTestStore(t, now)

	tok, _, err := st.CreateToken(CreateTokenInput{ID: "temp", Name: "Temp"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	st.RecordUsage(tok.TokenID, "", "gpt-5.4", false, UsageDetail{InputTokens: 1000, OutputTokens: 500})

	if err := st.DeleteToken(tok.TokenID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	st.mu.RLock()
	_, hasWeekly := st.weekly[tok.TokenID]
	_, hasBuckets := st.buckets[tok.TokenID]
	st.mu.RUnlock()
	if hasWeekly || hasBuckets {
		t.Fatalf("expected weekly and buckets cleaned on delete, got hasWeekly=%v hasBuckets=%v", hasWeekly, hasBuckets)
	}
}

func TestSamePathReconfigurePreservesUnflushedUsage(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	st, _ := newTestStore(t, now)

	tok, _, err := st.CreateToken(CreateTokenInput{ID: "alice", Name: "Alice"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Record $10.00 spend (1M output @ $10/1M) without flushing to disk yet.
	if ok := st.RecordUsage(tok.TokenID, "", "gpt-5.4", false, UsageDetail{OutputTokens: 1_000_000}); !ok {
		t.Fatalf("RecordUsage failed")
	}

	// Same-path reconfigure must flush & preserve live usage instead of loading stale disk copy.
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("same-path reconfigure failed: %v", err)
	}
	detail, err := st.TokenDetail(tok.TokenID)
	if err != nil {
		t.Fatalf("TokenDetail after reconfigure: %v", err)
	}
	if detail.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("same-path reconfigure wiped unflushed usage: got %d, want 10000000", detail.Quota.UsedMicroUSD)
	}

	// Fresh reload from disk must also contain the flushed spend.
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return now })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	rDetail, _ := reloaded.TokenDetail(tok.TokenID)
	if rDetail.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("disk state missing usage after same-path reconfigure: got %d, want 10000000", rDetail.Quota.UsedMicroUSD)
	}
}

func TestEmptyImportPreservesUsageAndReverseAliasSemanticsAndPruning(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	st, clock := newTestStore(t, now)

	tok, _, err := st.CreateToken(CreateTokenInput{ID: "alice", Name: "Alice"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	st.RecordUsage(tok.TokenID, "", "gpt-5.4", false, UsageDetail{OutputTokens: 1_000_000})

	// Empty import must never touch existing weekly ledgers.
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: `{"keys":[]}`}); err != nil {
		t.Fatalf("empty import: %v", err)
	}
	detail, _ := st.TokenDetail(tok.TokenID)
	if detail.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("empty import overwrote usage: got %d, want 10000000", detail.Quota.UsedMicroUSD)
	}

	// Reverse alias (claude-prefixed price alias backed by upstream gpt-5.4) must use GPT subset cache semantics.
	prices := []ModelPrice{
		{Model: "claude-alias", BillingMode: "tokens", InputPerMillion: 2.0, OutputPerMillion: 10.0, CacheReadPerMillion: 0.25},
	}
	cost, regIn, _, cacheR, _ := ComputeUsageCostWithSemantics(prices, "claude-alias", "gpt-5.4", UsageDetail{
		InputTokens:  1_000_000,
		CachedTokens: 800_000,
	})
	// Subset semantics: 200k * $2 + 800k * $0.25 = 400_000 + 200_000 = 600_000
	if cost != 600_000 || regIn != 200_000 || cacheR != 800_000 {
		t.Fatalf("reverse alias cache semantics wrong: got (%d, %d, %d), want (600000, 200000, 800000)", cost, regIn, cacheR)
	}

	// Inactive token buckets older than 7 days are pruned globally.
	*clock = now.Add(8 * 24 * time.Hour)
	st.pruneExpiredBuckets()
	st.mu.RLock()
	remainingBuckets := len(st.buckets[tok.TokenID])
	st.mu.RUnlock()
	if remainingBuckets != 0 {
		t.Fatalf("expected inactive token buckets pruned after 8 days, got %d", remainingBuckets)
	}
}

func TestOverwriteImportSourceSeparatedLedgerAndRestartCopyability(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	st, _ := newTestStore(t, now)

	_, plain, err := st.CreateToken(CreateTokenInput{ID: "alice", Name: "Alice"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	hash, _ := HashKey(plain)

	// 1. Runtime spend in cpa-kaname: GPT $10.00 (1 req, 1M output @ $10/1M).
	if ok := st.RecordUsage("alice", "", "gpt-5.4", false, UsageDetail{OutputTokens: 1_000_000}); !ok {
		t.Fatalf("RecordUsage failed")
	}

	// 2. Import current-week legacy backup with Claude $14.00 (2 reqs) -> total MUST be $10 + $14 = $24 (3 reqs)!
	claudeBackup14 := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_ali…0001","weekly_limit_usd":50}],
		"usage": {
			"alice": {
				"weekly": {"total_usd": 14.0, "call_count": 2, "window_start": "2026-12-14T08:00:00+08:00"},
				"by_alias": {
					"claude-sonnet": {"weekly": {"total_usd": 14.0, "call_count": 2, "window_start": "2026-12-14T08:00:00+08:00"}}
				}
			}
		}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: claudeBackup14, OverwriteExisting: true}); err != nil {
		t.Fatalf("import claude backup: %v", err)
	}
	d1, _ := st.TokenDetail("alice")
	if d1.Quota.UsedMicroUSD != 24_000_000 || d1.Quota.WeeklyRequests != 3 {
		t.Fatalf("expected Used=24000000 Reqs=3, got Used=%d Reqs=%d", d1.Quota.UsedMicroUSD, d1.Quota.WeeklyRequests)
	}
	if d1.Quota.RemainingMicroUSD == nil || *d1.Quota.RemainingMicroUSD != 26_000_000 {
		t.Fatalf("expected Remaining=26000000, got %v", d1.Quota.RemainingMicroUSD)
	}
	var sumModels int64
	for _, mc := range d1.ModelCosts {
		sumModels += mc.CostMicroUSD
	}
	if sumModels != d1.Quota.UsedMicroUSD || len(d1.ModelCosts) != 2 {
		t.Fatalf("total/model mismatch: Used=%d sum(ModelCosts)=%d models=%+v", d1.Quota.UsedMicroUSD, sumModels, d1.ModelCosts)
	}

	// 3. Repeat import of the SAME $14 backup is idempotent (still $24, 3 reqs).
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: claudeBackup14, OverwriteExisting: true}); err != nil {
		t.Fatalf("repeat import: %v", err)
	}
	dRepeat, _ := st.TokenDetail("alice")
	if dRepeat.Quota.UsedMicroUSD != 24_000_000 || dRepeat.Quota.WeeklyRequests != 3 {
		t.Fatalf("repeat import double-counted: Used=%d Reqs=%d", dRepeat.Quota.UsedMicroUSD, dRepeat.Quota.WeeklyRequests)
	}

	// 4. Older legacy backup ($2) MUST NOT regress legacy baseline ($14) -> total stays $24!
	olderBackup2 := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_ali…0001","weekly_limit_usd":50}],
		"usage": {
			"alice": {
				"weekly": {"total_usd": 2.0, "call_count": 1, "window_start": "2026-12-14T08:00:00+08:00"},
				"by_alias": {
					"claude-sonnet": {"weekly": {"total_usd": 2.0, "call_count": 1, "window_start": "2026-12-14T08:00:00+08:00"}}
				}
			}
		}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: olderBackup2, OverwriteExisting: true}); err != nil {
		t.Fatalf("older backup import: %v", err)
	}
	dOlder, _ := st.TokenDetail("alice")
	if dOlder.Quota.UsedMicroUSD != 24_000_000 {
		t.Fatalf("older legacy backup regressed spend: got %d, want 24000000", dOlder.Quota.UsedMicroUSD)
	}

	// 5. Newer cumulative legacy backup ($18 Claude / 3 reqs) advances total to $10 + $18 = $28 (4 reqs).
	newerBackup18 := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_ali…0001","weekly_limit_usd":50}],
		"usage": {
			"alice": {
				"weekly": {"total_usd": 18.0, "call_count": 3, "window_start": "2026-12-14T08:00:00+08:00"},
				"by_alias": {
					"claude-sonnet": {"weekly": {"total_usd": 18.0, "call_count": 3, "window_start": "2026-12-14T08:00:00+08:00"}}
				}
			}
		}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: newerBackup18, OverwriteExisting: true}); err != nil {
		t.Fatalf("newer backup import: %v", err)
	}
	dNewer, _ := st.TokenDetail("alice")
	if dNewer.Quota.UsedMicroUSD != 28_000_000 || dNewer.Quota.WeeklyRequests != 4 {
		t.Fatalf("expected Used=28000000 Reqs=4, got Used=%d Reqs=%d", dNewer.Quota.UsedMicroUSD, dNewer.Quota.WeeklyRequests)
	}

	// 6. Conflicting legacy snapshot (Gemini $12 only, missing Claude $18) is skipped cleanly without corrupting totals.
	conflictingBackup := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_ali…0001","weekly_limit_usd":50}],
		"usage": {
			"alice": {
				"weekly": {"total_usd": 12.0, "call_count": 2, "window_start": "2026-12-14T08:00:00+08:00"},
				"by_alias": {
					"gemini-pro": {"weekly": {"total_usd": 12.0, "call_count": 2, "window_start": "2026-12-14T08:00:00+08:00"}}
				}
			}
		}
	}`
	conflictRes, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: conflictingBackup, OverwriteExisting: true})
	if err != nil {
		t.Fatalf("conflicting backup import: %v", err)
	}
	if conflictRes.SkippedUsage != 1 {
		t.Fatalf("expected conflicting legacy baseline skipped, got %+v", conflictRes)
	}

	// 7. Persisted state reload preserves BOTH total/model consistency AND same-hash PlainKey copyability (N2).
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return now })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("reload store: %v", err)
	}
	dReload, err := reloaded.TokenDetail("alice")
	if err != nil {
		t.Fatalf("reloaded TokenDetail: %v", err)
	}
	if !dReload.Quota.Copyable || dReload.Quota.PlainKey != plain {
		t.Fatalf("reloaded token lost copyable PlainKey after overwrite import: copyable=%v", dReload.Quota.Copyable)
	}
	if dReload.Quota.UsedMicroUSD != 28_000_000 || dReload.Quota.WeeklyRequests != 4 {
		t.Fatalf("reloaded totals drifted: Used=%d Reqs=%d", dReload.Quota.UsedMicroUSD, dReload.Quota.WeeklyRequests)
	}
}

func TestBackfillHashGuardAndSamePathRebuildsDeletedStateFile(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	st, _ := newTestStore(t, now)

	oldPlain := "cpa_old_secret_value_111111111"
	oldHash, _ := HashKey(oldPlain)
	newHash, _ := HashKey("cpa_new_secret_value_222222222")

	// Import token with newHash and empty PlainKey.
	raw := `{"keys":[{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + newHash + `","key_preview":"cpa_new…2222"}]}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw}); err != nil {
		t.Fatalf("import: %v", err)
	}

	// Late backfill carrying oldHash MUST NOT attach oldPlain onto the newHash token.
	st.backfillPlainKey("alice", oldHash, oldPlain)
	d, _ := st.TokenDetail("alice")
	if d.Quota.Copyable || d.Quota.PlainKey != "" {
		t.Fatalf("stale hash backfill corrupted token plaintext: copyable=%v plain=%q", d.Quota.Copyable, d.Quota.PlainKey)
	}

	// Externally deleting the state file and running same-path Configure must rebuild it.
	if err := os.Remove(st.statePath); err != nil {
		t.Fatalf("remove state file: %v", err)
	}
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("same-path reconfigure after delete: %v", err)
	}
	if _, err := os.Stat(st.statePath); err != nil {
		t.Fatalf("expected state file rebuilt on same-path reconfigure: %v", err)
	}
}

func TestOverwriteImportPreservesExistingTokenPermissions(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	st, _ := newTestStore(t, now)

	_, plain, err := st.CreateToken(CreateTokenInput{
		ID:              "alice",
		Name:            "Alice",
		CredentialGroup: "pro",
		AllowedModels:   []string{"gpt-5*"},
		BlockedModels:   []string{"gpt-5.4-pro"},
		AllowedAccounts: []string{"alice@example.com"},
		BlockedAccounts: []string{"bob@example.com"},
	})
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}
	hash, _ := HashKey(plain)

	legacyRaw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_ali…0001","weekly_limit_usd":50,"allow_models_endpoint":true}],
		"aliases": [{"alias":"gpt-5.4","targets":[{"provider":"codex","target_model":"gpt-5.4","group":"free"}]}],
		"usage": {"alice": {"weekly": {"total_usd": 5.0, "call_count": 2, "window_start": "2026-12-14T08:00:00+08:00"}}}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: legacyRaw, OverwriteExisting: true}); err != nil {
		t.Fatalf("overwrite import: %v", err)
	}

	d, err := st.TokenDetail("alice")
	if err != nil {
		t.Fatalf("TokenDetail: %v", err)
	}
	if d.Quota.CredentialGroup != "pro" ||
		len(d.Quota.AllowedModels) != 1 || d.Quota.AllowedModels[0] != "gpt-5*" ||
		len(d.Quota.BlockedModels) != 1 || d.Quota.BlockedModels[0] != "gpt-5.4-pro" ||
		len(d.Quota.AllowedAccounts) != 1 || d.Quota.AllowedAccounts[0] != "alice@example.com" ||
		len(d.Quota.BlockedAccounts) != 1 || d.Quota.BlockedAccounts[0] != "bob@example.com" {
		t.Fatalf("overwrite import wiped or altered existing permissions: %+v", d.Quota)
	}

	// Disallowed model must STILL be rejected after overwrite import.
	dec := st.Authenticate("POST", "/v1/responses", map[string][]string{"Authorization": {"Bearer " + plain}}, nil, []byte(`{"model":"claude-sonnet-4"}`))
	if dec.Allowed {
		t.Fatalf("disallowed model passed auth after overwrite import")
	}
}

func TestUpgradedPreProvenanceStateDoesNotDoubleCountOnReimport(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	weekStart, _ := WeekBounds(now)

	plain := "cpa_upgrade_reimport_secret_123456"
	hash, _ := HashKey(plain)
	statePath := filepath.Join(t.TempDir(), "legacy-schema-state.json")

	// Pre-source-separation state.json: no runtime / legacy_baseline / unattributed fields.
	oldStateJSON := `{
		"version": 1,
		"next_seq_id": 2,
		"settings": {"revision": 1, "base_micro_usd": 50000000, "timezone": "Asia/Shanghai", "global_weighted_round_robin": true},
		"tokens": [{
			"id": "alice", "seq_id": 1, "name": "Alice", "status": "active", "revision": 1,
			"key_hash": "` + hash + `", "key_preview": "cpa_upg…3456",
			"multiplier_units": 10000, "allow_models_endpoint": true
		}],
		"weekly": {
			"alice": {
				"week_start": ` + formatInt64(weekStart) + `,
				"used_micro_usd": 30000000,
				"requests": 3,
				"input_tokens": 300000
			}
		}
	}`
	if err := os.WriteFile(statePath, []byte(oldStateJSON), 0o600); err != nil {
		t.Fatalf("write old schema state: %v", err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: statePath}); err != nil {
		t.Fatalf("configure upgraded store: %v", err)
	}

	// Even after new runtime usage ($5 = 500k output @ $10/1M), Unattributed provenance must remain protected.
	st.RecordUsage("alice", "", "gpt-5.4", false, UsageDetail{OutputTokens: 500_000})

	reimportRaw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_upg…3456","weekly_limit_usd":50}],
		"usage": {"alice": {"weekly": {"total_usd": 30.0, "call_count": 3, "input_tokens": 300000, "window_start": "2026-12-14T08:00:00+08:00"}}}
	}`
	res, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: reimportRaw, OverwriteExisting: true})
	if err != nil {
		t.Fatalf("reimport after upgrade: %v", err)
	}
	if res.SkippedConflictUsage != 1 || res.SkippedWindowUsage != 0 || res.SkippedUsage != 1 {
		t.Fatalf("expected structured conflict skip on pre-upgrade unknown provenance, got %+v", res)
	}

	d, _ := st.TokenDetail("alice")
	if d.Quota.UsedMicroUSD != 35_000_000 {
		t.Fatalf("pre-upgrade spend double-counted on reimport: got %d, want 35000000", d.Quota.UsedMicroUSD)
	}
	dec := st.Authenticate("POST", "/v1/responses", map[string][]string{"Authorization": {"Bearer " + plain}}, nil, []byte(`{"model":"gpt-5.4"}`))
	if !dec.Allowed {
		t.Fatalf("alice wrongly locked out after reimport: reason=%s", dec.Reason)
	}
}

func TestQueryUsageSurfacesMigratedLegacyWeeklyTotals(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	st, _ := newTestStore(t, now)

	hash, _ := HashKey("cpa_migrated_overview_secret_99999")
	raw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_mig…9999","weekly_limit_usd":50}],
		"usage": {"alice": {"weekly": {"total_usd": 12.0, "call_count": 7, "input_tokens": 100000, "window_start": "2026-12-14T08:00:00+08:00"}}}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw}); err != nil {
		t.Fatalf("import: %v", err)
	}

	report := st.QueryUsage("", now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if len(report.Keys) != 0 {
		t.Fatalf("expected zero fabricated 5-minute buckets, got %d keys", len(report.Keys))
	}
	if len(report.LegacyWeekly) != 1 || report.LegacyWeekly[0].CostMicroUSD != 12_000_000 || report.LegacyWeekly[0].Requests != 7 || report.LegacyWeekly[0].InputTokens != 100_000 {
		t.Fatalf("expected LegacyWeekly summary for alice, got %+v", report.LegacyWeekly)
	}
}

func formatInt64(v int64) string {
	return time.Unix(v, 0).Format("2006")[:0] + itoa64(v)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
