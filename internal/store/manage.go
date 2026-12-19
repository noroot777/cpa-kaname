package store

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// CreateTokenInput defines parameters for creating a new downstream token.
type CreateTokenInput struct {
	ID                  string   `json:"id,omitempty"`
	Name                string   `json:"name"`
	Key                 string   `json:"key,omitempty"`
	MultiplierUnits     *int64   `json:"multiplier_units,omitempty"`
	RPM                 int      `json:"rpm,omitempty"`
	CredentialGroup     string   `json:"credential_group,omitempty"`
	AllowedModels       []string `json:"allowed_models,omitempty"`
	BlockedModels       []string `json:"blocked_models,omitempty"`
	AllowedAccounts     []string `json:"allowed_accounts,omitempty"`
	BlockedAccounts     []string `json:"blocked_accounts,omitempty"`
	AllowModelsEndpoint *bool    `json:"allow_models_endpoint,omitempty"`
}

// UpdateTokenInput defines mutable fields for updating an existing token.
type UpdateTokenInput struct {
	ID                  string       `json:"id"`
	ExpectedRevision    *int         `json:"expected_revision,omitempty"`
	Name                *string      `json:"name,omitempty"`
	Status              *TokenStatus `json:"status,omitempty"`
	MultiplierUnits     *int64       `json:"multiplier_units,omitempty"`
	RPM                 *int         `json:"rpm,omitempty"`
	CredentialGroup     *string      `json:"credential_group,omitempty"`
	AllowedModels       *[]string    `json:"allowed_models,omitempty"`
	BlockedModels       *[]string    `json:"blocked_models,omitempty"`
	AllowedAccounts     *[]string    `json:"allowed_accounts,omitempty"`
	BlockedAccounts     *[]string    `json:"blocked_accounts,omitempty"`
	AllowModelsEndpoint *bool        `json:"allow_models_endpoint,omitempty"`
}

func (s *Store) Enabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled
}

func (s *Store) GlobalWeightedRoundRobin() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings.GlobalWeightedRoundRobin
}

func (s *Store) Settings() BillingSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSettings(s.settings)
}

// UpdateSettings updates global quota base, scheduling flags, model prices, and aliases.
// Persists to disk before publishing into memory.
func (s *Store) UpdateSettings(next BillingSettings, expectedRevision *int) (BillingSettings, error) {
	if next.BaseMicroUSD <= 0 {
		return BillingSettings{}, fmt.Errorf("%w: base_micro_usd must be positive", ErrInvalidInput)
	}
	for i := range next.Models {
		next.Models[i].Model = strings.TrimSpace(next.Models[i].Model)
		if next.Models[i].Model == "" {
			return BillingSettings{}, fmt.Errorf("%w: model price entry %d missing model id", ErrInvalidInput, i+1)
		}
		if next.Models[i].BillingMode == "" {
			next.Models[i].BillingMode = "tokens"
		}
		if next.Models[i].InputPerMillion < 0 || next.Models[i].OutputPerMillion < 0 ||
			next.Models[i].CacheReadPerMillion < 0 || next.Models[i].CacheWritePerMillion < 0 ||
			next.Models[i].PerCallUSD < 0 {
			return BillingSettings{}, fmt.Errorf("%w: negative price on model %q", ErrInvalidInput, next.Models[i].Model)
		}
	}

	var saved BillingSettings
	err := s.commitMutation(func() (PersistedState, func(), error) {
		if expectedRevision != nil && *expectedRevision != s.settings.Revision {
			return PersistedState{}, nil, ErrRevisionConflict
		}
		candidate := cloneSettings(next)
		candidate.Revision = s.settings.Revision + 1
		if strings.TrimSpace(candidate.Timezone) == "" {
			candidate.Timezone = DefaultTimezone
		}
		candidate.DefaultCredentialGroup = strings.ToLower(strings.TrimSpace(candidate.DefaultCredentialGroup))

		snapshot := buildPersistedState(
			s.nextSeqID,
			candidate,
			s.tokens,
			s.weekly,
			s.previousWeek,
			s.buckets,
			s.now().UTC(),
		)
		apply := func() {
			s.settings = cloneSettings(candidate)
			saved = cloneSettings(s.settings)
		}
		return snapshot, apply, nil
	})
	if err != nil {
		return BillingSettings{}, err
	}
	return saved, nil
}

