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

// ensureWeeklyRuntime returns entry.Runtime, lazily promoting top-level fields from
// pre-source-separation persisted state files so upgrades remain 100% lossless.
func ensureWeeklyRuntime(entry *WeeklyLedgerEntry) *WeeklySourceLedger {
	if entry.Runtime != nil {
		if entry.Runtime.ByModel == nil {
			entry.Runtime.ByModel = make(map[string]*ModelUsageStats)
		}
		return entry.Runtime
	}
	rt := &WeeklySourceLedger{
		ByModel: make(map[string]*ModelUsageStats),
	}
	if entry.LegacyBaseline == nil {
		rt.UsedMicroUSD = entry.UsedMicroUSD
		rt.Requests = entry.Requests
		rt.Failed = entry.Failed
		rt.InputTokens = entry.InputTokens
		rt.OutputTokens = entry.OutputTokens
		rt.CacheReadTokens = entry.CacheReadTokens
		rt.CacheWriteTokens = entry.CacheWriteTokens
		rt.ReasoningTokens = entry.ReasoningTokens
		rt.DailyMicroUSD = entry.DailyMicroUSD
		for k, v := range entry.ByModel {
			if v != nil {
				mv := *v
				rt.ByModel[k] = &mv
			}
		}
	}
	entry.Runtime = rt
	return rt
}

// syncWeeklyTotals deterministically materializes all top-level WeeklyLedgerEntry totals
// as Runtime + LegacyBaseline so UsedMicroUSD, Requests, Tokens, and ByModel always agree.
func syncWeeklyTotals(entry *WeeklyLedgerEntry) {
	if entry == nil {
		return
	}
	rt := ensureWeeklyRuntime(entry)
	leg := entry.LegacyBaseline

	entry.UsedMicroUSD = rt.UsedMicroUSD
	entry.Requests = rt.Requests
	entry.Failed = rt.Failed
	entry.InputTokens = rt.InputTokens
	entry.OutputTokens = rt.OutputTokens
	entry.CacheReadTokens = rt.CacheReadTokens
	entry.CacheWriteTokens = rt.CacheWriteTokens
	entry.ReasoningTokens = rt.ReasoningTokens
	entry.DailyMicroUSD = rt.DailyMicroUSD

	combined := make(map[string]*ModelUsageStats, len(rt.ByModel))
	addModel := func(mName string, src *ModelUsageStats) {
		if src == nil {
			return
		}
		dst := combined[mName]
		if dst == nil {
			cp := *src
			cp.Model = mName
			combined[mName] = &cp
			return
		}
		dst.Requests += src.Requests
		dst.Failed += src.Failed
		dst.InputTokens += src.InputTokens
		dst.OutputTokens += src.OutputTokens
		dst.CacheReadTokens += src.CacheReadTokens
		dst.CacheWriteTokens += src.CacheWriteTokens
		dst.ReasoningTokens += src.ReasoningTokens
		dst.CostMicroUSD += src.CostMicroUSD
	}

	for mName, ms := range rt.ByModel {
		addModel(mName, ms)
	}
	if leg != nil {
		entry.UsedMicroUSD += leg.UsedMicroUSD
		entry.Requests += leg.Requests
		entry.Failed += leg.Failed
		entry.InputTokens += leg.InputTokens
		entry.OutputTokens += leg.OutputTokens
		entry.CacheReadTokens += leg.CacheReadTokens
		entry.CacheWriteTokens += leg.CacheWriteTokens
		entry.ReasoningTokens += leg.ReasoningTokens
		for i := 0; i < 7; i++ {
			entry.DailyMicroUSD[i] += leg.DailyMicroUSD[i]
		}
		for mName, ms := range leg.ByModel {
			addModel(mName, ms)
		}
	}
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
// advance cleanly, and incomparable snapshots from conflicting sources are rejected explicitly.
func reconcileLegacyBaseline(existing, incoming *WeeklySourceLedger) (*WeeklySourceLedger, legacyBaselineAction) {
	if incoming == nil {
		return cloneWeeklySource(existing), legacyBaselineUnchanged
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
	// Guarantee the legacy baseline itself never has totals smaller than its own model breakdown.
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
