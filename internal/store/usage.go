package store

import (
	"sort"
	"strings"
)

// RecordUsage records a completed request's token usage and micro-USD cost into both
// the current weekly ledger and the 5-minute time-series buckets.
// CPA passes the authenticated Principal (token ID) in UsageHandleRequest.APIKey;
// we match by token ID first, then fall back to hashing a plaintext secret key.
func (s *Store) RecordUsage(apiKeyOrID, alias, model string, failed bool, detail UsageDetail) bool {
	ident := strings.TrimSpace(apiKeyOrID)
	if ident == "" {
		return false
	}
	hash, _ := HashKey(ident)

	now := s.now()
	weekStart, _ := WeekBounds(now)
	dayIdx := DayIndexInWeek(now)
	bucketTS := (now.Unix() / BucketSeconds) * BucketSeconds
	cutoffTS := bucketTS - BucketRetentionSeconds

	effectiveModel := strings.TrimSpace(alias)
	if effectiveModel == "" {
		effectiveModel = strings.TrimSpace(model)
	}
	if effectiveModel == "" {
		effectiveModel = "unknown"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.enabled || len(s.tokens) == 0 {
		return false
	}
	tok, exists := s.tokens[ident]
	if !exists && hash != "" {
		tok, exists = s.tokensByHash[hash]
	}
	if !exists {
		return false
	}

	// Price against alias first if matched, otherwise upstream model.
	// Use actual upstream model (when present) for cache accounting semantics (e.g. Claude additive cache).
	upstreamModel := strings.TrimSpace(model)
	priceModel := effectiveModel
	if _, ok := MatchModelPrice(s.settings.Models, priceModel); !ok && upstreamModel != "" {
		priceModel = upstreamModel
	}
	semanticModel := upstreamModel
	if semanticModel == "" {
		semanticModel = effectiveModel
	}

	var costMicroUSD, regIn, outTok, cacheRead, cacheWrite int64
	if !failed {
		costMicroUSD, regIn, outTok, cacheRead, cacheWrite = ComputeUsageCostWithSemantics(
			s.settings.Models,
			priceModel,
			semanticModel,
			detail,
		)
	}
	reasoning := detail.ReasoningTokens
	if reasoning < 0 {
		reasoning = 0
	}

	s.rolloverWeekIfNeededLocked(weekStart)

	entry := s.weekly[tok.ID]
	if entry == nil || entry.WeekStart != weekStart {
		entry = &WeeklyLedgerEntry{
			WeekStart: weekStart,
			ByModel:   make(map[string]*ModelUsageStats),
			Runtime:   &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
		}
		s.weekly[tok.ID] = entry
	}
	rt := ensureWeeklyRuntime(entry)

	if failed {
		rt.Failed++
	} else {
		rt.Requests++
		rt.UsedMicroUSD += costMicroUSD
		rt.InputTokens += regIn
		rt.OutputTokens += outTok
		rt.CacheReadTokens += cacheRead
		rt.CacheWriteTokens += cacheWrite
		rt.ReasoningTokens += reasoning
		if dayIdx >= 0 && dayIdx < 7 {
			rt.DailyMicroUSD[dayIdx] += costMicroUSD
		}
	}

	ms := rt.ByModel[effectiveModel]
	if ms == nil {
		ms = &ModelUsageStats{Model: effectiveModel}
		rt.ByModel[effectiveModel] = ms
	}
	if failed {
		ms.Failed++
	} else {
		ms.Requests++
		ms.InputTokens += regIn
		ms.OutputTokens += outTok
		ms.CacheReadTokens += cacheRead
		ms.CacheWriteTokens += cacheWrite
		ms.ReasoningTokens += reasoning
		ms.CostMicroUSD += costMicroUSD
	}
	syncWeeklyTotals(entry)

	list := s.buckets[tok.ID]
	firstValid := 0
	for firstValid < len(list) && list[firstValid].StartTS < cutoffTS {
		firstValid++
	}
	if firstValid > 0 {
		list = append([]*TimeBucket(nil), list[firstValid:]...)
	}

	var cur *TimeBucket
	if len(list) > 0 && list[len(list)-1].StartTS == bucketTS {
		cur = list[len(list)-1]
	} else {
		cur = &TimeBucket{
			StartTS: bucketTS,
			ByModel: make(map[string]*ModelUsageStats),
		}
		list = append(list, cur)
	}
	if cur.ByModel == nil {
		cur.ByModel = make(map[string]*ModelUsageStats)
	}
	cur.Total++
	if failed {
		cur.Failed++
	} else {
		cur.Success++
		cur.InputTokens += regIn
		cur.OutputTokens += outTok
		cur.CacheReadTokens += cacheRead
		cur.CacheWriteTokens += cacheWrite
		cur.ReasoningTokens += reasoning
		cur.CostMicroUSD += costMicroUSD
	}
	bms := cur.ByModel[effectiveModel]
	if bms == nil {
		bms = &ModelUsageStats{Model: effectiveModel}
		cur.ByModel[effectiveModel] = bms
	}
	if failed {
		bms.Failed++
	} else {
		bms.Requests++
		bms.InputTokens += regIn
		bms.OutputTokens += outTok
		bms.CacheReadTokens += cacheRead
		bms.CacheWriteTokens += cacheWrite
		bms.ReasoningTokens += reasoning
		bms.CostMicroUSD += costMicroUSD
	}
	s.buckets[tok.ID] = list
	s.dirtyGen++
	return true
}

func (s *Store) rolloverWeekIfNeededLocked(currentWeekStart int64) {
	prevWeekStart := currentWeekStart - 7*24*3600
	var aggregated [7]int64
	foundPrev := false
	for _, entry := range s.weekly {
		if entry != nil && entry.WeekStart == prevWeekStart {
			foundPrev = true
			for i := 0; i < 7; i++ {
				aggregated[i] += entry.DailyMicroUSD[i]
			}
		}
	}
	if foundPrev && (s.previousWeek == nil || s.previousWeek.WeekStart < prevWeekStart) {
		s.previousWeek = &WeeklyHistory{
			WeekStart:     prevWeekStart,
			DailyMicroUSD: aggregated,
		}
	}
}

// QueryUsage aggregates 5-minute buckets over [startTS, endTS] into an adaptive display interval.
func (s *Store) QueryUsage(tokenID string, startTS, endTS int64) UsageReportResponse {
	nowTime := s.now()
	now := nowTime.Unix()
	if endTS <= 0 {
		endTS = now
	}
	if startTS <= 0 || startTS >= endTS {
		startTS = endTS - 3600
	}
	span := endTS - startTS
	interval := pickIntervalSecs(span)
	weekStart, resetsAt := WeekBounds(nowTime)
	overlapsCurrentWeek := endTS >= weekStart && startTS < resetsAt

	s.mu.RLock()
	defer s.mu.RUnlock()

	targetIDs := make([]string, 0, len(s.tokens))
	if strings.TrimSpace(tokenID) != "" {
		if _, ok := s.tokens[strings.TrimSpace(tokenID)]; ok {
			targetIDs = append(targetIDs, strings.TrimSpace(tokenID))
		}
	} else {
		for id := range s.tokens {
			targetIDs = append(targetIDs, id)
		}
	}

	seriesList := make([]KeyUsageSeries, 0, len(targetIDs))
	legacyWeekly := make([]LegacyWeeklyUsageItem, 0)
	for _, id := range targetIDs {
		tok := s.tokens[id]
		if tok == nil {
			continue
		}
		if overlapsCurrentWeek {
			if entry := s.weekly[id]; entry != nil && entry.WeekStart == weekStart && sourceHasData(entry.LegacyBaseline) {
				leg := entry.LegacyBaseline
				modelsOut := make([]ModelUsageStats, 0, len(leg.ByModel))
				for _, ms := range leg.ByModel {
					if ms != nil {
						modelsOut = append(modelsOut, *ms)
					}
				}
				sort.Slice(modelsOut, func(i, j int) bool {
					if modelsOut[i].CostMicroUSD != modelsOut[j].CostMicroUSD {
						return modelsOut[i].CostMicroUSD > modelsOut[j].CostMicroUSD
					}
					return modelsOut[i].Model < modelsOut[j].Model
				})
				legacyWeekly = append(legacyWeekly, LegacyWeeklyUsageItem{
					TokenID:          tok.ID,
					SeqID:            tok.SeqID,
					TokenName:        tok.Name,
					WeekStart:        weekStart,
					Requests:         leg.Requests,
					InputTokens:      leg.InputTokens,
					OutputTokens:     leg.OutputTokens,
					CacheReadTokens:  leg.CacheReadTokens,
					CacheWriteTokens: leg.CacheWriteTokens,
					CostMicroUSD:     leg.UsedMicroUSD,
					Models:           modelsOut,
				})
			}
		}
		rawBuckets := s.buckets[id]
		merged := make(map[int64]*TimeBucket)
		modelMap := make(map[string]*ModelUsageStats)

		series := KeyUsageSeries{
			TokenID:   tok.ID,
			SeqID:     tok.SeqID,
			TokenName: tok.Name,
		}

		for _, b := range rawBuckets {
			if b.StartTS+BucketSeconds <= startTS || b.StartTS > endTS {
				continue
			}
			slot := (b.StartTS / interval) * interval
			acc := merged[slot]
			if acc == nil {
				acc = &TimeBucket{StartTS: slot}
				merged[slot] = acc
			}
			acc.Total += b.Total
			acc.Success += b.Success
			acc.Failed += b.Failed
			acc.InputTokens += b.InputTokens
			acc.OutputTokens += b.OutputTokens
			acc.CacheReadTokens += b.CacheReadTokens
			acc.CacheWriteTokens += b.CacheWriteTokens
			acc.ReasoningTokens += b.ReasoningTokens
			acc.CostMicroUSD += b.CostMicroUSD

			series.Total += b.Total
			series.Success += b.Success
			series.Failed += b.Failed
			series.InputTokens += b.InputTokens
			series.OutputTokens += b.OutputTokens
			series.CacheReadTokens += b.CacheReadTokens
			series.CacheWriteTokens += b.CacheWriteTokens
			series.ReasoningTokens += b.ReasoningTokens
			series.CostMicroUSD += b.CostMicroUSD

			for mName, ms := range b.ByModel {
				agg := modelMap[mName]
				if agg == nil {
					agg = &ModelUsageStats{Model: mName}
					modelMap[mName] = agg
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

		if series.Total == 0 && strings.TrimSpace(tokenID) == "" {
			continue
		}

		bucketsOut := make([]TimeBucket, 0, len(merged))
		for _, acc := range merged {
			bucketsOut = append(bucketsOut, *acc)
		}
		sort.Slice(bucketsOut, func(i, j int) bool { return bucketsOut[i].StartTS < bucketsOut[j].StartTS })

		modelsOut := make([]ModelUsageStats, 0, len(modelMap))
		for _, agg := range modelMap {
			modelsOut = append(modelsOut, *agg)
		}
		sort.Slice(modelsOut, func(i, j int) bool {
			ti := aggTotalTokens(modelsOut[i])
			tj := aggTotalTokens(modelsOut[j])
			if ti != tj {
				return ti > tj
			}
			return modelsOut[i].Model < modelsOut[j].Model
		})

		series.Buckets = bucketsOut
		series.Models = modelsOut
		seriesList = append(seriesList, series)
	}

	sort.Slice(seriesList, func(i, j int) bool {
		ti := seriesList[i].InputTokens + seriesList[i].OutputTokens + seriesList[i].CacheReadTokens + seriesList[i].CacheWriteTokens
		tj := seriesList[j].InputTokens + seriesList[j].OutputTokens + seriesList[j].CacheReadTokens + seriesList[j].CacheWriteTokens
		if ti != tj {
			return ti > tj
		}
		return seriesList[i].SeqID < seriesList[j].SeqID
	})

	sort.Slice(legacyWeekly, func(i, j int) bool {
		if legacyWeekly[i].CostMicroUSD != legacyWeekly[j].CostMicroUSD {
			return legacyWeekly[i].CostMicroUSD > legacyWeekly[j].CostMicroUSD
		}
		return legacyWeekly[i].SeqID < legacyWeekly[j].SeqID
	})

	return UsageReportResponse{
		StartTS:      startTS,
		EndTS:        endTS,
		IntervalSecs: interval,
		Keys:         seriesList,
		LegacyWeekly: legacyWeekly,
	}
}

func aggTotalTokens(m ModelUsageStats) int64 {
	return m.InputTokens + m.OutputTokens + m.CacheReadTokens + m.CacheWriteTokens
}

func pickIntervalSecs(spanSecs int64) int64 {
	switch {
	case spanSecs <= 3*3600:
		return 300 // 5m
	case spanSecs <= 12*3600:
		return 900 // 15m
	case spanSecs <= 48*3600:
		return 3600 // 1h
	default:
		return 3 * 3600 // 3h
	}
}
