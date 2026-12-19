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
	TotalUSD        float64 `json:"total_usd"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	CallCount       int64   `json:"call_count"`
}

// LegacyImportOptions controls how cpa-key-policy-state.json is imported.
type LegacyImportOptions struct {
	StateFilePath     string `json:"state_file_path,omitempty"`
	RawJSON           string `json:"raw_json,omitempty"`
	DefaultGroup      string `json:"default_group,omitempty"`
	ImportAliases     bool   `json:"import_aliases,omitempty"`
	OverwriteExisting bool   `json:"overwrite_existing,omitempty"`
}

// LegacyImportResult summarizes the migration outcome.
type LegacyImportResult struct {
	ImportedKeys    int      `json:"imported_keys"`
	SkippedKeys     int      `json:"skipped_keys"`
	ImportedAliases int      `json:"imported_aliases"`
	DetectedGroup   string   `json:"detected_group,omitempty"`
	Notes           []string `json:"notes,omitempty"`
}

// ImportLegacyPolicyState imports keys (preserving sha256 key hashes!), weekly token counts,
// and optional alias mappings from cpa-key-policy-state.json.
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

	// Infer common credential group if all legacy aliases targeted a single group (e.g. "pro").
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

	now := s.now()
	weekStart, _ := WeekBounds(now)
	result := LegacyImportResult{DetectedGroup: detectedGroup}

	s.mu.Lock()
	for _, lk := range legacy.Keys {
		id := strings.TrimSpace(lk.ID)
		hash := strings.TrimSpace(lk.KeyHash)
		if id == "" || hash == "" {
			result.SkippedKeys++
			continue
		}
		if existing, ok := s.tokens[id]; ok && !opts.OverwriteExisting {
			result.SkippedKeys++
			_ = existing
			continue
		}
		if existingByHash, ok := s.tokensByHash[hash]; ok && existingByHash.ID != id && !opts.OverwriteExisting {
			result.SkippedKeys++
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
		if lk.WeeklyLimitUSD > 0 && s.settings.BaseMicroUSD > 0 {
			ratio := (USDToMicroUSD(lk.WeeklyLimitUSD) * MultiplierScale) / s.settings.BaseMicroUSD
			if ratio > 0 {
				mult = ratio
			}
		} else if lk.WeeklyLimitUSD == 0 {
			// Legacy key had no weekly USD cap -> keep unlimited (0x) so existing users aren't suddenly blocked.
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

		seqID := s.nextSeqID
		if prev, exists := s.tokens[id]; exists {
			seqID = prev.SeqID
			delete(s.tokensByHash, prev.KeyHash)
		} else {
			s.nextSeqID++
		}

		rec := normalizeToken(TokenRecord{
			ID:                  id,
			SeqID:               seqID,
			Name:                name,
			Status:              status,
			Revision:            1,
			KeyHash:             hash,
			PlainKey:            "", // Legacy file only stored hash; auth works immediately, copy works after rotate.
			KeyPreview:          lk.KeyPreview,
			MultiplierUnits:     mult,
			RPM:                 lk.RPM,
			CredentialGroup:     detectedGroup,
			AllowModelsEndpoint: lk.AllowModelsEndpoint,
			CreatedAt:           createdAt,
			UpdatedAt:           updatedAt,
		})
		s.tokens[rec.ID] = &rec
		s.tokensByHash[rec.KeyHash] = &rec
		result.ImportedKeys++

		// Carry over weekly request/token statistics if present.
		if lu := legacy.Usage[id]; lu != nil {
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
				entry.ByModel[mName] = &ModelUsageStats{
					Model:           mName,
					Requests:        mw.Weekly.CallCount,
					InputTokens:     mw.Weekly.InputTokens,
					OutputTokens:    mw.Weekly.OutputTokens,
					CacheReadTokens: mw.Weekly.CacheReadTokens,
					CostMicroUSD:    USDToMicroUSD(mw.Weekly.TotalUSD),
				}
			}
			s.weekly[rec.ID] = entry
		}
	}

	if opts.ImportAliases && len(legacy.Aliases) > 0 {
		existingAliases := make(map[string]int, len(s.settings.Aliases))
		for i, a := range s.settings.Aliases {
			existingAliases[strings.ToLower(a.Alias)] = i
		}
		for _, la := range legacy.Aliases {
			// Skip identity aliases where alias == target_model and only 1 target unless explicitly needed.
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
				s.settings.Aliases[idx] = mapped
			} else {
				s.settings.Aliases = append(s.settings.Aliases, mapped)
				existingAliases[key] = len(s.settings.Aliases) - 1
			}
			result.ImportedAliases++
		}
		s.settings.Revision++
	}
	s.mu.Unlock()

	if err := s.PersistNow(); err != nil {
		return LegacyImportResult{}, err
	}
	if result.ImportedKeys > 0 {
		result.Notes = append(result.Notes, "Original key hashes preserved so existing cpa_... keys keep authenticating; plaintext backfills on next request or via key rotation.")
	}
	return result, nil
}
