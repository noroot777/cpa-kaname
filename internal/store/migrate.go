package store

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// LegacyPolicyState mirrors the JSON structure persisted by cpa-key-policy-state.json
// so existing keys can be migrated seamlessly without reissuing client API keys.
type LegacyPolicyState struct {
	Keys    []LegacyPolicyKey            `json:"keys"`
	Aliases []LegacyAliasMapping         `json:"aliases,omitempty"`
	Usage   map[string]*LegacyUsageState `json:"usage,omitempty"`
}

type LegacyPolicyKey struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	Enabled             bool      `json:"enabled"`
	KeyHash             string    `json:"key_hash"`
	KeyPreview          string    `json:"key_preview"`
	RPM                 int       `json:"rpm"`
	WeeklyLimitUSD      float64   `json:"weekly_limit_usd,omitempty"`
	AllowModelsEndpoint bool      `json:"allow_models_endpoint"`
	CreatedAt           time.Time `json:"created_at,omitempty"`
	UpdatedAt           time.Time `json:"updated_at,omitempty"`
}

type LegacyAliasMapping struct {
	Alias    string              `json:"alias"`
	Dispatch string              `json:"dispatch,omitempty"`
	Targets  []LegacyAliasTarget `json:"targets,omitempty"`
}

type LegacyAliasTarget struct {
	Provider    string `json:"provider"`
	TargetModel string `json:"target_model"`
	Group       string `json:"group,omitempty"`
}

type LegacyUsageState struct {
	Weekly  LegacyUsageWindow             `json:"weekly"`
	ByAlias map[string]LegacyAliasWindows `json:"by_alias,omitempty"`
}

type LegacyAliasWindows struct {
	Weekly LegacyUsageWindow `json:"weekly"`
}

