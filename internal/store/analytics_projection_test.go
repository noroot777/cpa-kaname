package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQueryUsageProjectsUpgradedUnattributedWithoutDoubleCountingBuckets(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	weekStart, _ := WeekBounds(now)
	bucketTS := (now.Unix() / BucketSeconds) * BucketSeconds

	hOnly, _ := HashKey("cpa_upgraded_only_secret_111111")
	hMixed, _ := HashKey("cpa_upgraded_mixed_secret_222222")
	hRuntime, _ := HashKey("cpa_upgraded_runtime_secret_333333")

	statePath := filepath.Join(t.TempDir(), "pre-provenance-analytics.json")
	oldState := `{
		"version": 1,
		"next_seq_id": 4,
		"settings": {"revision": 1, "base_micro_usd": 50000000, "timezone": "Asia/Shanghai", "global_weighted_round_robin": true},
		"tokens": [
			{"id":"migrated_only","seq_id":1,"name":"MigratedOnly","status":"active","revision":1,"key_hash":"` + hOnly + `","key_preview":"cpa_upg…1111","multiplier_units":10000,"allow_models_endpoint":true},
			{"id":"mixed","seq_id":2,"name":"Mixed","status":"active","revision":1,"key_hash":"` + hMixed + `","key_preview":"cpa_upg…2222","multiplier_units":10000,"allow_models_endpoint":true},
			{"id":"runtime_only","seq_id":3,"name":"RuntimeOnly","status":"active","revision":1,"key_hash":"` + hRuntime + `","key_preview":"cpa_upg…3333","multiplier_units":10000,"allow_models_endpoint":true}
		],
		"weekly": {
			"migrated_only": {"week_start": ` + formatInt64(weekStart) + `, "used_micro_usd": 30000000, "requests": 3, "input_tokens": 100000},
			"mixed":         {"week_start": ` + formatInt64(weekStart) + `, "used_micro_usd": 40000000, "requests": 4, "output_tokens": 1000000, "input_tokens": 100000},
			"runtime_only":  {"week_start": ` + formatInt64(weekStart) + `, "used_micro_usd": 10000000, "requests": 1, "output_tokens": 1000000}
		},
		"buckets": {
			"mixed":        [{"start_ts": ` + formatInt64(bucketTS) + `, "total": 1, "success": 1, "output_tokens": 1000000, "cost_micro_usd": 10000000}],
			"runtime_only": [{"start_ts": ` + formatInt64(bucketTS) + `, "total": 1, "success": 1, "output_tokens": 1000000, "cost_micro_usd": 10000000}]
		}
	}`
	if err := os.WriteFile(statePath, []byte(oldState), 0o600); err != nil {
		t.Fatalf("write old state: %v", err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: statePath}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	report := st.QueryUsage("", now.Add(-7*24*time.Hour).Unix(), now.Unix())

	// 1. migrated_only ($30, 0 buckets) -> emitted in LegacyWeekly with source="unattributed"
	// 2. mixed ($40 unattributed - $10 in buckets = $30 non-bucketed) -> emitted with $30 (NO double count!)
	// 3. runtime_only ($10 unattributed - $10 in buckets = $0) -> NOT emitted in LegacyWeekly!
	byToken := make(map[string]LegacyWeeklyUsageItem)
	for _, it := range report.LegacyWeekly {
		byToken[it.TokenID] = it
	}
	if len(byToken) != 2 {
		t.Fatalf("expected 2 non-bucketed unattributed summaries (migrated_only + mixed), got %+v", report.LegacyWeekly)
	}
	if mo, ok := byToken["migrated_only"]; !ok || mo.Source != "unattributed" || mo.CostMicroUSD != 30_000_000 || mo.Requests != 3 || mo.InputTokens != 100_000 {
		t.Fatalf("unexpected migrated_only summary: %+v", mo)
	}
	if mx, ok := byToken["mixed"]; !ok || mx.Source != "unattributed" || mx.CostMicroUSD != 30_000_000 || mx.Requests != 3 {
		t.Fatalf("mixed summary double-counted buckets: %+v", mx)
	}
	if _, exists := byToken["runtime_only"]; exists {
		t.Fatalf("runtime_only should be fully covered by buckets and omitted from LegacyWeekly")
	}

	// Single-token query (TokenDetailDrawer / PersonalUsageView) also sees migrated_only.
	single := st.QueryUsage("migrated_only", now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if len(single.LegacyWeekly) != 1 || single.LegacyWeekly[0].CostMicroUSD != 30_000_000 {
		t.Fatalf("single-token query missing unattributed summary: %+v", single.LegacyWeekly)
	}
}

func TestQueryUsagePreservesPreviousWeekLegacySummaryAcrossMondayRollover(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	sunday := time.Date(2026, 12, 20, 22, 0, 0, 0, loc)
	prevWeekStart, _ := WeekBounds(sunday)
	st, clock := newTestStore(t, sunday)

	hash, _ := HashKey("cpa_rollover_legacy_secret_77777")
	raw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_rol…7777","weekly_limit_usd":50}],
		"usage": {"alice": {"weekly": {"total_usd": 12.0, "call_count": 7, "input_tokens": 100000, "window_start": "2026-12-15T10:00:00+08:00"}}}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw}); err != nil {
		t.Fatalf("import on Sunday: %v", err)
	}

	// Advance clock across Monday 00:00 rollover to Monday 09:00 Asia/Shanghai.
	monday := time.Date(2026, 12, 21, 9, 0, 0, 0, loc)
	*clock = monday

	// 1. Before any Monday request: 7-day query still overlaps prevWeekStart and returns Alice's $12 summary.
	beforeReq := st.QueryUsage("", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(beforeReq.LegacyWeekly) != 1 || beforeReq.LegacyWeekly[0].WeekStart != prevWeekStart || beforeReq.LegacyWeekly[0].CostMicroUSD != 12_000_000 {
		t.Fatalf("Monday pre-request 7d query lost Sunday migrated usage: %+v", beforeReq.LegacyWeekly)
	}

	// 2. Alice makes a new Monday request -> triggers week rollover and replaces s.weekly["alice"].
	if ok := st.RecordUsage("alice", "", "gpt-5.4", false, UsageDetail{OutputTokens: 100_000}); !ok {
		t.Fatalf("Monday RecordUsage failed")
	}

	// 7-day query must STILL include archived prevWeekStart $12 summary AND Monday's live bucket!
	afterReq := st.QueryUsage("", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(afterReq.Keys) != 1 || afterReq.Keys[0].Total != 1 {
		t.Fatalf("expected Monday live bucket in Keys, got %+v", afterReq.Keys)
	}
	if len(afterReq.LegacyWeekly) != 1 || afterReq.LegacyWeekly[0].WeekStart != prevWeekStart || afterReq.LegacyWeekly[0].CostMicroUSD != 12_000_000 {
		t.Fatalf("Monday post-rollover 7d query lost archived legacy summary: %+v", afterReq.LegacyWeekly)
	}

	// 1-hour query on Monday 09:00 (08:00–09:00) does NOT overlap previous week -> omits prevWeekStart summary.
	oneHour := st.QueryUsage("", monday.Add(-time.Hour).Unix(), monday.Unix())
	if len(oneHour.LegacyWeekly) != 0 {
		t.Fatalf("1h Monday query should not include previous week summary: %+v", oneHour.LegacyWeekly)
	}

	// Persistence round-trip preserves archived previous_week.legacy_weekly across restarts.
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return monday })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	afterReload := reloaded.QueryUsage("", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(afterReload.LegacyWeekly) != 1 || afterReload.LegacyWeekly[0].CostMicroUSD != 12_000_000 {
		t.Fatalf("reloaded store lost previous_week legacy summary: %+v", afterReload.LegacyWeekly)
	}
}

func TestPostUpgradeRuntimeCallsNeverReduceUnattributedSummary(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	weekStart, _ := WeekBounds(now)

	hash, _ := HashKey("cpa_post_upgrade_call_secret_12345")
	statePath := filepath.Join(t.TempDir(), "post-upgrade.json")
	oldState := `{
		"version": 1,
		"next_seq_id": 2,
		"settings": {"revision": 1, "base_micro_usd": 50000000, "timezone": "Asia/Shanghai", "global_weighted_round_robin": true},
		"tokens": [
			{"id":"alice","seq_id":1,"name":"Alice","status":"active","revision":1,"key_hash":"` + hash + `","key_preview":"cpa_pos…2345","multiplier_units":10000,"allow_models_endpoint":true}
		],
		"weekly": {
			"alice": {"week_start": ` + formatInt64(weekStart) + `, "used_micro_usd": 30000000, "requests": 3, "output_tokens": 3000000}
		}
	}`
	if err := os.WriteFile(statePath, []byte(oldState), 0o600); err != nil {
		t.Fatalf("write old state: %v", err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: statePath}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	// Post-upgrade runtime call: $10 (1M output @ $10/1M).
	if ok := st.RecordUsage("alice", "", "gpt-5.4", false, UsageDetail{OutputTokens: 1_000_000}); !ok {
		t.Fatalf("RecordUsage failed")
	}

	detail, _ := st.TokenDetail("alice")
	if detail.Quota.UsedMicroUSD != 40_000_000 {
		t.Fatalf("expected Used=40000000, got %d", detail.Quota.UsedMicroUSD)
	}

	// Both global and per-token analytics must report $10 live buckets + $30 frozen Unattributed = $40!
	for _, tokenFilter := range []string{"", "alice"} {
		rep := st.QueryUsage(tokenFilter, now.Add(-7*24*time.Hour).Unix(), now.Unix())
		if len(rep.Keys) != 1 || rep.Keys[0].CostMicroUSD != 10_000_000 {
			t.Fatalf("filter=%q expected live Keys cost 10000000, got %+v", tokenFilter, rep.Keys)
		}
		if len(rep.LegacyWeekly) != 1 || rep.LegacyWeekly[0].Source != "unattributed" ||
			rep.LegacyWeekly[0].CostMicroUSD != 30_000_000 || rep.LegacyWeekly[0].Requests != 3 || rep.LegacyWeekly[0].OutputTokens != 3_000_000 {
			t.Fatalf("filter=%q post-upgrade call wrongly reduced Unattributed summary: %+v", tokenFilter, rep.LegacyWeekly)
		}
	}

	// Persist and reload: $10 live + $30 unattributed must stay exact after restart.
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return now })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: statePath}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	repReload := reloaded.QueryUsage("alice", now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if len(repReload.Keys) != 1 || repReload.Keys[0].CostMicroUSD != 10_000_000 ||
		len(repReload.LegacyWeekly) != 1 || repReload.LegacyWeekly[0].CostMicroUSD != 30_000_000 {
		t.Fatalf("reloaded analytics drifted: keys=%+v legacy=%+v", repReload.Keys, repReload.LegacyWeekly)
	}
}

