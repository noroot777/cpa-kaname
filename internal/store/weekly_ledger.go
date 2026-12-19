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

func addWeeklySources(a, b *WeeklySourceLedger) *WeeklySourceLedger {
	out := &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
	addOne := func(src *WeeklySourceLedger) {
		if src == nil {
			return
		}
		out.UsedMicroUSD += src.UsedMicroUSD
		out.Requests += src.Requests
		out.Failed += src.Failed
		out.InputTokens += src.InputTokens
		out.OutputTokens += src.OutputTokens
		out.CacheReadTokens += src.CacheReadTokens
		out.CacheWriteTokens += src.CacheWriteTokens
		out.ReasoningTokens += src.ReasoningTokens
		for i := 0; i < 7; i++ {
			out.DailyMicroUSD[i] += src.DailyMicroUSD[i]
		}
		for mName, ms := range src.ByModel {
			if ms == nil {
				continue
			}
			agg := out.ByModel[mName]
			if agg == nil {
				agg = &ModelUsageStats{Model: mName}
				out.ByModel[mName] = agg
			}
			agg.Requests += ms.Requests
			agg.Failed += ms.Failed
			agg.InputTokens += ms.InputTokens
			agg.OutputTokens += ms.OutputTokens
			agg.CacheReadTokens += ms.CacheReadTokens
			agg.CacheWriteTokens += ms.CacheWriteTokens
			agg.ReasoningTokens += ms.ReasoningTokens
			agg.CostMicroUSD += ms.CostMicroUSD
		}
	}
	addOne(a)
	addOne(b)
	return out
}

