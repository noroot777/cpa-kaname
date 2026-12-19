package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	ErrNotFound         = errors.New("token not found")
	ErrRevisionConflict = errors.New("revision conflict: record was modified concurrently, please refresh")
	ErrDuplicateKey     = errors.New("API key already exists")
	ErrInvalidInput     = errors.New("invalid input")
)

const (
	stateVersion       = 1
	usageFlushInterval = 15 * time.Second
)

// AuthDecision captures the outcome of authenticating a downstream client request.
type AuthDecision struct {
	Known            bool
	Allowed          bool
	TokenID          string
	TokenName        string
	Principal        string
	RequestedModel   string
	ResolvedProvider string
	ResolvedModel    string
	CredentialGroup  string
	AllowedAccounts  []string
	BlockedAccounts  []string
	ModelList        bool
	RateLimited      bool
	QuotaExceeded    bool
	Reason           string
}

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

// Store is the thread-safe source of truth for keys, quotas, pricing, and usage buckets.
type Store struct {
	mu           sync.RWMutex
	persistMu    sync.Mutex
	now          func() time.Time
	enabled      bool
	statePath    string
	nextSeqID    int
	settings     BillingSettings
	tokens       map[string]*TokenRecord
	tokensByHash map[string]*TokenRecord
	weekly       map[string]*WeeklyLedgerEntry
	previousWeek *WeeklyHistory
	buckets      map[string][]*TimeBucket
	limiter      *RateLimiter
	rrCounters   map[string]int

	dirty     bool
	flusherMu sync.Mutex
	stopCh    chan struct{}
	doneCh    chan struct{}
}

func NewStore() *Store {
	nowFn := time.Now
	return &Store{
		now:          nowFn,
		enabled:      true,
		nextSeqID:    1,
		settings:     defaultSettings(),
		tokens:       make(map[string]*TokenRecord),
		tokensByHash: make(map[string]*TokenRecord),
		weekly:       make(map[string]*WeeklyLedgerEntry),
		buckets:      make(map[string][]*TimeBucket),
		limiter:      NewRateLimiter(nowFn),
		rrCounters:   make(map[string]int),
	}
}

func defaultSettings() BillingSettings {
	return BillingSettings{
		Revision:                 1,
		BaseMicroUSD:             DefaultBaseMicroUSD,
		Timezone:                 DefaultTimezone,
		GlobalWeightedRoundRobin: true,
		Models:                   DefaultModelPrices(),
	}
}

// SetClock injects a deterministic clock for tests.
func (s *Store) SetClock(now func() time.Time) {
	if now == nil {
		return
	}
	s.mu.Lock()
	s.now = now
	s.limiter = NewRateLimiter(now)
	s.mu.Unlock()
}

// DecodePluginConfig decodes YAML config from CPA.
func DecodePluginConfig(raw []byte) (PluginConfig, error) {
	cfg := DefaultPluginConfig()
	if len(strings.TrimSpace(string(raw))) == 0 {
		return cfg, nil
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return PluginConfig{}, fmt.Errorf("decode plugin config: %w", err)
	}
	if strings.TrimSpace(cfg.StateFile) == "" {
		cfg.StateFile = DefaultPluginConfig().StateFile
	}
	return cfg, nil
}