// CreateToken creates a new managed key with sensible defaults (1x weekly quota, all models allowed).
func (s *Store) CreateToken(in CreateTokenInput) (QuotaView, string, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return QuotaView{}, "", fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	plain := strings.TrimSpace(in.Key)
	var err error
	if plain == "" {
		plain, err = GenerateKey()
		if err != nil {
			return QuotaView{}, "", err
		}
	}
	hash, err := HashKey(plain)
	if err != nil {
		return QuotaView{}, "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id, err = GenerateTokenID()
		if err != nil {
			return QuotaView{}, "", err
		}
	}
	mult := DefaultMultiplierUnits
	if in.MultiplierUnits != nil {
		if *in.MultiplierUnits < 0 || *in.MultiplierUnits > 1000*MultiplierScale {
			return QuotaView{}, "", fmt.Errorf("%w: multiplier_units out of range", ErrInvalidInput)
		}
		mult = *in.MultiplierUnits
	}
	if in.RPM < 0 {
		return QuotaView{}, "", fmt.Errorf("%w: rpm cannot be negative", ErrInvalidInput)
	}
	allowModelsEP := true
	if in.AllowModelsEndpoint != nil {
		allowModelsEP = *in.AllowModelsEndpoint
	}

	var view QuotaView
	err = s.commitMutation(func() (PersistedState, func(), error) {
		if _, exists := s.tokens[id]; exists {
			return PersistedState{}, nil, fmt.Errorf("%w: token id %q already exists", ErrInvalidInput, id)
		}
		if _, exists := s.tokensByHash[hash]; exists {
			return PersistedState{}, nil, ErrDuplicateKey
		}

		group := strings.ToLower(strings.TrimSpace(in.CredentialGroup))
		if group == "" {
			group = s.settings.DefaultCredentialGroup
		}

		now := s.now()
		rec := normalizeToken(TokenRecord{
			ID:                  id,
			SeqID:               s.nextSeqID,
			Name:                name,
			Status:              TokenStatusActive,
			Revision:            1,
			KeyHash:             hash,
			PlainKey:            plain,
			KeyPreview:          PreviewKey(plain),
			MultiplierUnits:     mult,
			RPM:                 in.RPM,
			CredentialGroup:     group,
			AllowedModels:       in.AllowedModels,
			BlockedModels:       in.BlockedModels,
			AllowedAccounts:     in.AllowedAccounts,
			BlockedAccounts:     in.BlockedAccounts,
			AllowModelsEndpoint: allowModelsEP,
			CreatedAt:           now.UTC(),
			UpdatedAt:           now.UTC(),
		})

		stagedTokens := make(map[string]*TokenRecord, len(s.tokens)+1)
		for k, v := range s.tokens {
			stagedTokens[k] = v
		}
		recCopy := rec
		stagedTokens[rec.ID] = &recCopy

		snapshot := buildPersistedState(
			s.nextSeqID+1,
			s.settings,
			stagedTokens,
			s.weekly,
			s.previousWeek,
			s.buckets,
			now.UTC(),
		)
		apply := func() {
			finalRec := rec
			s.nextSeqID++
			s.tokens[finalRec.ID] = &finalRec
			s.tokensByHash[finalRec.KeyHash] = &finalRec
			view = s.buildQuotaViewLocked(&finalRec, s.now())
		}
		return snapshot, apply, nil
	})
	if err != nil {
		return QuotaView{}, "", err
	}
	return view, plain, nil
}

