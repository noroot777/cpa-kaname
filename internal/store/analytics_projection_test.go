package store

import (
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
