package store

type legacyBaselineAction int

const (
	legacyBaselineApplied legacyBaselineAction = iota
	legacyBaselineUnchanged
	legacyBaselineConflict
)

func cloneWeeklySource(in *WeeklySourceLedger) *WeeklySourceLedger {
	if in == nil {
		return nil
	}
	cp := *in
	if in.ByModel != nil {
		cp.ByModel = make(map[string]*ModelUsageStats, len(in.ByModel))
		for k, v := range in.ByModel {
			if v != nil {
				mv := *v
				cp.ByModel[k] = &mv
			}
		}
	}
	return &cp
}

func sourceHasData(src *WeeklySourceLedger) bool {
	if src == nil {
		return false
	}
	if src.UsedMicroUSD > 0 || src.Requests > 0 || src.Failed > 0 ||
		src.InputTokens > 0 || src.OutputTokens > 0 ||
		src.CacheReadTokens > 0 || src.CacheWriteTokens > 0 || src.ReasoningTokens > 0 {
		return true
	}
	for _, d := range src.DailyMicroUSD {
		if d > 0 {
			return true
		}
	}
	return len(src.ByModel) > 0
}

func entryTopLevelHasData(entry *WeeklyLedgerEntry) bool {
	if entry == nil {
		return false
	}
	if entry.UsedMicroUSD > 0 || entry.Requests > 0 || entry.Failed > 0 ||
		entry.InputTokens > 0 || entry.OutputTokens > 0 ||
		entry.CacheReadTokens > 0 || entry.CacheWriteTokens > 0 || entry.ReasoningTokens > 0 {
		return true
	}
	for _, d := range entry.DailyMicroUSD {
		if d > 0 {
			return true
		}
	}
	return len(entry.ByModel) > 0
}

// ensureWeeklyRuntime initializes Runtime (and preserves pre-upgrade unknown-provenance totals
// in Unattributed rather than misattributing them to Runtime) so upgrading from older state files
// never double-counts previously migrated spend on re-import.
func ensureWeeklyRuntime(entry *WeeklyLedgerEntry) *WeeklySourceLedger {
	if entry.Runtime == nil && entry.LegacyBaseline == nil && entry.Unattributed == nil && entryTopLevelHasData(entry) {
		unattr := &WeeklySourceLedger{
			UsedMicroUSD:     entry.UsedMicroUSD,
			Requests:         entry.Requests,
			Failed:           entry.Failed,
			InputTokens:      entry.InputTokens,
			OutputTokens:     entry.OutputTokens,
			CacheReadTokens:  entry.CacheReadTokens,
			CacheWriteTokens: entry.CacheWriteTokens,
			ReasoningTokens:  entry.ReasoningTokens,
			DailyMicroUSD:    entry.DailyMicroUSD,
			ByModel:          make(map[string]*ModelUsageStats, len(entry.ByModel)),
		}
		for k, v := range entry.ByModel {
			if v != nil {
				mv := *v
				unattr.ByModel[k] = &mv
			}
		}
		entry.Unattributed = unattr
	}
	if entry.Runtime == nil {
		entry.Runtime = &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
	} else if entry.Runtime.ByModel == nil {
		entry.Runtime.ByModel = make(map[string]*ModelUsageStats)
	}
	return entry.Runtime
}