// Configure initializes or reconfigures the store from plugin config and persisted JSON state.
func (s *Store) Configure(cfg PluginConfig) error {
	s.StopFlusher()

	statePath := strings.TrimSpace(cfg.StateFile)
	if statePath == "" {
		statePath = DefaultPluginConfig().StateFile
	}
	if !filepath.IsAbs(statePath) {
		abs, err := filepath.Abs(statePath)
		if err == nil {
			statePath = abs
		}
	}

	var loaded *PersistedState
	if raw, err := os.ReadFile(statePath); err == nil {
		var st PersistedState
		if err := json.Unmarshal(raw, &st); err != nil {
			return fmt.Errorf("parse state file %s: %w", statePath, err)
		}
		loaded = &st
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read state file %s: %w", statePath, err)
	}

	s.mu.Lock()
	s.enabled = cfg.Enabled
	s.statePath = statePath
	s.tokens = make(map[string]*TokenRecord)
	s.tokensByHash = make(map[string]*TokenRecord)
	s.weekly = make(map[string]*WeeklyLedgerEntry)
	s.buckets = make(map[string][]*TimeBucket)
	s.rrCounters = make(map[string]int)
	s.previousWeek = nil

	if loaded != nil {
		s.settings = normalizeSettings(loaded.Settings)
		s.nextSeqID = loaded.NextSeqID
		for i := range loaded.Tokens {
			tok := normalizeToken(loaded.Tokens[i])
			if tok.SeqID <= 0 {
				tok.SeqID = s.nextSeqID
				s.nextSeqID++
			}
			if tok.SeqID >= s.nextSeqID {
				s.nextSeqID = tok.SeqID + 1
			}
			cp := tok
			s.tokens[cp.ID] = &cp
			if cp.KeyHash != "" {
				s.tokensByHash[cp.KeyHash] = &cp
			}
		}
		if loaded.Weekly != nil {
			for id, entry := range loaded.Weekly {
				if entry != nil {
					s.weekly[id] = cloneWeeklyEntry(entry)
				}
			}
		}
		if loaded.PreviousWeek != nil {
			cp := *loaded.PreviousWeek
			s.previousWeek = &cp
		}
		if loaded.Buckets != nil {
			for id, list := range loaded.Buckets {
				cloned := make([]*TimeBucket, 0, len(list))
				for _, b := range list {
					if b != nil {
						cloned = append(cloned, cloneTimeBucket(b))
					}
				}
				s.buckets[id] = cloned
			}
		}
	} else {
		s.settings = defaultSettings()
		if cfg.BaseWeeklyUSD > 0 {
			s.settings.BaseMicroUSD = USDToMicroUSD(cfg.BaseWeeklyUSD)
		}
		if cfg.GlobalWeightedRoundRobin != nil {
			s.settings.GlobalWeightedRoundRobin = *cfg.GlobalWeightedRoundRobin
		}
		s.nextSeqID = 1
	}
	if s.nextSeqID < 1 {
		s.nextSeqID = 1
	}
	s.dirty = false
	s.mu.Unlock()

	if loaded == nil {
		return s.PersistNow()
	}
	return nil
}

func normalizeSettings(in BillingSettings) BillingSettings {
	out := in
	if out.Revision <= 0 {
		out.Revision = 1
	}
	if out.BaseMicroUSD <= 0 {
		out.BaseMicroUSD = DefaultBaseMicroUSD
	}
	if strings.TrimSpace(out.Timezone) == "" {
		out.Timezone = DefaultTimezone
	}
	out.DefaultCredentialGroup = strings.ToLower(strings.TrimSpace(out.DefaultCredentialGroup))
	if out.Models == nil {
		out.Models = DefaultModelPrices()
	}
	return out
}

func normalizeToken(in TokenRecord) TokenRecord {
	out := in
	out.ID = strings.TrimSpace(out.ID)
	out.Name = strings.TrimSpace(out.Name)
	if out.Status != TokenStatusDisabled {
		out.Status = TokenStatusActive
	}
	if out.Revision <= 0 {
		out.Revision = 1
	}
	if out.MultiplierUnits < 0 {
		out.MultiplierUnits = DefaultMultiplierUnits
	}
	if out.RPM < 0 {
		out.RPM = 0
	}
	out.CredentialGroup = strings.ToLower(strings.TrimSpace(out.CredentialGroup))
	out.AllowedModels = NormalizeStringList(out.AllowedModels)
	out.BlockedModels = NormalizeStringList(out.BlockedModels)
	out.AllowedAccounts = NormalizeStringList(out.AllowedAccounts)
	out.BlockedAccounts = NormalizeStringList(out.BlockedAccounts)
	return out
}