func topLevelAsWeeklySource(entry *WeeklyLedgerEntry) *WeeklySourceLedger {
	out := &WeeklySourceLedger{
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
	for mName, ms := range entry.ByModel {
		if ms != nil {
			cp := *ms
			out.ByModel[mName] = &cp
		}
	}
	return out
}

// upgradeV1WeeklyEntry performs a one-time v1 -> v2 schema migration of a WeeklyLedgerEntry.
// It handles EVERY prior v1 format:
//   - Pre-provenance v1 (Runtime, LegacyBaseline, Unattributed all nil)
//   - Intermediate v1 (where Unattributed held the un-deducted pre-upgrade total alongside
//     pre-upgrade 5-minute buckets, plus any runtime calls recorded while running intermediate v1)
//   - Already-split v1 (idempotent: max(existingRuntime, bucketAgg) preserves exact Runtime/Unattributed)
//
// LegacyBaseline is left untouched; Runtime + Unattributed are split once against same-week
// buckets so Runtime >= max(existingRuntime, bucketAgg) (clamped to nonLegacy) and Unattributed
// holds ONLY the frozen non-bucketed remainder.
func upgradeV1WeeklyEntry(entry *WeeklyLedgerEntry, preUpgradeBuckets []*TimeBucket) {
	if entry == nil {
		return
	}

	var existingRT, nonLegacy *WeeklySourceLedger
	if entry.Runtime == nil && entry.LegacyBaseline == nil && entry.Unattributed == nil {
		if !entryTopLevelHasData(entry) {
			entry.Runtime = &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
			return
		}
		existingRT = &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
		nonLegacy = topLevelAsWeeklySource(entry)
	} else {
		if entry.Runtime != nil {
			existingRT = cloneWeeklySource(entry.Runtime)
			if existingRT.ByModel == nil {
				existingRT.ByModel = make(map[string]*ModelUsageStats)
			}
		} else {
			existingRT = &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
		}
		nonLegacy = addWeeklySources(existingRT, entry.Unattributed)
	}

	weekStart := entry.WeekStart
	weekEnd := weekStart + 7*24*3600

	bucketAgg := &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
	for _, b := range preUpgradeBuckets {
		if b == nil || b.StartTS < weekStart || b.StartTS >= weekEnd {
			continue
		}
		bucketAgg.UsedMicroUSD += b.CostMicroUSD
		bucketAgg.Requests += b.Success
		bucketAgg.Failed += b.Failed
		bucketAgg.InputTokens += b.InputTokens
		bucketAgg.OutputTokens += b.OutputTokens
		bucketAgg.CacheReadTokens += b.CacheReadTokens
		bucketAgg.CacheWriteTokens += b.CacheWriteTokens
		bucketAgg.ReasoningTokens += b.ReasoningTokens
		if dayIdx := int((b.StartTS - weekStart) / (24 * 3600)); dayIdx >= 0 && dayIdx < 7 {
			bucketAgg.DailyMicroUSD[dayIdx] += b.CostMicroUSD
		}
		for mName, ms := range b.ByModel {
			if ms == nil {
				continue
			}
			agg := bucketAgg.ByModel[mName]
			if agg == nil {
				agg = &ModelUsageStats{Model: mName}
				bucketAgg.ByModel[mName] = agg
			}
			agg.Requests += ms.Requests
			agg.Failed += ms.Failed
			agg.InputTokens += ms.InputTokens
			agg.OutputTokens += ms.OutputTokens
			agg.CacheReadTokens += ms.CacheReadTokens
			agg.CacheWriteTokens += ms.CacheWriteTokens
			agg.ReasoningTokens += ms.ReasoningTokens
			agg.CostMicroUSD += ms.CostMicroUSD
		}
	}

	pickRuntime := func(total, curRT, bVal int64) int64 {
		v := curRT
		if bVal > v {
			v = bVal
		}
		if v > total {
			v = total
		}
		if v < 0 {
			return 0
		}
		return v
	}
	subClamp := func(total, sub int64) int64 {
		if total > sub {
			return total - sub
		}
		return 0
	}

	newRT := &WeeklySourceLedger{
		UsedMicroUSD:     pickRuntime(nonLegacy.UsedMicroUSD, existingRT.UsedMicroUSD, bucketAgg.UsedMicroUSD),
		Requests:         pickRuntime(nonLegacy.Requests, existingRT.Requests, bucketAgg.Requests),
		Failed:           pickRuntime(nonLegacy.Failed, existingRT.Failed, bucketAgg.Failed),
		InputTokens:      pickRuntime(nonLegacy.InputTokens, existingRT.InputTokens, bucketAgg.InputTokens),
		OutputTokens:     pickRuntime(nonLegacy.OutputTokens, existingRT.OutputTokens, bucketAgg.OutputTokens),
		CacheReadTokens:  pickRuntime(nonLegacy.CacheReadTokens, existingRT.CacheReadTokens, bucketAgg.CacheReadTokens),
		CacheWriteTokens: pickRuntime(nonLegacy.CacheWriteTokens, existingRT.CacheWriteTokens, bucketAgg.CacheWriteTokens),
		ReasoningTokens:  pickRuntime(nonLegacy.ReasoningTokens, existingRT.ReasoningTokens, bucketAgg.ReasoningTokens),
		ByModel:          make(map[string]*ModelUsageStats),
	}
	for i := 0; i < 7; i++ {
		newRT.DailyMicroUSD[i] = pickRuntime(nonLegacy.DailyMicroUSD[i], existingRT.DailyMicroUSD[i], bucketAgg.DailyMicroUSD[i])
	}

	unattr := &WeeklySourceLedger{
		UsedMicroUSD:     subClamp(nonLegacy.UsedMicroUSD, newRT.UsedMicroUSD),
		Requests:         subClamp(nonLegacy.Requests, newRT.Requests),
		Failed:           subClamp(nonLegacy.Failed, newRT.Failed),
		InputTokens:      subClamp(nonLegacy.InputTokens, newRT.InputTokens),
		OutputTokens:     subClamp(nonLegacy.OutputTokens, newRT.OutputTokens),
		CacheReadTokens:  subClamp(nonLegacy.CacheReadTokens, newRT.CacheReadTokens),
		CacheWriteTokens: subClamp(nonLegacy.CacheWriteTokens, newRT.CacheWriteTokens),
		ReasoningTokens:  subClamp(nonLegacy.ReasoningTokens, newRT.ReasoningTokens),
		ByModel:          make(map[string]*ModelUsageStats),
	}

	for mName, nm := range nonLegacy.ByModel {
		if nm == nil {
			continue
		}
		var er, bm ModelUsageStats
		if cur := existingRT.ByModel[mName]; cur != nil {
			er = *cur
		}
		if b := bucketAgg.ByModel[mName]; b != nil {
			bm = *b
		}
		rc := pickRuntime(nm.CostMicroUSD, er.CostMicroUSD, bm.CostMicroUSD)
		rr := pickRuntime(nm.Requests, er.Requests, bm.Requests)
		rf := pickRuntime(nm.Failed, er.Failed, bm.Failed)
		ri := pickRuntime(nm.InputTokens, er.InputTokens, bm.InputTokens)
		ro := pickRuntime(nm.OutputTokens, er.OutputTokens, bm.OutputTokens)
		rcr := pickRuntime(nm.CacheReadTokens, er.CacheReadTokens, bm.CacheReadTokens)
		rcw := pickRuntime(nm.CacheWriteTokens, er.CacheWriteTokens, bm.CacheWriteTokens)
		rre := pickRuntime(nm.ReasoningTokens, er.ReasoningTokens, bm.ReasoningTokens)
		if rc > 0 || rr > 0 || rf > 0 || ri > 0 || ro > 0 || rcr > 0 || rcw > 0 || rre > 0 {
			newRT.ByModel[mName] = &ModelUsageStats{
				Model:            mName,
				Requests:         rr,
				Failed:           rf,
				InputTokens:      ri,
				OutputTokens:     ro,
				CacheReadTokens:  rcr,
				CacheWriteTokens: rcw,
				ReasoningTokens:  rre,
				CostMicroUSD:     rc,
			}
		}
		uc := subClamp(nm.CostMicroUSD, rc)
		ur := subClamp(nm.Requests, rr)
		uf := subClamp(nm.Failed, rf)
		ui := subClamp(nm.InputTokens, ri)
		uo := subClamp(nm.OutputTokens, ro)
		ucr := subClamp(nm.CacheReadTokens, rcr)
		ucw := subClamp(nm.CacheWriteTokens, rcw)
		ure := subClamp(nm.ReasoningTokens, rre)
		if uc > 0 || ur > 0 || uf > 0 || ui > 0 || uo > 0 || ucr > 0 || ucw > 0 || ure > 0 {
			unattr.ByModel[mName] = &ModelUsageStats{
				Model:            mName,
				Requests:         ur,
				Failed:           uf,
				InputTokens:      ui,
				OutputTokens:     uo,
				CacheReadTokens:  ucr,
				CacheWriteTokens: ucw,
				ReasoningTokens:  ure,
				CostMicroUSD:     uc,
			}
		}
	}

	if sourceHasData(unattr) {
		for i := 0; i < 7; i++ {
			unattr.DailyMicroUSD[i] = subClamp(nonLegacy.DailyMicroUSD[i], newRT.DailyMicroUSD[i])
		}
		entry.Unattributed = unattr
	} else {
		newRT.DailyMicroUSD = nonLegacy.DailyMicroUSD
		entry.Unattributed = nil
	}
	entry.Runtime = newRT
	syncWeeklyTotals(entry)
}

// ensureWeeklyRuntime guarantees entry.Runtime is initialized. If entry is still in
// pre-source-separation format without buckets provided, top-level totals are safely
// placed in Unattributed rather than misattributed to Runtime.
func ensureWeeklyRuntime(entry *WeeklyLedgerEntry) *WeeklySourceLedger {
	if entry.Runtime == nil && entry.LegacyBaseline == nil && entry.Unattributed == nil {
		upgradeV1WeeklyEntry(entry, nil)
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