// UpdateToken applies partial edits with optional optimistic revision guard.
// Quota changes take effect immediately once persisted without zeroing used spend.
func (s *Store) UpdateToken(in UpdateTokenInput) (QuotaView, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return QuotaView{}, fmt.Errorf("%w: id is required", ErrInvalidInput)
	}

	var view QuotaView
	err := s.commitMutation(func() (PersistedState, func(), error) {
		rec, ok := s.tokens[id]
		if !ok {
			return PersistedState{}, nil, ErrNotFound
		}
		if in.ExpectedRevision != nil && *in.ExpectedRevision != rec.Revision {
			return PersistedState{}, nil, ErrRevisionConflict
		}

		next := cloneToken(*rec)
		if in.Name != nil {
			trimmed := strings.TrimSpace(*in.Name)
			if trimmed == "" {
				return PersistedState{}, nil, fmt.Errorf("%w: name cannot be empty", ErrInvalidInput)
			}
			next.Name = trimmed
		}
		if in.Status != nil {
			if *in.Status != TokenStatusActive && *in.Status != TokenStatusDisabled {
				return PersistedState{}, nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, *in.Status)
			}
			next.Status = *in.Status
		}
		if in.MultiplierUnits != nil {
			if *in.MultiplierUnits < 0 || *in.MultiplierUnits > 1000*MultiplierScale {
				return PersistedState{}, nil, fmt.Errorf("%w: multiplier_units out of range", ErrInvalidInput)
			}
			next.MultiplierUnits = *in.MultiplierUnits
		}
		if in.RPM != nil {
			if *in.RPM < 0 {
				return PersistedState{}, nil, fmt.Errorf("%w: rpm cannot be negative", ErrInvalidInput)
			}
			next.RPM = *in.RPM
		}
		if in.CredentialGroup != nil {
			next.CredentialGroup = strings.ToLower(strings.TrimSpace(*in.CredentialGroup))
		}
		if in.AllowedModels != nil {
			next.AllowedModels = NormalizeStringList(*in.AllowedModels)
		}
		if in.BlockedModels != nil {
			next.BlockedModels = NormalizeStringList(*in.BlockedModels)
		}
		if in.AllowedAccounts != nil {
			next.AllowedAccounts = NormalizeStringList(*in.AllowedAccounts)
		}
		if in.BlockedAccounts != nil {
			next.BlockedAccounts = NormalizeStringList(*in.BlockedAccounts)
		}
		if in.AllowModelsEndpoint != nil {
			next.AllowModelsEndpoint = *in.AllowModelsEndpoint
		}

		now := s.now()
		next.Revision = rec.Revision + 1
		next.UpdatedAt = now.UTC()

		stagedTokens := make(map[string]*TokenRecord, len(s.tokens))
		for k, v := range s.tokens {
			stagedTokens[k] = v
		}
		nextCopy := next
		stagedTokens[id] = &nextCopy

		snapshot := buildPersistedState(
			s.nextSeqID,
			s.settings,
			stagedTokens,
			s.weekly,
			s.previousWeek,
			s.buckets,
			now.UTC(),
		)
		apply := func() {
			// Preserve any PlainKey/KeyPreview backfilled concurrently by Authenticate during disk write.
			finalRec := next
			if live := s.tokens[id]; live != nil && live.KeyHash == finalRec.KeyHash && live.PlainKey != "" && finalRec.PlainKey == "" {
				finalRec.PlainKey = live.PlainKey
				finalRec.KeyPreview = live.KeyPreview
			}
			s.tokens[id] = &finalRec
			if finalRec.KeyHash != "" {
				s.tokensByHash[finalRec.KeyHash] = &finalRec
			}
			view = s.buildQuotaViewLocked(&finalRec, s.now())
		}
		return snapshot, apply, nil
	})
	if err != nil {
		return QuotaView{}, err
	}
	return view, nil
}

// RotateToken replaces a token's secret key with a newly generated copyable cpa_ key.
func (s *Store) RotateToken(id string) (QuotaView, string, error) {
	id = strings.TrimSpace(id)
	plain, err := GenerateKey()
	if err != nil {
		return QuotaView{}, "", err
	}
	hash, err := HashKey(plain)
	if err != nil {
		return QuotaView{}, "", err
	}

	var view QuotaView
	err = s.commitMutation(func() (PersistedState, func(), error) {
		rec, ok := s.tokens[id]
		if !ok {
			return PersistedState{}, nil, ErrNotFound
		}
		oldHash := rec.KeyHash
		now := s.now()
		next := cloneToken(*rec)
		next.KeyHash = hash
		next.PlainKey = plain
		next.KeyPreview = PreviewKey(plain)
		next.Revision++
		next.UpdatedAt = now.UTC()

		stagedTokens := make(map[string]*TokenRecord, len(s.tokens))
		for k, v := range s.tokens {
			stagedTokens[k] = v
		}
		nextCopy := next
		stagedTokens[id] = &nextCopy

		snapshot := buildPersistedState(
			s.nextSeqID,
			s.settings,
			stagedTokens,
			s.weekly,
			s.previousWeek,
			s.buckets,
			now.UTC(),
		)
		apply := func() {
			delete(s.tokensByHash, oldHash)
			finalRec := next
			s.tokens[id] = &finalRec
			s.tokensByHash[hash] = &finalRec
			view = s.buildQuotaViewLocked(&finalRec, s.now())
		}
		return snapshot, apply, nil
	})
	if err != nil {
		return QuotaView{}, "", err
	}
	return view, plain, nil
}