// syncWeeklyTotals deterministically materializes all top-level WeeklyLedgerEntry totals
// as Runtime + LegacyBaseline + Unattributed so UsedMicroUSD, Requests, Tokens, and ByModel always agree.
func syncWeeklyTotals(entry *WeeklyLedgerEntry) {
	if entry == nil {
		return
	}
	rt := ensureWeeklyRuntime(entry)

	entry.UsedMicroUSD = 0
	entry.Requests = 0
	entry.Failed = 0
	entry.InputTokens = 0
	entry.OutputTokens = 0
	entry.CacheReadTokens = 0
	entry.CacheWriteTokens = 0
	entry.ReasoningTokens = 0
	entry.DailyMicroUSD = [7]int64{}

	combined := make(map[string]*ModelUsageStats)
	addSource := func(src *WeeklySourceLedger) {
		if src == nil {
			return
		}
		entry.UsedMicroUSD += src.UsedMicroUSD
		entry.Requests += src.Requests
		entry.Failed += src.Failed
		entry.InputTokens += src.InputTokens
		entry.OutputTokens += src.OutputTokens
		entry.CacheReadTokens += src.CacheReadTokens
		entry.CacheWriteTokens += src.CacheWriteTokens
		entry.ReasoningTokens += src.ReasoningTokens
		for i := 0; i < 7; i++ {
			entry.DailyMicroUSD[i] += src.DailyMicroUSD[i]
		}
		for mName, ms := range src.ByModel {
			if ms == nil {
				continue
			}
			dst := combined[mName]
			if dst == nil {
				cp := *ms
				cp.Model = mName
				combined[mName] = &cp
				continue
			}
			dst.Requests += ms.Requests
			dst.Failed += ms.Failed
			dst.InputTokens += ms.InputTokens
			dst.OutputTokens += ms.OutputTokens
			dst.CacheReadTokens += ms.CacheReadTokens
			dst.CacheWriteTokens += ms.CacheWriteTokens
			dst.ReasoningTokens += ms.ReasoningTokens
			dst.CostMicroUSD += ms.CostMicroUSD
		}
	}

	addSource(rt)
	addSource(entry.LegacyBaseline)
	addSource(entry.Unattributed)
	entry.ByModel = combined
}

func sourceDominates(a, b *WeeklySourceLedger) bool {
	if a == nil || b == nil {
		return false
	}
	if a.UsedMicroUSD < b.UsedMicroUSD ||
		a.Requests < b.Requests ||
		a.Failed < b.Failed ||
		a.InputTokens < b.InputTokens ||
		a.OutputTokens < b.OutputTokens ||
		a.CacheReadTokens < b.CacheReadTokens ||
		a.CacheWriteTokens < b.CacheWriteTokens ||
		a.ReasoningTokens < b.ReasoningTokens {
		return false
	}
	for mName, bm := range b.ByModel {
		if bm == nil {
			continue
		}
		am := a.ByModel[mName]
		if am == nil {
			return false
		}
		if am.CostMicroUSD < bm.CostMicroUSD ||
			am.Requests < bm.Requests ||
			am.InputTokens < bm.InputTokens ||
			am.OutputTokens < bm.OutputTokens ||
			am.CacheReadTokens < bm.CacheReadTokens {
			return false
		}
	}
	return true
}

func sourceEqual(a, b *WeeklySourceLedger) bool {
	return sourceDominates(a, b) && sourceDominates(b, a)
}

// reconcileLegacyBaseline ensures repeated imports from cpa-key-policy are idempotent,
// older snapshots never regress a newer legacy baseline, newer cumulative snapshots
// advance cleanly, and entries with pre-upgrade Unattributed spend or incomparable
// snapshots are rejected explicitly instead of double-counting.
func reconcileLegacyBaseline(entry *WeeklyLedgerEntry, incoming *WeeklySourceLedger) (*WeeklySourceLedger, legacyBaselineAction) {
	if incoming == nil {
		if entry == nil {
			return nil, legacyBaselineUnchanged
		}
		return cloneWeeklySource(entry.LegacyBaseline), legacyBaselineUnchanged
	}
	if entry != nil && sourceHasData(entry.Unattributed) {
		return cloneWeeklySource(entry.LegacyBaseline), legacyBaselineConflict
	}
	var existing *WeeklySourceLedger
	if entry != nil {
		existing = entry.LegacyBaseline
	}
	if existing == nil {
		return cloneWeeklySource(incoming), legacyBaselineApplied
	}
	if sourceEqual(existing, incoming) || sourceDominates(existing, incoming) {
		return cloneWeeklySource(existing), legacyBaselineUnchanged
	}
	if sourceDominates(incoming, existing) {
		return cloneWeeklySource(incoming), legacyBaselineApplied
	}
	return cloneWeeklySource(existing), legacyBaselineConflict
}