// StartFlusher starts periodic persistence for in-memory usage updates.
func (s *Store) StartFlusher() {
	s.flusherMu.Lock()
	defer s.flusherMu.Unlock()
	if s.stopCh != nil {
		return
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	s.stopCh = stopCh
	s.doneCh = doneCh

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(usageFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.mu.RLock()
				dirty := s.dirty
				s.mu.RUnlock()
				if dirty {
					_ = s.PersistNow()
				}
			case <-stopCh:
				s.mu.RLock()
				dirty := s.dirty
				s.mu.RUnlock()
				if dirty {
					_ = s.PersistNow()
				}
				return
			}
		}
	}()
}

// StopFlusher stops the background flusher and flushes any pending usage to disk.
func (s *Store) StopFlusher() {
	s.flusherMu.Lock()
	stopCh := s.stopCh
	doneCh := s.doneCh
	s.stopCh = nil
	s.doneCh = nil
	s.flusherMu.Unlock()

	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
}

// PersistNow atomically writes the full state to disk with 0600 permissions.
func (s *Store) PersistNow() error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.Lock()
	path := s.statePath
	if path == "" {
		s.mu.Unlock()
		return nil
	}
	snapshot := s.buildPersistedStateLocked()
	s.dirty = false
	s.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Store) buildPersistedStateLocked() PersistedState {
	tokens := make([]TokenRecord, 0, len(s.tokens))
	for _, tok := range s.tokens {
		tokens = append(tokens, cloneToken(*tok))
	}
	sort.Slice(tokens, func(i, j int) bool {
		if tokens[i].SeqID != tokens[j].SeqID {
			return tokens[i].SeqID < tokens[j].SeqID
		}
		return tokens[i].ID < tokens[j].ID
	})

	weekly := make(map[string]*WeeklyLedgerEntry, len(s.weekly))
	for id, entry := range s.weekly {
		weekly[id] = cloneWeeklyEntry(entry)
	}

	buckets := make(map[string][]*TimeBucket, len(s.buckets))
	for id, list := range s.buckets {
		if len(list) == 0 {
			continue
		}
		cloned := make([]*TimeBucket, 0, len(list))
		for _, b := range list {
			cloned = append(cloned, cloneTimeBucket(b))
		}
		buckets[id] = cloned
	}

	var prev *WeeklyHistory
	if s.previousWeek != nil {
		cp := *s.previousWeek
		prev = &cp
	}

	return PersistedState{
		Version:      stateVersion,
		NextSeqID:    s.nextSeqID,
		Settings:     cloneSettings(s.settings),
		Tokens:       tokens,
		Weekly:       weekly,
		PreviousWeek: prev,
		Buckets:      buckets,
		UpdatedAt:    s.now().UTC(),
	}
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

	s.mu.Lock()
	if expectedRevision != nil && *expectedRevision != s.settings.Revision {
		s.mu.Unlock()
		return BillingSettings{}, ErrRevisionConflict
	}
	next.Revision = s.settings.Revision + 1
	if strings.TrimSpace(next.Timezone) == "" {
		next.Timezone = DefaultTimezone
	}
	next.DefaultCredentialGroup = strings.ToLower(strings.TrimSpace(next.DefaultCredentialGroup))
	s.settings = cloneSettings(next)
	saved := cloneSettings(s.settings)
	s.mu.Unlock()

	if err := s.PersistNow(); err != nil {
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

	s.mu.Lock()
	if _, exists := s.tokens[id]; exists {
		s.mu.Unlock()
		return QuotaView{}, "", fmt.Errorf("%w: token id %q already exists", ErrInvalidInput, id)
	}
	if _, exists := s.tokensByHash[hash]; exists {
		s.mu.Unlock()
		return QuotaView{}, "", ErrDuplicateKey
	}

	group := strings.ToLower(strings.TrimSpace(in.CredentialGroup))
	if group == "" {
		group = s.settings.DefaultCredentialGroup
	}

	now := s.now().UTC()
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
		CreatedAt:           now,
		UpdatedAt:           now,
	})
	s.nextSeqID++
	s.tokens[rec.ID] = &rec
	s.tokensByHash[rec.KeyHash] = &rec
	view := s.buildQuotaViewLocked(&rec, s.now())
	s.mu.Unlock()

	if err := s.PersistNow(); err != nil {
		return QuotaView{}, "", err
	}
	return view, plain, nil
}