func TestCrossWeekImportArchivesPreviousWeekLegacySummary(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	sunday := time.Date(2026, 12, 20, 22, 0, 0, 0, loc)
	prevWeekStart, _ := WeekBounds(sunday)
	st, clock := newTestStore(t, sunday)

	hash, _ := HashKey("cpa_cross_week_import_secret_88888")
	prevRaw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_cro…8888","weekly_limit_usd":50}],
		"usage": {"alice": {"weekly": {"total_usd": 12.0, "call_count": 7, "input_tokens": 100000, "window_start": "2026-12-15T10:00:00+08:00"}}}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: prevRaw}); err != nil {
		t.Fatalf("import Sunday: %v", err)
	}

	// Advance to Saturday of the NEXT week (Dec 26); no RecordUsage has happened this week yet.
	saturday := time.Date(2026, 12, 26, 10, 0, 0, 0, loc)
	curWeekStart, _ := WeekBounds(saturday)
	*clock = saturday

	// Overwrite-import current-week $5 backup BEFORE any RecordUsage in the new week.
	curRaw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_cro…8888","weekly_limit_usd":50}],
		"usage": {"alice": {"weekly": {"total_usd": 5.0, "call_count": 2, "input_tokens": 50000, "window_start": "2026-12-22T10:00:00+08:00"}}}
	}`
	if _, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: curRaw, OverwriteExisting: true}); err != nil {
		t.Fatalf("cross-week import: %v", err)
	}

	// 7-day query (Dec 19 10:00 – Dec 26 10:00) overlaps BOTH curWeekStart (Dec 21) AND prevWeekStart (Dec 14)!
	checkBoth := func(label string, target *Store) {
		rep := target.QueryUsage("", saturday.Add(-7*24*time.Hour).Unix(), saturday.Unix())
		if len(rep.LegacyWeekly) != 2 {
			t.Fatalf("%s: expected 2 weekly summaries (cur $5 + prev $12), got %+v", label, rep.LegacyWeekly)
		}
		if rep.LegacyWeekly[0].WeekStart != curWeekStart || rep.LegacyWeekly[0].CostMicroUSD != 5_000_000 {
			t.Fatalf("%s: unexpected current-week item: %+v", label, rep.LegacyWeekly[0])
		}
		if rep.LegacyWeekly[1].WeekStart != prevWeekStart || rep.LegacyWeekly[1].CostMicroUSD != 12_000_000 {
			t.Fatalf("%s: unexpected archived previous-week item: %+v", label, rep.LegacyWeekly[1])
		}
	}
	checkBoth("in-memory", st)

	// Reload from disk to confirm stagedPrevWeek was also persisted atomically during import.
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return saturday })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	checkBoth("reloaded", reloaded)
}

func TestUpgradeFromIntermediateV1StateDoesNotDoubleCountBuckets(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, loc)
	weekStart, _ := WeekBounds(now)
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")

	hashA, _ := HashKey("cpa_inter_v1_pure_bucket_11111")
	hashB, _ := HashKey("cpa_inter_v1_mixed_bucket_22222")
	bucketTS := (now.Add(-2*time.Hour).Unix() / BucketSeconds) * BucketSeconds
	laterBucketTS := (now.Add(-1*time.Hour).Unix() / BucketSeconds) * BucketSeconds

	// Simulate an intermediate v1 (ccea75c/88a9110) state.json:
	// - Alice: $10 recorded entirely in pre-upgrade buckets, stored by intermediate v1 with
	//   empty Runtime ($0) and full $10 in Unattributed.
	// - Bob: $10 pre-upgrade bucket + $20 non-bucketed (= $30 in Unattributed) + $5 post-v1 call
	//   in Runtime (and in laterBucketTS), total $35.
	interState := PersistedState{
		Version:   1,
		NextSeqID: 3,
		Settings:  defaultSettings(),
		Tokens: []TokenRecord{
			{ID: "alice", SeqID: 1, Name: "Alice", Status: TokenStatusActive, Revision: 1, KeyHash: hashA, MultiplierUnits: DefaultMultiplierUnits, CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now},
			{ID: "bob", SeqID: 2, Name: "Bob", Status: TokenStatusActive, Revision: 1, KeyHash: hashB, MultiplierUnits: DefaultMultiplierUnits, CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now},
		},
		Weekly: map[string]*WeeklyLedgerEntry{
			"alice": {
				WeekStart:    weekStart,
				UsedMicroUSD: 10_000_000,
				Requests:     1,
				InputTokens:  100000,
				Runtime:      &WeeklySourceLedger{ByModel: map[string]*ModelUsageStats{}},
				Unattributed: &WeeklySourceLedger{
					UsedMicroUSD: 10_000_000,
					Requests:     1,
					InputTokens:  100000,
					ByModel: map[string]*ModelUsageStats{
						"gpt-4o": {Model: "gpt-4o", Requests: 1, InputTokens: 100000, CostMicroUSD: 10_000_000},
					},
				},
				ByModel: map[string]*ModelUsageStats{
					"gpt-4o": {Model: "gpt-4o", Requests: 1, InputTokens: 100000, CostMicroUSD: 10_000_000},
				},
			},
			"bob": {
				WeekStart:    weekStart,
				UsedMicroUSD: 35_000_000,
				Requests:     4,
				InputTokens:  350000,
				Runtime: &WeeklySourceLedger{
					UsedMicroUSD: 5_000_000,
					Requests:     1,
					InputTokens:  50000,
					ByModel: map[string]*ModelUsageStats{
						"gpt-4o": {Model: "gpt-4o", Requests: 1, InputTokens: 50000, CostMicroUSD: 5_000_000},
					},
				},
				Unattributed: &WeeklySourceLedger{
					UsedMicroUSD: 30_000_000,
					Requests:     3,
					InputTokens:  300000,
					ByModel: map[string]*ModelUsageStats{
						"gpt-4o": {Model: "gpt-4o", Requests: 3, InputTokens: 300000, CostMicroUSD: 30_000_000},
					},
				},
				ByModel: map[string]*ModelUsageStats{
					"gpt-4o": {Model: "gpt-4o", Requests: 4, InputTokens: 350000, CostMicroUSD: 35_000_000},
				},
			},
		},
		Buckets: map[string][]*TimeBucket{
			"alice": {
				{
					StartTS: bucketTS, Total: 1, Success: 1, InputTokens: 100000, CostMicroUSD: 10_000_000,
					ByModel: map[string]*ModelUsageStats{
						"gpt-4o": {Model: "gpt-4o", Requests: 1, InputTokens: 100000, CostMicroUSD: 10_000_000},
					},
				},
			},
			"bob": {
				{
					StartTS: bucketTS, Total: 1, Success: 1, InputTokens: 100000, CostMicroUSD: 10_000_000,
					ByModel: map[string]*ModelUsageStats{
						"gpt-4o": {Model: "gpt-4o", Requests: 1, InputTokens: 100000, CostMicroUSD: 10_000_000},
					},
				},
				{
					StartTS: laterBucketTS, Total: 1, Success: 1, InputTokens: 50000, CostMicroUSD: 5_000_000,
					ByModel: map[string]*ModelUsageStats{
						"gpt-4o": {Model: "gpt-4o", Requests: 1, InputTokens: 50000, CostMicroUSD: 5_000_000},
					},
				},
			},
		},
		UpdatedAt: now,
	}
	raw, err := json.Marshal(interState)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(stateFile, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	// Alice: $10 live bucket, ZERO legacy_weekly (no duplicate $10!), quota $10.
	repAlice := st.QueryUsage("alice", now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if len(repAlice.Keys) != 1 || repAlice.Keys[0].CostMicroUSD != 10_000_000 {
		t.Fatalf("alice live bucket mismatch: %+v", repAlice.Keys)
	}
	if len(repAlice.LegacyWeekly) != 0 {
		t.Fatalf("alice must not duplicate bucketed $10 into legacy_weekly: %+v", repAlice.LegacyWeekly)
	}
	detailAlice, _ := st.TokenDetail("alice")
	if detailAlice.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("alice quota expected $10, got %d", detailAlice.Quota.UsedMicroUSD)
	}

	// Bob: $15 live buckets ($10+$5), $20 unattributed remainder, quota $35.
	repBob := st.QueryUsage("bob", now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if len(repBob.Keys) != 1 || repBob.Keys[0].CostMicroUSD != 15_000_000 {
		t.Fatalf("bob live bucket expected $15, got %+v", repBob.Keys)
	}
	if len(repBob.LegacyWeekly) != 1 || repBob.LegacyWeekly[0].Source != "unattributed" || repBob.LegacyWeekly[0].CostMicroUSD != 20_000_000 {
		t.Fatalf("bob expected $20 unattributed remainder, got %+v", repBob.LegacyWeekly)
	}
	detailBob, _ := st.TokenDetail("bob")
	if detailBob.Quota.UsedMicroUSD != 35_000_000 {
		t.Fatalf("bob quota expected $35, got %d", detailBob.Quota.UsedMicroUSD)
	}

	// Post-upgrade $7 call on Bob (gpt-4.1 is $2/1M input => 3,500,000 input tokens = $7): Unattributed MUST stay $20!
	st.RecordUsage("bob", "", "gpt-4.1", false, UsageDetail{InputTokens: 3_500_000})
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist v2: %v", err)
	}

	// Confirm disk upgraded to Version 2 and reload preserves exact $22 live + $20 unattributed + $42 quota.
	diskRaw, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read persisted state: %v", err)
	}
	var diskState PersistedState
	if err := json.Unmarshal(diskRaw, &diskState); err != nil {
		t.Fatalf("unmarshal persisted state: %v", err)
	}
	if diskState.Version != stateVersion {
		t.Fatalf("expected persisted state version %d, got %d", stateVersion, diskState.Version)
	}

	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return now })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("reload v2: %v", err)
	}
	repBobReload := reloaded.QueryUsage("bob", now.Add(-7*24*time.Hour).Unix(), now.Unix())
	if len(repBobReload.Keys) != 1 || repBobReload.Keys[0].CostMicroUSD != 22_000_000 ||
		len(repBobReload.LegacyWeekly) != 1 || repBobReload.LegacyWeekly[0].CostMicroUSD != 20_000_000 {
		t.Fatalf("reloaded bob mismatch: keys=%+v legacy=%+v", repBobReload.Keys, repBobReload.LegacyWeekly)
	}
	detailBobReload, _ := reloaded.TokenDetail("bob")
	if detailBobReload.Quota.UsedMicroUSD != 42_000_000 {
		t.Fatalf("reloaded bob quota expected $42, got %d", detailBobReload.Quota.UsedMicroUSD)
	}
}

func TestImportCrossingMidnightBoundaryBetweenStageAndApplyPreservesHistory(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	sunday := time.Date(2026, 12, 20, 23, 59, 59, 999_000_000, loc)
	monday := time.Date(2026, 12, 21, 0, 0, 1, 0, loc)
	prevWeekStart, _ := WeekBounds(sunday)

	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")
	st := NewStore()
	st.SetClock(func() time.Time { return sunday })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("configure: %v", err)
	}

	hash, _ := HashKey("cpa_midnight_import_secret_77777")
	raw := `{
		"keys": [{"id":"alice","name":"Alice","enabled":true,"key_hash":"` + hash + `","key_preview":"cpa_mid…7777","weekly_limit_usd":50}],
		"usage": {"alice": {"weekly": {"total_usd": 5.0, "call_count": 3, "input_tokens": 50000, "window_start": "2026-12-15T10:00:00+08:00"}}}
	}`
	// Calls during ImportLegacyPolicyState:
	//   call 1: stage() now := s.now() -> Sunday (W1)
	//   call 2+: apply() nowWeekStart := WeekBounds(s.now()) -> Monday (W2)!
	calls := 0
	st.SetClock(func() time.Time {
		calls++
		if calls == 1 {
			return sunday
		}
		return monday
	})
	res, err := st.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw})
	if err != nil {
		t.Fatalf("import across midnight: %v", err)
	}
	if res.ImportedUsage != 1 || res.SkippedUsage != 0 {
		t.Fatalf("expected ImportedUsage=1 SkippedUsage=0, got %+v", res)
	}

	// Monday quota must stay $0 (Sunday's $5 is previous week, NOT Monday's quota).
	detail, err := st.TokenDetail("alice")
	if err != nil {
		t.Fatalf("get detail: %v", err)
	}
	if detail.Quota.UsedMicroUSD != 0 {
		t.Fatalf("monday quota must be 0, got %d", detail.Quota.UsedMicroUSD)
	}

	// Live 7-day QueryUsage MUST immediately show Sunday's $5 (prevWeekStart).
	liveRep := st.QueryUsage("alice", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(liveRep.LegacyWeekly) != 1 || liveRep.LegacyWeekly[0].WeekStart != prevWeekStart || liveRep.LegacyWeekly[0].CostMicroUSD != 5_000_000 {
		t.Fatalf("live 7d query lost midnight-crossed import: %+v", liveRep.LegacyWeekly)
	}

	// Immediate reload from disk must match live memory.
	reloaded1 := NewStore()
	reloaded1.SetClock(func() time.Time { return monday })
	if err := reloaded1.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("reload1: %v", err)
	}
	rep1 := reloaded1.QueryUsage("alice", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(rep1.LegacyWeekly) != 1 || rep1.LegacyWeekly[0].WeekStart != prevWeekStart || rep1.LegacyWeekly[0].CostMicroUSD != 5_000_000 {
		t.Fatalf("reloaded1 7d query mismatch: %+v", rep1.LegacyWeekly)
	}

	// New Monday $2 call (gpt-4.1 is $2/1M input => 1,000,000 input tokens) + PersistNow + reload must KEEP BOTH $2 live and $5 archived!
	st.RecordUsage("alice", "", "gpt-4.1", false, UsageDetail{InputTokens: 1_000_000})
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist after monday call: %v", err)
	}
	reloaded2 := NewStore()
	reloaded2.SetClock(func() time.Time { return monday })
	if err := reloaded2.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("reload2: %v", err)
	}
	rep2 := reloaded2.QueryUsage("alice", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(rep2.Keys) != 1 || rep2.Keys[0].CostMicroUSD != 2_000_000 ||
		len(rep2.LegacyWeekly) != 1 || rep2.LegacyWeekly[0].WeekStart != prevWeekStart || rep2.LegacyWeekly[0].CostMicroUSD != 5_000_000 {
		t.Fatalf("after monday call + reload, expected $2 live + $5 prevWeek, got keys=%+v legacy=%+v", rep2.Keys, rep2.LegacyWeekly)
	}

	// Clock jump >= 2 weeks between stage() and apply() must report SkippedWindowUsage and keep disk/memory consistent.
	farFuture := monday.Add(14 * 24 * time.Hour)
	jumpFile := filepath.Join(dir, "jump-state.json")
	stJump := NewStore()
	stJump.SetClock(func() time.Time { return sunday })
	if err := stJump.Configure(PluginConfig{Enabled: true, StateFile: jumpFile}); err != nil {
		t.Fatalf("configure jump store: %v", err)
	}
	jumpCalls := 0
	stJump.SetClock(func() time.Time {
		jumpCalls++
		if jumpCalls == 1 {
			return sunday
		}
		return farFuture
	})
	resJump, err := stJump.ImportLegacyPolicyState(LegacyImportOptions{RawJSON: raw})
	if err != nil {
		t.Fatalf("import 2-week jump: %v", err)
	}
	if resJump.ImportedUsage != 0 || resJump.SkippedWindowUsage != 1 || resJump.SkippedUsage != 1 {
		t.Fatalf("expected 2-week jump to report ImportedUsage=0 SkippedWindowUsage=1, got %+v", resJump)
	}
	reloadedJump := NewStore()
	reloadedJump.SetClock(func() time.Time { return farFuture })
	if err := reloadedJump.Configure(PluginConfig{Enabled: true, StateFile: jumpFile}); err != nil {
		t.Fatalf("reload jump store: %v", err)
	}
	if repJump := reloadedJump.QueryUsage("alice", sunday.Add(-24*time.Hour).Unix(), farFuture.Unix()); len(repJump.LegacyWeekly) != 0 {
		t.Fatalf("expected zero phantom usage on disk after 2-week jump, got %+v", repJump.LegacyWeekly)
	}
}

func TestCrossPathConfigureFlushesPendingUsageBeforeSwitching(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, loc)
	dir := t.TempDir()
	pathA := filepath.Join(dir, "state-a.json")
	pathB := filepath.Join(dir, "state-b.json")
	badPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(badPath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: pathA}); err != nil {
		t.Fatalf("configure A: %v", err)
	}
	mult := DefaultMultiplierUnits
	created, _, err := st.CreateToken(CreateTokenInput{Name: "Alice", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("create token on A: %v", err)
	}

	// Record $4 usage on A (gpt-4.1 is $2/1M input => 2,000,000 tokens) WITHOUT calling PersistNow().
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 2_000_000})

	// Failed cross-path Configure to corrupt file must leave A and its unflushed $4 intact.
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: badPath}); err == nil {
		t.Fatalf("expected error configuring corrupt state file")
	}

	// Valid cross-path Configure to B must flush A's pending $4 before switching to B.
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: pathB}); err != nil {
		t.Fatalf("configure B: %v", err)
	}
	if quotasB, _ := st.ListQuotas(); len(quotasB) != 0 {
		t.Fatalf("expected fresh empty state on B, got %d tokens", len(quotasB))
	}

	// Switch back to A -> Alice's $4 usage and quota must STILL be there!
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: pathA}); err != nil {
		t.Fatalf("switch back to A: %v", err)
	}
	detail, err := st.TokenDetail(created.TokenID)
	if err != nil {
		t.Fatalf("get alice on A after switch back: %v", err)
	}
	if detail.Quota.UsedMicroUSD != 4_000_000 {
		t.Fatalf("expected $4 preserved on A after cross-path switch, got %d", detail.Quota.UsedMicroUSD)
	}
	rep := st.QueryUsage(created.TokenID, now.Add(-24*time.Hour).Unix(), now.Unix())
	if len(rep.Keys) != 1 || rep.Keys[0].CostMicroUSD != 4_000_000 {
		t.Fatalf("expected $4 live bucket preserved on A, got %+v", rep.Keys)
	}
}
