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

// upgradePreProvenanceEntry performs a one-time upgrade of a pre-source-separation
// WeeklyLedgerEntry (where Runtime, LegacyBaseline, and Unattributed are all nil).
// Any 5-minute buckets already recorded inside that same week are attributed to Runtime,
// and ONLY the non-bucketed remainder is frozen into Unattributed so subsequent post-upgrade
// RecordUsage calls NEVER reduce Unattributed.
// Returns true if the entry was upgraded from legacy schema.
func upgradePreProvenanceEntry(entry *WeeklyLedgerEntry, preUpgradeBuckets []*TimeBucket) bool {
	if entry == nil || entry.Runtime != nil || entry.LegacyBaseline != nil || entry.Unattributed != nil {
		return false
	}
	if !entryTopLevelHasData(entry) {
		entry.Runtime = &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
		return false
	}

	weekStart := entry.WeekStart
	weekEnd := weekStart + 7*24*3600

	rt := &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)}
	for _, b := range preUpgradeBuckets {
		if b == nil || b.StartTS < weekStart || b.StartTS >= weekEnd {
			continue
		}
		rt.UsedMicroUSD += b.CostMicroUSD
		rt.Requests += b.Success
		rt.Failed += b.Failed
		rt.InputTokens += b.InputTokens
		rt.OutputTokens += b.OutputTokens
		rt.CacheReadTokens += b.CacheReadTokens
		rt.CacheWriteTokens += b.CacheWriteTokens
		rt.ReasoningTokens += b.ReasoningTokens
		if dayIdx := int((b.StartTS - weekStart) / (24 * 3600)); dayIdx >= 0 && dayIdx < 7 {
			rt.DailyMicroUSD[dayIdx] += b.CostMicroUSD
		}
		for mName, ms := range b.ByModel {
			if ms == nil {
				continue
			}
			agg := rt.ByModel[mName]
			if agg == nil {
				agg = &ModelUsageStats{Model: mName}
				rt.ByModel[mName] = agg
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

	// Clamp bucketed runtime totals so Runtime never exceeds the entry's recorded totals.
	minI64 := func(a, b int64) int64 {
		if a < b {
			return a
		}
		return b
	}
	subClamp := func(total, sub int64) int64 {
		if total > sub {
			return total - sub
		}
		return 0
	}
	rt.UsedMicroUSD = minI64(rt.UsedMicroUSD, entry.UsedMicroUSD)
	rt.Requests = minI64(rt.Requests, entry.Requests)
	rt.Failed = minI64(rt.Failed, entry.Failed)
	rt.InputTokens = minI64(rt.InputTokens, entry.InputTokens)
	rt.OutputTokens = minI64(rt.OutputTokens, entry.OutputTokens)
	rt.CacheReadTokens = minI64(rt.CacheReadTokens, entry.CacheReadTokens)
	rt.CacheWriteTokens = minI64(rt.CacheWriteTokens, entry.CacheWriteTokens)
	rt.ReasoningTokens = minI64(rt.ReasoningTokens, entry.ReasoningTokens)
	for i := 0; i < 7; i++ {
		rt.DailyMicroUSD[i] = minI64(rt.DailyMicroUSD[i], entry.DailyMicroUSD[i])
	}

	unattr := &WeeklySourceLedger{
		UsedMicroUSD:     subClamp(entry.UsedMicroUSD, rt.UsedMicroUSD),
		Requests:         subClamp(entry.Requests, rt.Requests),
		Failed:           subClamp(entry.Failed, rt.Failed),
		InputTokens:      subClamp(entry.InputTokens, rt.InputTokens),
		OutputTokens:     subClamp(entry.OutputTokens, rt.OutputTokens),
		CacheReadTokens:  subClamp(entry.CacheReadTokens, rt.CacheReadTokens),
		CacheWriteTokens: subClamp(entry.CacheWriteTokens, rt.CacheWriteTokens),
		ReasoningTokens:  subClamp(entry.ReasoningTokens, rt.ReasoningTokens),
		ByModel:          make(map[string]*ModelUsageStats),
	}

	// Discard any bucket model not present in entry.ByModel so Runtime never invents models.
	for mName := range rt.ByModel {
		if entry.ByModel[mName] == nil {
			delete(rt.ByModel, mName)
		}
	}

	for mName, em := range entry.ByModel {
		if em == nil {
			continue
		}
		rm := rt.ByModel[mName]
		if rm != nil {
			rm.CostMicroUSD = minI64(rm.CostMicroUSD, em.CostMicroUSD)
			rm.Requests = minI64(rm.Requests, em.Requests)
			rm.Failed = minI64(rm.Failed, em.Failed)
			rm.InputTokens = minI64(rm.InputTokens, em.InputTokens)
			rm.OutputTokens = minI64(rm.OutputTokens, em.OutputTokens)
			rm.CacheReadTokens = minI64(rm.CacheReadTokens, em.CacheReadTokens)
			rm.CacheWriteTokens = minI64(rm.CacheWriteTokens, em.CacheWriteTokens)
			rm.ReasoningTokens = minI64(rm.ReasoningTokens, em.ReasoningTokens)
		}
		var rc, rr, rf, ri, ro, rcr, rcw, rre int64
		if rm != nil {
			rc, rr, rf, ri, ro, rcr, rcw, rre = rm.CostMicroUSD, rm.Requests, rm.Failed, rm.InputTokens, rm.OutputTokens, rm.CacheReadTokens, rm.CacheWriteTokens, rm.ReasoningTokens
		}
		uc := subClamp(em.CostMicroUSD, rc)
		ur := subClamp(em.Requests, rr)
		uf := subClamp(em.Failed, rf)
		ui := subClamp(em.InputTokens, ri)
		uo := subClamp(em.OutputTokens, ro)
		ucr := subClamp(em.CacheReadTokens, rcr)
		ucw := subClamp(em.CacheWriteTokens, rcw)
		ure := subClamp(em.ReasoningTokens, rre)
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

	// Preserve existing DailyMicroUSD losslessly across Runtime and Unattributed without double-counting.
	if sourceHasData(unattr) {
		for i := 0; i < 7; i++ {
			unattr.DailyMicroUSD[i] = subClamp(entry.DailyMicroUSD[i], rt.DailyMicroUSD[i])
		}
		entry.Unattributed = unattr
	} else {
		rt.DailyMicroUSD = entry.DailyMicroUSD
		entry.Unattributed = nil
	}
	entry.Runtime = rt
	syncWeeklyTotals(entry)
	return true
}

// ensureWeeklyRuntime guarantees entry.Runtime is initialized. If entry is still in
// pre-source-separation format without buckets provided, top-level totals are safely
// placed in Unattributed rather than misattributed to Runtime.
func ensureWeeklyRuntime(entry *WeeklyLedgerEntry) *WeeklySourceLedger {
	if entry.Runtime == nil && entry.LegacyBaseline == nil && entry.Unattributed == nil {
		upgradePreProvenanceEntry(entry, nil)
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

// projectNonTimestampedWeeklyItems reads the frozen non-bucketed weekly sources
// (LegacyBaseline and Unattributed) directly without ever subtracting post-upgrade Runtime buckets.
func projectNonTimestampedWeeklyItems(tok *TokenRecord, entry *WeeklyLedgerEntry) []LegacyWeeklyUsageItem {
	if tok == nil || entry == nil {
		return nil
	}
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
			WeekStart:        entry.WeekStart,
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
		items = append(items, buildItem("unattributed", entry.Unattributed))
	}
	return items
}

// archivePreviousWeek archives previous-week daily totals and per-token non-timestamped
// weekly summaries from weekly into a cloned/updated WeeklyHistory. Used identically by
// ALL week-replacement entry points (RecordUsage AND ImportLegacyPolicyState stage/apply).
func archivePreviousWeek(
	currentWeekStart int64,
	existing *WeeklyHistory,
	tokens map[string]*TokenRecord,
	weekly map[string]*WeeklyLedgerEntry,
) *WeeklyHistory {
	prevWeekStart := currentWeekStart - 7*24*3600
	var aggregated [7]int64
	foundPrev := false
	archivedLegacy := make([]LegacyWeeklyUsageItem, 0)

	for id, entry := range weekly {
		if entry == nil || entry.WeekStart != prevWeekStart {
			continue
		}
		foundPrev = true
		for i := 0; i < 7; i++ {
			aggregated[i] += entry.DailyMicroUSD[i]
		}
		if tok := tokens[id]; tok != nil {
			archivedLegacy = append(archivedLegacy, projectNonTimestampedWeeklyItems(tok, entry)...)
		}
	}
	if !foundPrev {
		return cloneWeeklyHistory(existing)
	}
	if existing == nil || existing.WeekStart < prevWeekStart {
		return &WeeklyHistory{
			WeekStart:     prevWeekStart,
			DailyMicroUSD: aggregated,
			LegacyWeekly:  archivedLegacy,
		}
	}
	out := cloneWeeklyHistory(existing)
	if out.WeekStart == prevWeekStart && len(archivedLegacy) > 0 {
		seen := make(map[string]struct{}, len(out.LegacyWeekly))
		for _, it := range out.LegacyWeekly {
			seen[it.TokenID+"|"+it.Source] = struct{}{}
		}
		for _, it := range archivedLegacy {
			key := it.TokenID + "|" + it.Source
			if _, ok := seen[key]; !ok {
				out.LegacyWeekly = append(out.LegacyWeekly, it)
				seen[key] = struct{}{}
			}
		}
	}
	return out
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