// UpdateToken applies partial edits with optional optimistic revision guard.
// Quota changes take effect immediately without zeroing used spend.
func (s *Store) UpdateToken(in UpdateTokenInput) (QuotaView, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return QuotaView{}, fmt.Errorf("%w: id is required", ErrInvalidInput)
	}

	s.mu.Lock()
	rec, ok := s.tokens[id]
	if !ok {
		s.mu.Unlock()
		return QuotaView{}, ErrNotFound
	}
	if in.ExpectedRevision != nil && *in.ExpectedRevision != rec.Revision {
		s.mu.Unlock()
		return QuotaView{}, ErrRevisionConflict
	}

	next := cloneToken(*rec)
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			s.mu.Unlock()
			return QuotaView{}, fmt.Errorf("%w: name cannot be empty", ErrInvalidInput)
		}
		next.Name = trimmed
	}
	if in.Status != nil {
		if *in.Status != TokenStatusActive && *in.Status != TokenStatusDisabled {
			s.mu.Unlock()
			return QuotaView{}, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, *in.Status)
		}
		next.Status = *in.Status
	}
	if in.MultiplierUnits != nil {
		if *in.MultiplierUnits < 0 || *in.MultiplierUnits > 1000*MultiplierScale {
			s.mu.Unlock()
			return QuotaView{}, fmt.Errorf("%w: multiplier_units out of range", ErrInvalidInput)
		}
		next.MultiplierUnits = *in.MultiplierUnits
	}
	if in.RPM != nil {
		if *in.RPM < 0 {
			s.mu.Unlock()
			return QuotaView{}, fmt.Errorf("%w: rpm cannot be negative", ErrInvalidInput)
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

	next.Revision = rec.Revision + 1
	next.UpdatedAt = s.now().UTC()
	s.tokens[id] = &next
	if next.KeyHash != "" {
		s.tokensByHash[next.KeyHash] = &next
	}
	view := s.buildQuotaViewLocked(&next, s.now())
	s.mu.Unlock()

	if err := s.PersistNow(); err != nil {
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

	s.mu.Lock()
	rec, ok := s.tokens[id]
	if !ok {
		s.mu.Unlock()
		return QuotaView{}, "", ErrNotFound
	}
	delete(s.tokensByHash, rec.KeyHash)
	next := cloneToken(*rec)
	next.KeyHash = hash
	next.PlainKey = plain
	next.KeyPreview = PreviewKey(plain)
	next.Revision++
	next.UpdatedAt = s.now().UTC()
	s.tokens[id] = &next
	s.tokensByHash[hash] = &next
	view := s.buildQuotaViewLocked(&next, s.now())
	s.mu.Unlock()

	if err := s.PersistNow(); err != nil {
		return QuotaView{}, "", err
	}
	return view, plain, nil
}

// DeleteToken removes a token from active auth (historical weekly/bucket records are dropped for that key).
func (s *Store) DeleteToken(id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	rec, ok := s.tokens[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	delete(s.tokensByHash, rec.KeyHash)
	delete(s.tokens, id)
	s.mu.Unlock()
	s.limiter.Reset(id)
	return s.PersistNow()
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

// PersonalDetailBySecret authenticates a downstream key and returns its TokenDetailView (without exposing other keys).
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
	// Do not echo plain_key back over the unauthenticated personal endpoint.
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

func (s *Store) backfillPlainKey(tokenID, plain string) {
	if strings.TrimSpace(plain) == "" {
		return
	}
	s.mu.Lock()
	if tok, ok := s.tokens[tokenID]; ok && tok.PlainKey == "" {
		tok.PlainKey = strings.TrimSpace(plain)
		tok.KeyPreview = PreviewKey(tok.PlainKey)
		s.dirty = true
	}
	s.mu.Unlock()
}

// OwnsRequestKey reports whether the request carries a key managed by this plugin.
func (s *Store) OwnsRequestKey(headers http.Header) bool {
	raw := ExtractAPIKey(headers, nil)
	if raw == "" {
		return false
	}
	hash, err := HashKey(raw)
	if err != nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || len(s.tokens) == 0 {
		return false
	}
	_, ok := s.tokensByHash[hash]
	return ok
}

// TokenScopeByHeader looks up a token's account/group scope for scheduler.pick.
func (s *Store) TokenScopeByHeader(headers http.Header) (tokenID, group string, allowedAccounts, blockedAccounts []string, ok bool) {
	raw := ExtractAPIKey(headers, nil)
	if raw == "" {
		return "", "", nil, nil, false
	}
	hash, err := HashKey(raw)
	if err != nil {
		return "", "", nil, nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || len(s.tokens) == 0 {
		return "", "", nil, nil, false
	}
	tok, exists := s.tokensByHash[hash]
	if !exists {
		return "", "", nil, nil, false
	}
	return tok.ID, tok.CredentialGroup, cloneStrings(tok.AllowedAccounts), cloneStrings(tok.BlockedAccounts), true
}

// Authenticate validates a downstream API request against key status, model scope, RPM, and weekly quota.
// When no tokens are configured in this plugin, or when the request carries no key or an unknown key,
// Known=false and Allowed=false are returned immediately so CPA falls through cleanly to other providers / native auth.
func (s *Store) Authenticate(method, path string, headers http.Header, query url.Values, body []byte) AuthDecision {
	rawKey := ExtractAPIKey(headers, query)
	if rawKey == "" {
		return AuthDecision{Known: false, Reason: "no_key"}
	}
	hash, err := HashKey(rawKey)
	if err != nil {
		return AuthDecision{Known: false, Reason: "invalid_key"}
	}

	now := s.now()
	s.mu.RLock()
	if !s.enabled || len(s.tokens) == 0 {
		s.mu.RUnlock()
		return AuthDecision{Known: false, Reason: "no_tokens_configured"}
	}
	tok, exists := s.tokensByHash[hash]
	if !exists {
		s.mu.RUnlock()
		return AuthDecision{Known: false, Reason: "unknown_key"}
	}
	tokCopy := cloneToken(*tok)
	quota := s.buildQuotaViewLocked(tok, now)
	s.mu.RUnlock()

	if tokCopy.PlainKey == "" {
		s.backfillPlainKey(tokCopy.ID, rawKey)
	}

	if tokCopy.Status != TokenStatusActive {
		return AuthDecision{Known: true, Allowed: false, TokenID: tokCopy.ID, Reason: "token_disabled"}
	}

	// GET /v1/models or /v1beta/models
	if isModelsListRequest(method, path) {
		if !tokCopy.AllowModelsEndpoint {
			return AuthDecision{Known: true, Allowed: false, TokenID: tokCopy.ID, ModelList: true, Reason: "models_endpoint_denied"}
		}
		return AuthDecision{
			Known:           true,
			Allowed:         true,
			TokenID:         tokCopy.ID,
			TokenName:       tokCopy.Name,
			Principal:       tokCopy.ID,
			ModelList:       true,
			CredentialGroup: tokCopy.CredentialGroup,
		}
	}

	// Quota check (generation requests rejected when exhausted; unlimited 0x has RemainingMicroUSD == nil).
	if quota.RemainingMicroUSD != nil && *quota.RemainingMicroUSD <= 0 {
		return AuthDecision{
			Known:         true,
			Allowed:       false,
			TokenID:       tokCopy.ID,
			QuotaExceeded: true,
			Reason:        "weekly_quota_exceeded",
		}
	}

	// Model allowlist / blocklist check
	requestedModel := extractModelFromRequest(path, body)
	if requestedModel != "" && !isModelAllowed(tokCopy, requestedModel) {
		return AuthDecision{
			Known:          true,
			Allowed:        false,
			TokenID:        tokCopy.ID,
			RequestedModel: requestedModel,
			Reason:         "model_not_allowed",
		}
	}

	// RPM check
	if tokCopy.RPM > 0 && !s.limiter.Allow(tokCopy.ID, tokCopy.RPM) {
		return AuthDecision{
			Known:       true,
			Allowed:     false,
			TokenID:     tokCopy.ID,
			RateLimited: true,
			Reason:      "rpm_exceeded",
		}
	}

	decision := AuthDecision{
		Known:           true,
		Allowed:         true,
		TokenID:         tokCopy.ID,
		TokenName:       tokCopy.Name,
		Principal:       tokCopy.ID,
		RequestedModel:  requestedModel,
		CredentialGroup: tokCopy.CredentialGroup,
		AllowedAccounts: tokCopy.AllowedAccounts,
		BlockedAccounts: tokCopy.BlockedAccounts,
	}

	// If an explicit alias mapping exists for this model, pre-resolve group if not pinned on token.
	if target, ok := s.pickAliasTarget(requestedModel, false); ok {
		decision.ResolvedProvider = target.Provider
		decision.ResolvedModel = target.TargetModel
		if decision.CredentialGroup == "" && target.Group != "" {
			decision.CredentialGroup = target.Group
		}
	}
	return decision
}

// RouteModel resolves an explicit alias mapping when configured. Returns ok=false for normal
// pass-through models so CPA's native router handles every model automatically.
func (s *Store) RouteModel(headers http.Header, query url.Values, requestedModel string) (AliasTarget, string, bool) {
	rawKey := ExtractAPIKey(headers, query)
	if rawKey == "" {
		return AliasTarget{}, "", false
	}
	hash, err := HashKey(rawKey)
	if err != nil {
		return AliasTarget{}, "", false
	}
	s.mu.RLock()
	if !s.enabled || len(s.tokens) == 0 {
		s.mu.RUnlock()
		return AliasTarget{}, "", false
	}
	tok, exists := s.tokensByHash[hash]
	if !exists {
		s.mu.RUnlock()
		return AliasTarget{}, "", false
	}
	tokID := tok.ID
	s.mu.RUnlock()

	target, ok := s.pickAliasTarget(requestedModel, true)
	if !ok {
		return AliasTarget{}, "", false
	}
	return target, tokID, true
}

func (s *Store) pickAliasTarget(requestedModel string, advanceRR bool) (AliasTarget, bool) {
	req := strings.ToLower(strings.TrimSpace(requestedModel))
	if req == "" {
		return AliasTarget{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.settings.Aliases {
		if strings.ToLower(strings.TrimSpace(a.Alias)) != req || len(a.Targets) == 0 {
			continue
		}
		if strings.EqualFold(a.Dispatch, "round-robin") && len(a.Targets) > 1 {
			idx := s.rrCounters[req] % len(a.Targets)
			if advanceRR {
				s.rrCounters[req] = (idx + 1) % len(a.Targets)
			}
			return a.Targets[idx], true
		}
		return a.Targets[0], true
	}
	return AliasTarget{}, false
}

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
	priceModel := effectiveModel
	if _, ok := MatchModelPrice(s.settings.Models, priceModel); !ok && strings.TrimSpace(model) != "" {
		priceModel = strings.TrimSpace(model)
	}

	var costMicroUSD, regIn, outTok, cacheRead, cacheWrite int64
	if !failed {
		costMicroUSD, regIn, outTok, cacheRead, cacheWrite = ComputeUsageCostMicroUSD(s.settings.Models, priceModel, detail)
	}
	reasoning := detail.ReasoningTokens
	if reasoning < 0 {
		reasoning = 0
	}

	// Archive previous week if the weekly window rolled over.
	s.rolloverWeekIfNeededLocked(weekStart)

	entry := s.weekly[tok.ID]
	if entry == nil || entry.WeekStart != weekStart {
		entry = &WeeklyLedgerEntry{
			WeekStart: weekStart,
			ByModel:   make(map[string]*ModelUsageStats),
		}
		s.weekly[tok.ID] = entry
	}
	if entry.ByModel == nil {
		entry.ByModel = make(map[string]*ModelUsageStats)
	}

	if failed {
		entry.Failed++
	} else {
		entry.Requests++
		entry.UsedMicroUSD += costMicroUSD
		entry.InputTokens += regIn
		entry.OutputTokens += outTok
		entry.CacheReadTokens += cacheRead
		entry.CacheWriteTokens += cacheWrite
		entry.ReasoningTokens += reasoning
		if dayIdx >= 0 && dayIdx < 7 {
			entry.DailyMicroUSD[dayIdx] += costMicroUSD
		}
	}

	ms := entry.ByModel[effectiveModel]
	if ms == nil {
		ms = &ModelUsageStats{Model: effectiveModel}
		entry.ByModel[effectiveModel] = ms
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

	// Append / update 5-minute time-series bucket.
	list := s.buckets[tok.ID]
	// Prune aged-out buckets beyond 7 days.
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
	s.dirty = true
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
	now := s.now().Unix()
	if endTS <= 0 {
		endTS = now
	}
	if startTS <= 0 || startTS >= endTS {
		startTS = endTS - 3600
	}
	span := endTS - startTS
	interval := pickIntervalSecs(span)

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
	for _, id := range targetIDs {
		tok := s.tokens[id]
		if tok == nil {
			continue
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

	return UsageReportResponse{
		StartTS:      startTS,
		EndTS:        endTS,
		IntervalSecs: interval,
		Keys:         seriesList,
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

func isModelsListRequest(method, path string) bool {
	if !strings.EqualFold(strings.TrimSpace(method), http.MethodGet) {
		return false
	}
	clean := strings.TrimRight(strings.ToLower(strings.TrimSpace(path)), "/")
	return clean == "/v1/models" || clean == "/v1beta/models" || strings.HasSuffix(clean, "/models")
}

func isModelAllowed(tok TokenRecord, requestedModel string) bool {
	for _, pat := range tok.BlockedModels {
		if MatchesModelPattern(requestedModel, pat) {
			return false
		}
	}
	if len(tok.AllowedModels) == 0 {
		return true
	}
	for _, pat := range tok.AllowedModels {
		if MatchesModelPattern(requestedModel, pat) {
			return true
		}
	}
	return false
}

func extractModelFromRequest(path string, body []byte) string {
	if len(body) > 0 && json.Valid(body) {
		var payload struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &payload); err == nil && strings.TrimSpace(payload.Model) != "" {
			return strings.TrimSpace(payload.Model)
		}
	}
	// Gemini path style: /v1beta/models/<model>:generateContent
	lower := strings.ToLower(path)
	if idx := strings.Index(lower, "/models/"); idx >= 0 {
		rest := path[idx+len("/models/"):]
		if colon := strings.IndexByte(rest, ':'); colon > 0 {
			return strings.TrimSpace(rest[:colon])
		}
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			return strings.TrimSpace(rest[:slash])
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneToken(in TokenRecord) TokenRecord {
	out := in
	out.AllowedModels = cloneStrings(in.AllowedModels)
	out.BlockedModels = cloneStrings(in.BlockedModels)
	out.AllowedAccounts = cloneStrings(in.AllowedAccounts)
	out.BlockedAccounts = cloneStrings(in.BlockedAccounts)
	return out
}

func cloneSettings(in BillingSettings) BillingSettings {
	out := in
	if in.Models != nil {
		out.Models = make([]ModelPrice, len(in.Models))
		copy(out.Models, in.Models)
	}
	if in.Aliases != nil {
		out.Aliases = make([]AliasMapping, len(in.Aliases))
		for i, a := range in.Aliases {
			cp := a
			if a.Targets != nil {
				cp.Targets = make([]AliasTarget, len(a.Targets))
				copy(cp.Targets, a.Targets)
			}
			out.Aliases[i] = cp
		}
	}
	return out
}

func cloneWeeklyEntry(in *WeeklyLedgerEntry) *WeeklyLedgerEntry {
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

func cloneTimeBucket(in *TimeBucket) *TimeBucket {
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
