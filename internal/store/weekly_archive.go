package store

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
			if ms != nil && (ms.CostMicroUSD > 0 || ms.Requests > 0 || ms.Failed > 0 || ms.InputTokens > 0 || ms.OutputTokens > 0 || ms.CacheReadTokens > 0 || ms.CacheWriteTokens > 0 || ms.ReasoningTokens > 0) {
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
			WeekStart:         prevWeekStart,
			ProvenanceVersion: stateVersion,
			DailyMicroUSD:     aggregated,
			LegacyWeekly:      archivedLegacy,
		}
	}
	out := cloneWeeklyHistory(existing)
	if out.ProvenanceVersion < stateVersion {
		out.ProvenanceVersion = stateVersion
	}
	if out.WeekStart == prevWeekStart && len(archivedLegacy) > 0 {
		idxByKey := make(map[string]int, len(out.LegacyWeekly))
		for i, it := range out.LegacyWeekly {
			idxByKey[it.TokenID+"|"+it.Source] = i
		}
		for _, it := range archivedLegacy {
			key := it.TokenID + "|" + it.Source
			if idx, ok := idxByKey[key]; ok {
				out.LegacyWeekly[idx] = it
			} else {
				idxByKey[key] = len(out.LegacyWeekly)
				out.LegacyWeekly = append(out.LegacyWeekly, it)
			}
		}
	}
	return out
}

// publishImportedWeeklyBaselinesLocked publishes staged legacy weekly baselines belonging to
// stagedWeekStart while respecting the current clock week (nowWeekStart) and any concurrent
// live week entries:
//   - same week (nowWeekStart <= stagedWeekStart): archives prior week and updates s.weekly[id];
//   - crossed into next week during disk write (stagedWeekStart == nowWeekStart-7d): preserves
//     the imported baselines in s.previousWeek (and s.weekly[id] if not yet replaced by
//     nowWeekStart) without charging nowWeekStart's quota;
//   - older than previousWeek (stagedWeekStart < nowWeekStart-7d): skips and returns droppedCount
//     so callers report exact published counts and re-persist the reconciled snapshot.
func (s *Store) publishImportedWeeklyBaselinesLocked(
	stagedWeekStart int64,
	nowWeekStart int64,
	importedLegacyBaselines map[string]*WeeklySourceLedger,
) (droppedCount int, diverged bool) {
	if len(importedLegacyBaselines) == 0 {
		return 0, false
	}
	const weekSeconds = int64(7 * 24 * 3600)
	prevWeekOfNow := nowWeekStart - weekSeconds

	if nowWeekStart <= stagedWeekStart {
		s.previousWeek = archivePreviousWeek(stagedWeekStart, s.previousWeek, s.tokens, s.weekly)
		for id, baseline := range importedLegacyBaselines {
			live := s.weekly[id]
			if live != nil && live.WeekStart > stagedWeekStart {
				diverged = true
				if live.WeekStart == stagedWeekStart+weekSeconds {
					synth := &WeeklyLedgerEntry{
						WeekStart:      stagedWeekStart,
						ByModel:        make(map[string]*ModelUsageStats),
						Runtime:        &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
						LegacyBaseline: cloneWeeklySource(baseline),
					}
					syncWeeklyTotals(synth)
					s.previousWeek = archivePreviousWeek(live.WeekStart, s.previousWeek, s.tokens, map[string]*WeeklyLedgerEntry{id: synth})
				} else {
					droppedCount++
				}
				continue
			}
			if live == nil || live.WeekStart != stagedWeekStart {
				live = &WeeklyLedgerEntry{
					WeekStart: stagedWeekStart,
					ByModel:   make(map[string]*ModelUsageStats),
					Runtime:   &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
				}
				s.weekly[id] = live
			}
			ensureWeeklyRuntime(live)
			live.LegacyBaseline = cloneWeeklySource(baseline)
			syncWeeklyTotals(live)
		}
		return droppedCount, diverged
	}

	if stagedWeekStart == prevWeekOfNow {
		diverged = true
		extraToArchive := make(map[string]*WeeklyLedgerEntry)
		for id, baseline := range importedLegacyBaselines {
			live := s.weekly[id]
			if live != nil && live.WeekStart > stagedWeekStart {
				// Concurrent new-week RecordUsage already rolled s.weekly[id] forward;
				// archive this baseline directly into previousWeek without touching new-week quota.
				synth := &WeeklyLedgerEntry{
					WeekStart:      stagedWeekStart,
					ByModel:        make(map[string]*ModelUsageStats),
					Runtime:        &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
					LegacyBaseline: cloneWeeklySource(baseline),
				}
				syncWeeklyTotals(synth)
				extraToArchive[id] = synth
				continue
			}
			if live == nil || live.WeekStart != stagedWeekStart {
				live = &WeeklyLedgerEntry{
					WeekStart: stagedWeekStart,
					ByModel:   make(map[string]*ModelUsageStats),
					Runtime:   &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
				}
				s.weekly[id] = live
			}
			ensureWeeklyRuntime(live)
			live.LegacyBaseline = cloneWeeklySource(baseline)
			syncWeeklyTotals(live)
		}
		s.previousWeek = archivePreviousWeek(nowWeekStart, s.previousWeek, s.tokens, s.weekly)
		if len(extraToArchive) > 0 {
			s.previousWeek = archivePreviousWeek(nowWeekStart, s.previousWeek, s.tokens, extraToArchive)
		}
		return 0, true
	}

	// Clock advanced >= 2 weeks during disk write: staged baselines are outside both current and previous week.
	return len(importedLegacyBaselines), true
}

// upgradeV1PreviousWeek migrates a pre-v2 PreviousWeek archive into v2 provenance semantics.
// Legacy-migration summaries never generate 5-minute buckets and are verified non-overlapping.
// Unattributed v1 summaries are verified non-overlapping when no same-week 5-minute buckets
// exist for that token; when same-week buckets exist (ambiguous between pre-deducted and
// un-deducted v1 builds), the item is explicitly flagged with OverlapUncertain and the
// same-week bucket cost instead of silently double-counting or blindly subtracting.
func upgradeV1PreviousWeek(prev *WeeklyHistory, buckets map[string][]*TimeBucket) bool {
	if prev == nil || prev.ProvenanceVersion >= stateVersion {
		return false
	}
	prevStart := prev.WeekStart
	prevEnd := prevStart + 7*24*3600
	for i := range prev.LegacyWeekly {
		it := &prev.LegacyWeekly[i]
		if it.Source != "unattributed" {
			it.OverlapUncertain = false
			it.OverlapBucketCostMicroUSD = 0
			continue
		}
		var bucketCost int64
		hasBucketData := false
		for _, b := range buckets[it.TokenID] {
			if b == nil || b.StartTS < prevStart || b.StartTS >= prevEnd {
				continue
			}
			if b.Total > 0 || b.CostMicroUSD > 0 || b.InputTokens > 0 || b.OutputTokens > 0 || b.CacheReadTokens > 0 || b.CacheWriteTokens > 0 {
				hasBucketData = true
				bucketCost += b.CostMicroUSD
			}
		}
		if hasBucketData {
			it.OverlapUncertain = true
			it.OverlapBucketCostMicroUSD = bucketCost
		} else {
			it.OverlapUncertain = false
			it.OverlapBucketCostMicroUSD = 0
		}
	}
	prev.ProvenanceVersion = stateVersion
	return true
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