// DeleteToken removes a token and cleans up its weekly/bucket records atomically.
func (s *Store) DeleteToken(id string) error {
	id = strings.TrimSpace(id)
	err := s.commitMutation(func() (PersistedState, func(), error) {
		rec, ok := s.tokens[id]
		if !ok {
			return PersistedState{}, nil, ErrNotFound
		}
		oldHash := rec.KeyHash

		stagedTokens := make(map[string]*TokenRecord, len(s.tokens))
		for k, v := range s.tokens {
			if k != id {
				stagedTokens[k] = v
			}
		}
		stagedWeekly := make(map[string]*WeeklyLedgerEntry, len(s.weekly))
		for k, v := range s.weekly {
			if k != id {
				stagedWeekly[k] = v
			}
		}
		stagedBuckets := make(map[string][]*TimeBucket, len(s.buckets))
		for k, v := range s.buckets {
			if k != id {
				stagedBuckets[k] = v
			}
		}

		var stagedPrevWeek *WeeklyHistory
		if s.previousWeek != nil {
			stagedPrevWeek = cloneWeeklyHistory(s.previousWeek)
			if len(stagedPrevWeek.LegacyWeekly) > 0 {
				kept := stagedPrevWeek.LegacyWeekly[:0]
				for _, item := range stagedPrevWeek.LegacyWeekly {
					if item.TokenID != id {
						kept = append(kept, item)
					}
				}
				stagedPrevWeek.LegacyWeekly = kept
			}
		}

		snapshot := buildPersistedState(
			s.nextSeqID,
			s.settings,
			stagedTokens,
			stagedWeekly,
			stagedPrevWeek,
			stagedBuckets,
			s.now().UTC(),
		)
		apply := func() {
			delete(s.tokensByHash, oldHash)
			delete(s.tokens, id)
			delete(s.weekly, id)
			delete(s.buckets, id)
			if s.previousWeek != nil && len(s.previousWeek.LegacyWeekly) > 0 {
				kept := s.previousWeek.LegacyWeekly[:0]
				for _, item := range s.previousWeek.LegacyWeekly {
					if item.TokenID != id {
						kept = append(kept, item)
					}
				}
				s.previousWeek.LegacyWeekly = kept
			}
		}
		return snapshot, apply, nil
	})
	if err != nil {
		return err
	}
	s.limiter.Reset(id)
	return nil
}

// ResetRPM clears a token's in-memory RPM sliding window.
func (s *Store) ResetRPM(id string) error {
	id = strings.TrimSpace(id)
	s.mu.RLock()
	_, ok := s.tokens[id]
	s.mu.RUnlock()
	if !ok {
		return ErrNotFound
	}
	s.limiter.Reset(id)
	return nil
}

// ListQuotas returns all tokens with up-to-date weekly quota & usage figures.
func (s *Store) ListQuotas() ([]QuotaView, BillingSettings) {
	now := s.now()
	s.mu.RLock()
	defer s.mu.RUnlock()

	views := make([]QuotaView, 0, len(s.tokens))
	for _, tok := range s.tokens {
		views = append(views, s.buildQuotaViewLocked(tok, now))
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].SeqID != views[j].SeqID {
			return views[i].SeqID < views[j].SeqID
		}
		return views[i].TokenID < views[j].TokenID
	})
	return views, cloneSettings(s.settings)
}

// TokenDetail returns quota info plus per-model weekly cost breakdown for one token.
func (s *Store) TokenDetail(id string) (TokenDetailView, error) {
	now := s.now()
	s.mu.RLock()
	defer s.mu.RUnlock()

	tok, ok := s.tokens[strings.TrimSpace(id)]
	if !ok {
		return TokenDetailView{}, ErrNotFound
	}
	return s.buildTokenDetailLocked(tok, now), nil
}

// PersonalDetailBySecret authenticates a downstream key and returns its TokenDetailView.
func (s *Store) PersonalDetailBySecret(secret string) (TokenDetailView, string, error) {
	hash, err := HashKey(secret)
	if err != nil {
		return TokenDetailView{}, "", ErrNotFound
	}
	now := s.now()
	s.mu.RLock()
	defer s.mu.RUnlock()

	tok, ok := s.tokensByHash[hash]
	if !ok {
		return TokenDetailView{}, "", ErrNotFound
	}
	detail := s.buildTokenDetailLocked(tok, now)
	detail.Quota.PlainKey = ""
	return detail, tok.ID, nil
}

func (s *Store) buildTokenDetailLocked(tok *TokenRecord, now time.Time) TokenDetailView {
	q := s.buildQuotaViewLocked(tok, now)
	weekStart, _ := WeekBounds(now)
	models := make([]ModelUsageStats, 0)
	if entry := s.weekly[tok.ID]; entry != nil && entry.WeekStart == weekStart {
		for _, ms := range entry.ByModel {
			if ms != nil {
				models = append(models, *ms)
			}
		}
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].CostMicroUSD != models[j].CostMicroUSD {
			return models[i].CostMicroUSD > models[j].CostMicroUSD
		}
		return models[i].Requests > models[j].Requests
	})
	return TokenDetailView{
		Quota:      q,
		ModelCosts: models,
	}
}