func buildLegacyWeeklySource(lu *LegacyUsageState, weekStart, resetsAt int64, forceUnverified bool) *WeeklySourceLedger {
	src := &WeeklySourceLedger{
		UsedMicroUSD:    USDToMicroUSD(lu.Weekly.TotalUSD),
		Requests:        lu.Weekly.CallCount,
		InputTokens:     lu.Weekly.InputTokens,
		OutputTokens:    lu.Weekly.OutputTokens,
		CacheReadTokens: lu.Weekly.CacheReadTokens,
		ByModel:         make(map[string]*ModelUsageStats),
	}
	var sumCost, sumReq, sumIn, sumOut, sumCR int64
	for mName, mw := range lu.ByAlias {
		if !legacyWindowMatchesCurrentWeek(mw.Weekly, weekStart, resetsAt, forceUnverified) {
			continue
		}
		ms := &ModelUsageStats{
			Model:           mName,
			Requests:        mw.Weekly.CallCount,
			InputTokens:     mw.Weekly.InputTokens,
			OutputTokens:    mw.Weekly.OutputTokens,
			CacheReadTokens: mw.Weekly.CacheReadTokens,
			CostMicroUSD:    USDToMicroUSD(mw.Weekly.TotalUSD),
		}
		src.ByModel[mName] = ms
		sumCost += ms.CostMicroUSD
		sumReq += ms.Requests
		sumIn += ms.InputTokens
		sumOut += ms.OutputTokens
		sumCR += ms.CacheReadTokens
	}
	if sumCost > src.UsedMicroUSD {
		src.UsedMicroUSD = sumCost
	}
	if sumReq > src.Requests {
		src.Requests = sumReq
	}
	if sumIn > src.InputTokens {
		src.InputTokens = sumIn
	}
	if sumOut > src.OutputTokens {
		src.OutputTokens = sumOut
	}
	if sumCR > src.CacheReadTokens {
		src.CacheReadTokens = sumCR
	}
	return src
}