type LegacyUsageWindow struct {
	TotalUSD        float64   `json:"total_usd"`
	InputTokens     int64     `json:"input_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	CacheReadTokens int64     `json:"cache_read_tokens"`
	CallCount       int64     `json:"call_count"`
	WindowStart     time.Time `json:"window_start,omitempty"`
}

// LegacyImportOptions controls how cpa-key-policy-state.json is imported.
type LegacyImportOptions struct {
	StateFilePath              string `json:"state_file_path,omitempty"`
	RawJSON                    string `json:"raw_json,omitempty"`
	DefaultGroup               string `json:"default_group,omitempty"`
	ImportAliases              bool   `json:"import_aliases,omitempty"`
	OverwriteExisting          bool   `json:"overwrite_existing,omitempty"`
	ForceImportUnverifiedUsage bool   `json:"force_import_unverified_usage,omitempty"`
}

// LegacyImportResult summarizes the migration outcome.
type LegacyImportResult struct {
	ImportedKeys     int      `json:"imported_keys"`
	SkippedKeys      int      `json:"skipped_keys"`
	ImportedAliases  int      `json:"imported_aliases"`
	ImportedUsage    int      `json:"imported_usage,omitempty"`
	SkippedUsage     int      `json:"skipped_usage,omitempty"`
	DetectedGroup    string   `json:"detected_group,omitempty"`
	Notes            []string `json:"notes,omitempty"`
}

func legacyWindowHasSpend(win LegacyUsageWindow) bool {
	return win.TotalUSD > 0 || win.CallCount > 0 || win.InputTokens > 0 || win.OutputTokens > 0 || win.CacheReadTokens > 0
}

func legacyWindowMatchesCurrentWeek(win LegacyUsageWindow, weekStart, resetsAt int64, forceUnverified bool) bool {
	if !legacyWindowHasSpend(win) {
		return false
	}
	if win.WindowStart.IsZero() {
		return forceUnverified
	}
	ws := win.WindowStart.Unix()
	return ws >= weekStart && ws < resetsAt
}

// ImportLegacyPolicyState transactionally imports keys (preserving sha256 key hashes!),
// verified current-week usage statistics, and optional alias mappings from cpa-key-policy-state.json.
func (s *Store) ImportLegacyPolicyState(opts LegacyImportOptions) (LegacyImportResult, error) {
	var raw []byte
	var err error
	if strings.TrimSpace(opts.RawJSON) != "" {
		raw = []byte(opts.RawJSON)
	} else if strings.TrimSpace(opts.StateFilePath) != "" {
		raw, err = os.ReadFile(strings.TrimSpace(opts.StateFilePath))
		if err != nil {
			return LegacyImportResult{}, fmt.Errorf("read legacy state file: %w", err)
		}
	} else {
		return LegacyImportResult{}, fmt.Errorf("%w: provide state_file_path or raw_json", ErrInvalidInput)
	}

	var legacy LegacyPolicyState
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return LegacyImportResult{}, fmt.Errorf("%w: invalid legacy JSON: %v", ErrInvalidInput, err)
	}

	detectedGroup := strings.ToLower(strings.TrimSpace(opts.DefaultGroup))
	if detectedGroup == "" {
		groups := make(map[string]struct{})
		for _, a := range legacy.Aliases {
			for _, t := range a.Targets {
				if g := strings.ToLower(strings.TrimSpace(t.Group)); g != "" {
					groups[g] = struct{}{}
				}
			}
		}
		if len(groups) == 1 {
			for g := range groups {
				detectedGroup = g
			}
		}
	}

	var result LegacyImportResult
	err = s.commitMutation(func() (PersistedState, func(), error) {
		now := s.now()
		weekStart, resetsAt := WeekBounds(now)

		stagedTokens := make(map[string]*TokenRecord, len(s.tokens)+len(legacy.Keys))
		stagedByHash := make(map[string]*TokenRecord, len(s.tokensByHash)+len(legacy.Keys))
		for k, v := range s.tokens {
			cp := cloneToken(*v)
			stagedTokens[k] = &cp
			if cp.KeyHash != "" {
				stagedByHash[cp.KeyHash] = &cp
			}
		}
		stagedWeekly := make(map[string]*WeeklyLedgerEntry, len(s.weekly)+len(legacy.Usage))
		for k, v := range s.weekly {
			stagedWeekly[k] = cloneWeeklyEntry(v)
		}
		stagedSettings := cloneSettings(s.settings)
		stagedSeqID := s.nextSeqID
		res := LegacyImportResult{DetectedGroup: detectedGroup}
		importedRecs := make([]TokenRecord, 0, len(legacy.Keys))
		importedWeekly := make(map[string]*WeeklyLedgerEntry)
		baseWeeklyBeforeImport := make(map[string]*WeeklyLedgerEntry)

		for _, lk := range legacy.Keys {
			id := strings.TrimSpace(lk.ID)
			hash := strings.TrimSpace(lk.KeyHash)
			if id == "" || hash == "" {
				res.SkippedKeys++
				continue
			}
			prev, existsID := stagedTokens[id]
			if existsID && !opts.OverwriteExisting {
				res.SkippedKeys++
				continue
			}
			if existingByHash, ok := stagedByHash[hash]; ok && existingByHash.ID != id {
				// Enforce hash uniqueness across all token IDs even when OverwriteExisting is true.
				res.SkippedKeys++
				continue
			}

			status := TokenStatusActive
			if !lk.Enabled {
				status = TokenStatusDisabled
			}
			name := strings.TrimSpace(lk.Name)
			if name == "" {
				name = id
			}
			mult := DefaultMultiplierUnits
			if lk.WeeklyLimitUSD > 0 && stagedSettings.BaseMicroUSD > 0 {
				ratio := (USDToMicroUSD(lk.WeeklyLimitUSD) * MultiplierScale) / stagedSettings.BaseMicroUSD
				if ratio > 0 {
					mult = ratio
				}
			} else if lk.WeeklyLimitUSD == 0 {
				mult = 0
			}

			createdAt := lk.CreatedAt
			if createdAt.IsZero() {
				createdAt = now.UTC()
			}
			updatedAt := lk.UpdatedAt
			if updatedAt.IsZero() {
				updatedAt = now.UTC()
			}

			seqID := stagedSeqID
			revision := 1
			if existsID {
				seqID = prev.SeqID
				revision = prev.Revision + 1
				delete(stagedByHash, prev.KeyHash)
			} else {
				stagedSeqID++
			}

			rec := normalizeToken(TokenRecord{
				ID:                  id,
				SeqID:               seqID,
				Name:                name,
				Status:              status,
				Revision:            revision,
				KeyHash:             hash,
				PlainKey:            "",
				KeyPreview:          lk.KeyPreview,
				MultiplierUnits:     mult,
				RPM:                 lk.RPM,
				CredentialGroup:     detectedGroup,
				AllowModelsEndpoint: lk.AllowModelsEndpoint,
				CreatedAt:           createdAt,
				UpdatedAt:           updatedAt,
			})
			recCopy := rec
			stagedTokens[recCopy.ID] = &recCopy
			stagedByHash[recCopy.KeyHash] = &recCopy
			importedRecs = append(importedRecs, recCopy)
			res.ImportedKeys++

			if lu := legacy.Usage[id]; lu != nil && legacyWindowHasSpend(lu.Weekly) {
				if legacyWindowMatchesCurrentWeek(lu.Weekly, weekStart, resetsAt, opts.ForceImportUnverifiedUsage) {
					entry := &WeeklyLedgerEntry{
						WeekStart:       weekStart,
						UsedMicroUSD:    USDToMicroUSD(lu.Weekly.TotalUSD),
						Requests:        lu.Weekly.CallCount,
						InputTokens:     lu.Weekly.InputTokens,
						OutputTokens:    lu.Weekly.OutputTokens,
						CacheReadTokens: lu.Weekly.CacheReadTokens,
						ByModel:         make(map[string]*ModelUsageStats),
					}
					for mName, mw := range lu.ByAlias {
						if !legacyWindowMatchesCurrentWeek(mw.Weekly, weekStart, resetsAt, opts.ForceImportUnverifiedUsage) {
							continue
						}
						entry.ByModel[mName] = &ModelUsageStats{
							Model:           mName,
							Requests:        mw.Weekly.CallCount,
							InputTokens:     mw.Weekly.InputTokens,
							OutputTokens:    mw.Weekly.OutputTokens,
							CacheReadTokens: mw.Weekly.CacheReadTokens,
							CostMicroUSD:    USDToMicroUSD(mw.Weekly.TotalUSD),
						}
					}
					if prevW := s.weekly[recCopy.ID]; prevW != nil {
						baseWeeklyBeforeImport[recCopy.ID] = cloneWeeklyEntry(prevW)
					}
					// Monotonic merge with existing current-week ledger: importing an earlier
					// backup from the same week must NEVER reduce already-recorded spend or refund quota.
					mergedStaged := mergeMonotonicWeekly(baseWeeklyBeforeImport[recCopy.ID], entry)
					stagedWeekly[recCopy.ID] = mergedStaged
					importedWeekly[recCopy.ID] = cloneWeeklyEntry(mergedStaged)
					res.ImportedUsage++
				} else {
					res.SkippedUsage++
				}
			}
		}

		if opts.ImportAliases && len(legacy.Aliases) > 0 {
			existingAliases := make(map[string]int, len(stagedSettings.Aliases))
			for i, a := range stagedSettings.Aliases {
				existingAliases[strings.ToLower(a.Alias)] = i
			}
			for _, la := range legacy.Aliases {
				if len(la.Targets) == 0 {
					continue
				}
				isIdentity := len(la.Targets) == 1 && strings.EqualFold(la.Alias, la.Targets[0].TargetModel)
				if isIdentity {
					continue
				}
				targets := make([]AliasTarget, 0, len(la.Targets))
				for _, t := range la.Targets {
					targets = append(targets, AliasTarget{
						Provider:    t.Provider,
						TargetModel: t.TargetModel,
						Group:       t.Group,
					})
				}
				mapped := AliasMapping{
					Alias:    la.Alias,
					Dispatch: la.Dispatch,
					Targets:  targets,
				}
				key := strings.ToLower(la.Alias)
				if idx, ok := existingAliases[key]; ok {
					stagedSettings.Aliases[idx] = mapped
				} else {
					stagedSettings.Aliases = append(stagedSettings.Aliases, mapped)
					existingAliases[key] = len(stagedSettings.Aliases) - 1
				}
				res.ImportedAliases++
			}
			if res.ImportedAliases > 0 {
				stagedSettings.Revision++
			}
		}

		snapshot := buildPersistedState(
			stagedSeqID,
			stagedSettings,
			stagedTokens,
			stagedWeekly,
			s.previousWeek,
			s.buckets,
			now.UTC(),
		)
		apply := func() {
			// Merge ONLY imported deltas onto live state so concurrent RecordUsage and
			// backfillPlainKey events arriving during disk write are never overwritten.
			for _, rec := range importedRecs {
				finalRec := cloneToken(rec)
				if live, exists := s.tokens[finalRec.ID]; exists && live != nil {
					if live.KeyHash != finalRec.KeyHash {
						delete(s.tokensByHash, live.KeyHash)
					} else if live.PlainKey != "" && finalRec.PlainKey == "" {
						finalRec.PlainKey = live.PlainKey
						finalRec.KeyPreview = live.KeyPreview
					}
				}
				s.tokens[finalRec.ID] = &finalRec
				s.tokensByHash[finalRec.KeyHash] = &finalRec
			}
			nowWeekStart, _ := WeekBounds(s.now())
			for id, imp := range importedWeekly {
				// Never publish a pre-rollover week entry if the weekly boundary advanced during disk write.
				if nowWeekStart > imp.WeekStart {
					continue
				}
				live := s.weekly[id]
				if live != nil && live.WeekStart > imp.WeekStart {
					continue
				}
				merged := cloneWeeklyEntry(imp)
				if live != nil && live.WeekStart == merged.WeekStart {
					mergeConcurrentWeeklyDelta(merged, baseWeeklyBeforeImport[id], live)
					merged = mergeMonotonicWeekly(live, merged)
				}
				s.weekly[id] = merged
			}
			if res.ImportedAliases > 0 {
				s.settings.Aliases = cloneSettings(stagedSettings).Aliases
				s.settings.Revision = stagedSettings.Revision
			}
			if stagedSeqID > s.nextSeqID {
				s.nextSeqID = stagedSeqID
			}
			result = res
		}
		return snapshot, apply, nil
	})
	if err != nil {
		return LegacyImportResult{}, err
	}
	if result.ImportedKeys > 0 {
		result.Notes = append(result.Notes, "Original key hashes preserved so existing cpa_... keys keep authenticating; plaintext backfills on next request or via key rotation.")
	}
	if result.SkippedUsage > 0 {
		result.Notes = append(result.Notes, fmt.Sprintf("Skipped %d legacy weekly usage record(s) from prior or unverified week windows.", result.SkippedUsage))
	}
	return result, nil
}

// mergeMonotonicWeekly merges an imported current-week ledger into an existing
// same-week ledger without ever reducing spend, requests, tokens, daily totals, or per-model stats.
func mergeMonotonicWeekly(existing, incoming *WeeklyLedgerEntry) *WeeklyLedgerEntry {
	if incoming == nil {
		return cloneWeeklyEntry(existing)
	}
	if existing == nil || existing.WeekStart != incoming.WeekStart {
		return cloneWeeklyEntry(incoming)
	}
	maxI64 := func(a, b int64) int64 {
		if b > a {
			return b
		}
		return a
	}
	out := cloneWeeklyEntry(existing)
	out.UsedMicroUSD = maxI64(out.UsedMicroUSD, incoming.UsedMicroUSD)
	out.Requests = maxI64(out.Requests, incoming.Requests)
	out.Failed = maxI64(out.Failed, incoming.Failed)
	out.InputTokens = maxI64(out.InputTokens, incoming.InputTokens)
	out.OutputTokens = maxI64(out.OutputTokens, incoming.OutputTokens)
	out.CacheReadTokens = maxI64(out.CacheReadTokens, incoming.CacheReadTokens)
	out.CacheWriteTokens = maxI64(out.CacheWriteTokens, incoming.CacheWriteTokens)
	out.ReasoningTokens = maxI64(out.ReasoningTokens, incoming.ReasoningTokens)
	for i := 0; i < 7; i++ {
		out.DailyMicroUSD[i] = maxI64(out.DailyMicroUSD[i], incoming.DailyMicroUSD[i])
	}
	if out.ByModel == nil {
		out.ByModel = make(map[string]*ModelUsageStats)
	}
	for mName, ims := range incoming.ByModel {
		if ims == nil {
			continue
		}
		cur := out.ByModel[mName]
		if cur == nil {
			cp := *ims
			out.ByModel[mName] = &cp
			continue
		}
		cur.Requests = maxI64(cur.Requests, ims.Requests)
		cur.Failed = maxI64(cur.Failed, ims.Failed)
		cur.InputTokens = maxI64(cur.InputTokens, ims.InputTokens)
		cur.OutputTokens = maxI64(cur.OutputTokens, ims.OutputTokens)
		cur.CacheReadTokens = maxI64(cur.CacheReadTokens, ims.CacheReadTokens)
		cur.CacheWriteTokens = maxI64(cur.CacheWriteTokens, ims.CacheWriteTokens)
		cur.ReasoningTokens = maxI64(cur.ReasoningTokens, ims.ReasoningTokens)
		cur.CostMicroUSD = maxI64(cur.CostMicroUSD, ims.CostMicroUSD)
	}
	return out
}

// mergeConcurrentWeeklyDelta adds any runtime usage recorded between stage and apply
// (delta = live - base) onto the imported weekly entry so concurrent RecordUsage is never lost.
func mergeConcurrentWeeklyDelta(dst, base, live *WeeklyLedgerEntry) {
	if dst == nil || live == nil {
		return
	}
	sub := func(cur, prev int64) int64 {
		if cur > prev {
			return cur - prev
		}
		return 0
	}
	var baseUsed, baseReq, baseFail, baseIn, baseOut, baseCR, baseCW, baseReas int64
	var baseDaily [7]int64
	if base != nil && base.WeekStart == live.WeekStart {
		baseUsed = base.UsedMicroUSD
		baseReq = base.Requests
		baseFail = base.Failed
		baseIn = base.InputTokens
		baseOut = base.OutputTokens
		baseCR = base.CacheReadTokens
		baseCW = base.CacheWriteTokens
		baseReas = base.ReasoningTokens
		baseDaily = base.DailyMicroUSD
	}
	dst.UsedMicroUSD += sub(live.UsedMicroUSD, baseUsed)
	dst.Requests += sub(live.Requests, baseReq)
	dst.Failed += sub(live.Failed, baseFail)
	dst.InputTokens += sub(live.InputTokens, baseIn)
	dst.OutputTokens += sub(live.OutputTokens, baseOut)
	dst.CacheReadTokens += sub(live.CacheReadTokens, baseCR)
	dst.CacheWriteTokens += sub(live.CacheWriteTokens, baseCW)
	dst.ReasoningTokens += sub(live.ReasoningTokens, baseReas)
	for i := 0; i < 7; i++ {
		dst.DailyMicroUSD[i] += sub(live.DailyMicroUSD[i], baseDaily[i])
	}
	if dst.ByModel == nil {
		dst.ByModel = make(map[string]*ModelUsageStats)
	}
	for mName, lms := range live.ByModel {
		if lms == nil {
			continue
		}
		var bms *ModelUsageStats
		if base != nil && base.WeekStart == live.WeekStart {
			bms = base.ByModel[mName]
		}
		var bReq, bFail, bIn, bOut, bCR, bCW, bReas, bCost int64
		if bms != nil {
			bReq, bFail, bIn, bOut, bCR, bCW, bReas, bCost = bms.Requests, bms.Failed, bms.InputTokens, bms.OutputTokens, bms.CacheReadTokens, bms.CacheWriteTokens, bms.ReasoningTokens, bms.CostMicroUSD
		}
		dReq := sub(lms.Requests, bReq)
		dFail := sub(lms.Failed, bFail)
		dCost := sub(lms.CostMicroUSD, bCost)
		if dReq == 0 && dFail == 0 && dCost == 0 {
			continue
		}
		target := dst.ByModel[mName]
		if target == nil {
			target = &ModelUsageStats{Model: mName}
			dst.ByModel[mName] = target
		}
		target.Requests += dReq
		target.Failed += dFail
		target.InputTokens += sub(lms.InputTokens, bIn)
		target.OutputTokens += sub(lms.OutputTokens, bOut)
		target.CacheReadTokens += sub(lms.CacheReadTokens, bCR)
		target.CacheWriteTokens += sub(lms.CacheWriteTokens, bCW)
		target.ReasoningTokens += sub(lms.ReasoningTokens, bReas)
		target.CostMicroUSD += dCost
	}
}
