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
	ImportedKeys         int      `json:"imported_keys"`
	SkippedKeys          int      `json:"skipped_keys"`
	ImportedAliases      int      `json:"imported_aliases"`
	ImportedUsage        int      `json:"imported_usage,omitempty"`
	SkippedUsage         int      `json:"skipped_usage,omitempty"`
	SkippedWindowUsage   int      `json:"skipped_window_usage,omitempty"`
	SkippedConflictUsage int      `json:"skipped_conflict_usage,omitempty"`
	DetectedGroup        string   `json:"detected_group,omitempty"`
	Notes                []string `json:"notes,omitempty"`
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
// source-attributed current-week legacy baselines, and optional alias mappings from cpa-key-policy-state.json.
// Runtime spend recorded by cpa-kaname lives in WeeklyLedgerEntry.Runtime and is NEVER overwritten;
// total weekly spend and per-model breakdowns are always derived as Runtime + LegacyBaseline.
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
	var conflictUsageCount int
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
		importedLegacyBaselines := make(map[string]*WeeklySourceLedger)
		conflicts := 0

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
			plainKey := ""
			keyPreview := lk.KeyPreview
			credGroup := detectedGroup
			var allowedModels, blockedModels, allowedAccounts, blockedAccounts []string
			if existsID {
				seqID = prev.SeqID
				revision = prev.Revision + 1
				delete(stagedByHash, prev.KeyHash)
				// Preserve already-known plaintext in the persisted snapshot when hash is unchanged.
				if prev.KeyHash == hash && prev.PlainKey != "" {
					plainKey = prev.PlainKey
					keyPreview = prev.KeyPreview
				}
				// Preserve cpa-kaname scope restrictions absent from the legacy schema so
				// overwrite/backfill imports NEVER widen a token's allowed models/accounts/group.
				allowedModels = cloneStrings(prev.AllowedModels)
				blockedModels = cloneStrings(prev.BlockedModels)
				allowedAccounts = cloneStrings(prev.AllowedAccounts)
				blockedAccounts = cloneStrings(prev.BlockedAccounts)
				if prev.CredentialGroup != "" {
					credGroup = prev.CredentialGroup
				}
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
				PlainKey:            plainKey,
				KeyPreview:          keyPreview,
				MultiplierUnits:     mult,
				RPM:                 lk.RPM,
				CredentialGroup:     credGroup,
				AllowedModels:       allowedModels,
				BlockedModels:       blockedModels,
				AllowedAccounts:     allowedAccounts,
				BlockedAccounts:     blockedAccounts,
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
					incomingBaseline := buildLegacyWeeklySource(lu, weekStart, resetsAt, opts.ForceImportUnverifiedUsage)
					curEntry := stagedWeekly[recCopy.ID]
					if curEntry == nil || curEntry.WeekStart != weekStart {
						curEntry = &WeeklyLedgerEntry{
							WeekStart: weekStart,
							ByModel:   make(map[string]*ModelUsageStats),
							Runtime:   &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
						}
					} else {
						curEntry = cloneWeeklyEntry(curEntry)
						ensureWeeklyRuntime(curEntry)
					}

					nextBaseline, action := reconcileLegacyBaseline(curEntry, incomingBaseline)
					switch action {
					case legacyBaselineApplied:
						curEntry.LegacyBaseline = nextBaseline
						syncWeeklyTotals(curEntry)
						stagedWeekly[recCopy.ID] = curEntry
						importedLegacyBaselines[recCopy.ID] = cloneWeeklySource(nextBaseline)
						res.ImportedUsage++
					case legacyBaselineUnchanged:
						res.ImportedUsage++
					case legacyBaselineConflict:
						conflicts++
						res.SkippedConflictUsage++
						res.SkippedUsage++
					}
				} else {
					res.SkippedWindowUsage++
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

		stagedPrevWeek := s.previousWeek
		if len(importedLegacyBaselines) > 0 {
			// Archive pre-import previous-week entries BEFORE they are replaced by current-week entries.
			stagedPrevWeek = archivePreviousWeek(weekStart, s.previousWeek, stagedTokens, s.weekly)
		}
		snapshot := buildPersistedState(
			stagedSeqID,
			stagedSettings,
			stagedTokens,
			stagedWeekly,
			stagedPrevWeek,
			s.buckets,
			now.UTC(),
		)
		apply := func() {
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
			if len(importedLegacyBaselines) > 0 && nowWeekStart == weekStart {
				// Archive any live previous-week entries BEFORE replacing them with current-week entries.
				s.previousWeek = archivePreviousWeek(weekStart, s.previousWeek, s.tokens, s.weekly)
			}
			for id, baseline := range importedLegacyBaselines {
				// Never publish a pre-rollover baseline if the weekly boundary advanced during disk write.
				if nowWeekStart > weekStart {
					continue
				}
				live := s.weekly[id]
				if live != nil && live.WeekStart > weekStart {
					continue
				}
				if live == nil || live.WeekStart != weekStart {
					live = &WeeklyLedgerEntry{
						WeekStart: weekStart,
						ByModel:   make(map[string]*ModelUsageStats),
						Runtime:   &WeeklySourceLedger{ByModel: make(map[string]*ModelUsageStats)},
					}
					s.weekly[id] = live
				}
				ensureWeeklyRuntime(live)
				live.LegacyBaseline = cloneWeeklySource(baseline)
				syncWeeklyTotals(live)
			}
			if res.ImportedAliases > 0 {
				s.settings.Aliases = cloneSettings(stagedSettings).Aliases
				s.settings.Revision = stagedSettings.Revision
			}
			if stagedSeqID > s.nextSeqID {
				s.nextSeqID = stagedSeqID
			}
			conflictUsageCount = conflicts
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
	if result.SkippedWindowUsage > 0 {
		result.Notes = append(result.Notes, fmt.Sprintf("Skipped %d legacy weekly usage record(s) from prior or unverified week windows.", result.SkippedWindowUsage))
	}
	if result.SkippedConflictUsage > 0 || conflictUsageCount > 0 {
		result.Notes = append(result.Notes, fmt.Sprintf("Skipped %d legacy weekly usage record(s) due to pre-upgrade unknown-provenance spend or conflicting legacy baselines.", result.SkippedConflictUsage))
	}
	return result, nil
}