func (s *Store) buildQuotaViewLocked(tok *TokenRecord, now time.Time) QuotaView {
	weekStart, resetsAt := WeekBounds(now)
	var used, reqs, failed, inTok, outTok, cacheRead, cacheWrite int64
	if entry := s.weekly[tok.ID]; entry != nil && entry.WeekStart == weekStart {
		used = entry.UsedMicroUSD
		reqs = entry.Requests
		failed = entry.Failed
		inTok = entry.InputTokens
		outTok = entry.OutputTokens
		cacheRead = entry.CacheReadTokens
		cacheWrite = entry.CacheWriteTokens
	}

	limit := ComputeWeeklyLimitMicroUSD(s.settings.BaseMicroUSD, tok.MultiplierUnits)
	var remaining *int64
	var overage int64
	if limit != nil {
		rem := *limit - used
		if rem < 0 {
			overage = -rem
			rem = 0
		}
		remaining = &rem
	}

	return QuotaView{
		TokenID:             tok.ID,
		SeqID:               tok.SeqID,
		Name:                tok.Name,
		Status:              tok.Status,
		Revision:            tok.Revision,
		KeyPreview:          tok.KeyPreview,
		PlainKey:            tok.PlainKey,
		Copyable:            tok.PlainKey != "",
		MultiplierUnits:     tok.MultiplierUnits,
		BaseMicroUSD:        s.settings.BaseMicroUSD,
		LimitMicroUSD:       limit,
		UsedMicroUSD:        used,
		RemainingMicroUSD:   remaining,
		OverageMicroUSD:     overage,
		WeeklyRequests:      reqs,
		WeeklyFailed:        failed,
		WeeklyTokens:        inTok + outTok + cacheRead + cacheWrite,
		WeeklyInputTokens:   inTok,
		WeeklyOutputTokens:  outTok,
		WeeklyCacheRead:     cacheRead,
		WeeklyCacheWrite:    cacheWrite,
		WeekStart:           weekStart,
		ResetsAt:            resetsAt,
		RPM:                 tok.RPM,
		CredentialGroup:     tok.CredentialGroup,
		AllowedModels:       cloneStrings(tok.AllowedModels),
		BlockedModels:       cloneStrings(tok.BlockedModels),
		AllowedAccounts:     cloneStrings(tok.AllowedAccounts),
		BlockedAccounts:     cloneStrings(tok.BlockedAccounts),
		AllowModelsEndpoint: tok.AllowModelsEndpoint,
		CreatedAt:           tok.CreatedAt,
		UpdatedAt:           tok.UpdatedAt,
	}
}

// StatusSummary returns runtime plugin metadata for health/status checks.
func (s *Store) StatusSummary() map[string]any {
	now := s.now()
	weekStart, resetsAt := WeekBounds(now)
	s.mu.RLock()
	defer s.mu.RUnlock()

	active := 0
	exhausted := 0
	nearLimit := 0
	var totalUsedMicroUSD int64
	var currentDaily [7]int64
	for _, tok := range s.tokens {
		if tok.Status == TokenStatusActive {
			active++
		}
		q := s.buildQuotaViewLocked(tok, now)
		totalUsedMicroUSD += q.UsedMicroUSD
		if tok.Status == TokenStatusActive && q.LimitMicroUSD != nil && *q.LimitMicroUSD > 0 {
			if q.RemainingMicroUSD != nil && *q.RemainingMicroUSD == 0 {
				exhausted++
			} else if float64(q.UsedMicroUSD)/float64(*q.LimitMicroUSD) >= 0.8 {
				nearLimit++
			}
		}
		if entry := s.weekly[tok.ID]; entry != nil && entry.WeekStart == weekStart {
			for i := 0; i < 7; i++ {
				currentDaily[i] += entry.DailyMicroUSD[i]
			}
		}
	}
	var prevDaily [7]int64
	if s.previousWeek != nil && s.previousWeek.WeekStart == weekStart-7*24*3600 {
		prevDaily = s.previousWeek.DailyMicroUSD
	}

	return map[string]any{
		"enabled":                  s.enabled,
		"state_file":               s.statePath,
		"total_tokens":             len(s.tokens),
		"active_tokens":            active,
		"exhausted_tokens":         exhausted,
		"near_limit_tokens":        nearLimit,
		"base_micro_usd":           s.settings.BaseMicroUSD,
		"week_start":               weekStart,
		"resets_at":                resetsAt,
		"now":                      now.Unix(),
		"weekly_used_micro_usd":    totalUsedMicroUSD,
		"current_daily_micro_usd":  currentDaily,
		"previous_daily_micro_usd": prevDaily,
	}
}