// projectNonTimestampedWeeklyItems extracts weekly-granularity (non-bucketed) summaries
// from a WeeklyLedgerEntry for a token, covering BOTH explicit LegacyBaseline and
// pre-upgrade Unattributed spend (deduplicated against any 5-minute buckets in the same week
// so upgraded runtime calls are never double-counted).
func projectNonTimestampedWeeklyItems(tok *TokenRecord, entry *WeeklyLedgerEntry, tokenBuckets []*TimeBucket) []LegacyWeeklyUsageItem {
	if tok == nil || entry == nil {
		return nil
	}
	weekStart := entry.WeekStart
	weekEnd := weekStart + 7*24*3600
	items := make([]LegacyWeeklyUsageItem, 0, 2)

	buildItem := func(source string, src *WeeklySourceLedger) LegacyWeeklyUsageItem {
		modelsOut := make([]ModelUsageStats, 0, len(src.ByModel))
		for _, ms := range src.ByModel {
			if ms != nil && (ms.CostMicroUSD > 0 || ms.Requests > 0 || ms.InputTokens > 0 || ms.OutputTokens > 0 || ms.CacheReadTokens > 0) {
				modelsOut = append(modelsOut, *ms)
			}
		}
		return LegacyWeeklyUsageItem{
			TokenID:          tok.ID,
			SeqID:            tok.SeqID,
			TokenName:        tok.Name,
			WeekStart:        weekStart,
			Source:           source,
			Requests:         src.Requests,
			InputTokens:      src.InputTokens,
			OutputTokens:     src.OutputTokens,
			CacheReadTokens:  src.CacheReadTokens,
			CacheWriteTokens: src.CacheWriteTokens,
			CostMicroUSD:     src.UsedMicroUSD,
			Models:           modelsOut,
		}
	}

	if sourceHasData(entry.LegacyBaseline) {
		items = append(items, buildItem("legacy_migration", entry.LegacyBaseline))
	}

	if sourceHasData(entry.Unattributed) {
		// Deduct any 5-minute buckets already recorded inside this same week to prevent
		// double-counting pre-upgrade runtime spend that already appears in time-series buckets.
		var bCost, bReqs, bIn, bOut, bCR, bCW int64
		bModels := make(map[string]*ModelUsageStats)
		for _, b := range tokenBuckets {
			if b == nil || b.StartTS < weekStart || b.StartTS >= weekEnd {
				continue
			}
			bCost += b.CostMicroUSD
			bReqs += b.Success
			bIn += b.InputTokens
			bOut += b.OutputTokens
			bCR += b.CacheReadTokens
			bCW += b.CacheWriteTokens
			for mName, ms := range b.ByModel {
				if ms == nil {
					continue
				}
				agg := bModels[mName]
				if agg == nil {
					agg = &ModelUsageStats{Model: mName}
					bModels[mName] = agg
				}
				agg.Requests += ms.Requests
				agg.InputTokens += ms.InputTokens
				agg.OutputTokens += ms.OutputTokens
				agg.CacheReadTokens += ms.CacheReadTokens
				agg.CacheWriteTokens += ms.CacheWriteTokens
				agg.CostMicroUSD += ms.CostMicroUSD
			}
		}

		subClamp := func(total, sub int64) int64 {
			if total > sub {
				return total - sub
			}
			return 0
		}
		rem := &WeeklySourceLedger{
			UsedMicroUSD:     subClamp(entry.Unattributed.UsedMicroUSD, bCost),
			Requests:         subClamp(entry.Unattributed.Requests, bReqs),
			InputTokens:      subClamp(entry.Unattributed.InputTokens, bIn),
			OutputTokens:     subClamp(entry.Unattributed.OutputTokens, bOut),
			CacheReadTokens:  subClamp(entry.Unattributed.CacheReadTokens, bCR),
			CacheWriteTokens: subClamp(entry.Unattributed.CacheWriteTokens, bCW),
			ByModel:          make(map[string]*ModelUsageStats),
		}
		for mName, ums := range entry.Unattributed.ByModel {
			if ums == nil {
				continue
			}
			bm := bModels[mName]
			var bmCost, bmReqs, bmIn, bmOut, bmCR, bmCW int64
			if bm != nil {
				bmCost, bmReqs, bmIn, bmOut, bmCR, bmCW = bm.CostMicroUSD, bm.Requests, bm.InputTokens, bm.OutputTokens, bm.CacheReadTokens, bm.CacheWriteTokens
			}
			rc := subClamp(ums.CostMicroUSD, bmCost)
			rr := subClamp(ums.Requests, bmReqs)
			ri := subClamp(ums.InputTokens, bmIn)
			ro := subClamp(ums.OutputTokens, bmOut)
			rcr := subClamp(ums.CacheReadTokens, bmCR)
			rcw := subClamp(ums.CacheWriteTokens, bmCW)
			if rc > 0 || rr > 0 || ri > 0 || ro > 0 || rcr > 0 || rcw > 0 {
				rem.ByModel[mName] = &ModelUsageStats{
					Model:            mName,
					Requests:         rr,
					InputTokens:      ri,
					OutputTokens:     ro,
					CacheReadTokens:  rcr,
					CacheWriteTokens: rcw,
					CostMicroUSD:     rc,
				}
			}
		}
		if sourceHasData(rem) {
			items = append(items, buildItem("unattributed", rem))
		}
	}
	return items
}

func cloneWeeklyHistory(in *WeeklyHistory) *WeeklyHistory {
	if in == nil {
		return nil
	}
	cp := *in
	if len(in.LegacyWeekly) > 0 {
		cp.LegacyWeekly = make([]LegacyWeeklyUsageItem, len(in.LegacyWeekly))
		for i, item := range in.LegacyWeekly {
			icp := item
			if len(item.Models) > 0 {
				icp.Models = make([]ModelUsageStats, len(item.Models))
				copy(icp.Models, item.Models)
			}
			cp.LegacyWeekly[i] = icp
		}
	}
	return &cp
}
