package store

import (
	"encoding/json"
	"errors"
	"fmt"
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

// Store is the thread-safe source of truth for keys, quotas, pricing, and usage buckets.
// Lock ordering invariant: always acquire persistMu before mu; never acquire persistMu while holding mu.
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

	dirtyGen   uint64
	flushedGen uint64
	flusherMu  sync.Mutex
	stopCh     chan struct{}
	doneCh     chan struct{}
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

// Configure validates candidate config and state before swapping live runtime state.
// For same-path reconfigures, pending in-memory usage is flushed and live runtime ledgers
// are preserved so unflushed or concurrent usage is never overwritten by an older disk copy.
// If reading, parsing, or initializing a new state file fails, existing runtime state and
// any active background flusher remain untouched.
func (s *Store) Configure(cfg PluginConfig) error {
	statePath := strings.TrimSpace(cfg.StateFile)
	if statePath == "" {
		statePath = DefaultPluginConfig().StateFile
	}
	if !filepath.IsAbs(statePath) {
		if abs, err := filepath.Abs(statePath); err == nil {
			statePath = abs
		}
	}

	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.RLock()
	samePath := s.statePath != "" && s.statePath == statePath
	hasDirty := s.dirtyGen > s.flushedGen
	dirtyGen := s.dirtyGen
	var liveSnapshot PersistedState
	if samePath && hasDirty {
		liveSnapshot = s.buildPersistedStateLocked()
	}
	s.mu.RUnlock()

	if samePath {
		if hasDirty {
			if err := writeStateFile(statePath, liveSnapshot); err != nil {
				return err
			}
			s.mu.Lock()
			if dirtyGen > s.flushedGen {
				s.flushedGen = dirtyGen
			}
			s.enabled = cfg.Enabled
			s.mu.Unlock()
			return nil
		}
		// Validate that the existing state file is still readable and valid JSON;
		// if it was removed externally, rebuild it from the authoritative live state.
		if raw, err := os.ReadFile(statePath); err == nil {
			var check PersistedState
			if err := json.Unmarshal(raw, &check); err != nil {
				return fmt.Errorf("parse state file %s: %w", statePath, err)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			s.mu.RLock()
			rebuildSnapshot := s.buildPersistedStateLocked()
			rebuildGen := s.dirtyGen
			s.mu.RUnlock()
			if err := writeStateFile(statePath, rebuildSnapshot); err != nil {
				return err
			}
			s.mu.Lock()
			if rebuildGen > s.flushedGen {
				s.flushedGen = rebuildGen
			}
			s.enabled = cfg.Enabled
			s.mu.Unlock()
			return nil
		} else {
			return fmt.Errorf("read state file %s: %w", statePath, err)
		}
		s.mu.Lock()
		s.enabled = cfg.Enabled
		s.mu.Unlock()
		return nil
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

	nextTokens := make(map[string]*TokenRecord)
	nextByHash := make(map[string]*TokenRecord)
	nextWeekly := make(map[string]*WeeklyLedgerEntry)
	nextBuckets := make(map[string][]*TimeBucket)
	var nextPrev *WeeklyHistory
	var nextSettings BillingSettings
	nextSeqID := 1

	upgradedSchema := false
	if loaded != nil {
		nextSettings = normalizeSettings(loaded.Settings)
		nextSeqID = loaded.NextSeqID
		if nextSeqID < 1 {
			nextSeqID = 1
		}
		for i := range loaded.Tokens {
			tok := normalizeToken(loaded.Tokens[i])
			if tok.SeqID <= 0 {
				tok.SeqID = nextSeqID
				nextSeqID++
			}
			if tok.SeqID >= nextSeqID {
				nextSeqID = tok.SeqID + 1
			}
			cp := tok
			nextTokens[cp.ID] = &cp
			if cp.KeyHash != "" {
				nextByHash[cp.KeyHash] = &cp
			}
		}
		for id, list := range loaded.Buckets {
			cloned := make([]*TimeBucket, 0, len(list))
			for _, b := range list {
				if b != nil {
					cloned = append(cloned, cloneTimeBucket(b))
				}
			}
			nextBuckets[id] = cloned
		}
		for id, entry := range loaded.Weekly {
			if entry != nil {
				cp := cloneWeeklyEntry(entry)
				if upgradePreProvenanceEntry(cp, nextBuckets[id]) {
					upgradedSchema = true
				}
				nextWeekly[id] = cp
			}
		}
		if loaded.PreviousWeek != nil {
			nextPrev = cloneWeeklyHistory(loaded.PreviousWeek)
		}
	} else {
		nextSettings = defaultSettings()
		if cfg.BaseWeeklyUSD > 0 {
			nextSettings.BaseMicroUSD = USDToMicroUSD(cfg.BaseWeeklyUSD)
		}
		if cfg.GlobalWeightedRoundRobin != nil {
			nextSettings.GlobalWeightedRoundRobin = *cfg.GlobalWeightedRoundRobin
		}
	}

	if loaded == nil {
		initialSnapshot := buildPersistedState(
			nextSeqID,
			nextSettings,
			nextTokens,
			nextWeekly,
			nextPrev,
			nextBuckets,
			s.now().UTC(),
		)
		if err := writeStateFile(statePath, initialSnapshot); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.enabled = cfg.Enabled
	s.statePath = statePath
	s.nextSeqID = nextSeqID
	s.settings = nextSettings
	s.tokens = nextTokens
	s.tokensByHash = nextByHash
	s.weekly = nextWeekly
	s.previousWeek = nextPrev
	s.buckets = nextBuckets
	s.rrCounters = make(map[string]int)
	if upgradedSchema {
		// Mark dirty so the upgraded Runtime/Unattributed provenance split is persisted to disk.
		s.dirtyGen = 1
		s.flushedGen = 0
	} else {
		s.dirtyGen = 0
		s.flushedGen = 0
	}
	s.mu.Unlock()
	return nil
}

// StartFlusher starts periodic persistence for in-memory usage updates. Idempotent.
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
				s.pruneExpiredBuckets()
				if s.hasPendingDirty() {
					_ = s.PersistNow()
				}
			case <-stopCh:
				s.pruneExpiredBuckets()
				if s.hasPendingDirty() {
					_ = s.PersistNow()
				}
				return
			}
		}
	}()
}

// FlusherRunning reports whether the background persistence goroutine is active.
func (s *Store) FlusherRunning() bool {
	s.flusherMu.Lock()
	defer s.flusherMu.Unlock()
	return s.stopCh != nil
}

// StopFlusher stops the background flusher and attempts a final flush if dirty.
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

func (s *Store) hasPendingDirty() bool {
	s.mu.RLock()
	dirty := s.dirtyGen > s.flushedGen
	s.mu.RUnlock()
	return dirty
}

// PersistNow atomically writes the current state to disk with 0600 permissions.
// The dirty generation is only marked flushed AFTER the atomic rename succeeds,
// so transient disk errors automatically retry on subsequent ticks or shutdown.
func (s *Store) PersistNow() error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.RLock()
	path := s.statePath
	if path == "" {
		s.mu.RUnlock()
		return nil
	}
	gen := s.dirtyGen
	snapshot := s.buildPersistedStateLocked()
	s.mu.RUnlock()

	if err := writeStateFile(path, snapshot); err != nil {
		return err
	}

	s.mu.Lock()
	if gen > s.flushedGen {
		s.flushedGen = gen
	}
	s.mu.Unlock()
	return nil
}

// commitMutation serializes management mutations against disk writes, persists the staged
// snapshot BEFORE publishing into live memory, and rolls back cleanly (by never mutating live
// state) if persistence fails.
func (s *Store) commitMutation(stage func() (PersistedState, func(), error)) error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.RLock()
	path := s.statePath
	gen := s.dirtyGen
	snapshot, applyLocked, err := stage()
	s.mu.RUnlock()
	if err != nil {
		return err
	}

	if path != "" {
		if err := writeStateFile(path, snapshot); err != nil {
			return err
		}
	}

	s.mu.Lock()
	applyLocked()
	s.dirtyGen++
	if s.dirtyGen == gen+1 {
		s.flushedGen = s.dirtyGen
	} else if gen > s.flushedGen {
		// Concurrent RecordUsage occurred during disk write; leave dirtyGen > flushedGen
		// so the background flusher persists the newer usage record on the next tick.
		s.flushedGen = gen
	}
	s.mu.Unlock()
	return nil
}

func writeStateFile(path string, snapshot PersistedState) error {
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
	now := s.now().UTC()
	cutoffTS := (now.Unix()/BucketSeconds)*BucketSeconds - BucketRetentionSeconds
	return buildPersistedState(
		s.nextSeqID,
		s.settings,
		s.tokens,
		s.weekly,
		s.previousWeek,
		pruneBucketMapSnapshot(s.buckets, cutoffTS),
		now,
	)
}

func pruneBucketMapSnapshot(bucketMap map[string][]*TimeBucket, cutoffTS int64) map[string][]*TimeBucket {
	out := make(map[string][]*TimeBucket, len(bucketMap))
	for id, list := range bucketMap {
		kept := make([]*TimeBucket, 0, len(list))
		for _, b := range list {
			if b != nil && b.StartTS >= cutoffTS {
				kept = append(kept, b)
			}
		}
		if len(kept) > 0 {
			out[id] = kept
		}
	}
	return out
}

func (s *Store) pruneExpiredBuckets() {
	cutoffTS := (s.now().Unix()/BucketSeconds)*BucketSeconds - BucketRetentionSeconds
	s.mu.Lock()
	pruned := false
	for id, list := range s.buckets {
		firstValid := 0
		for firstValid < len(list) && (list[firstValid] == nil || list[firstValid].StartTS < cutoffTS) {
			firstValid++
		}
		if firstValid > 0 {
			pruned = true
			if firstValid >= len(list) {
				delete(s.buckets, id)
			} else {
				s.buckets[id] = append([]*TimeBucket(nil), list[firstValid:]...)
			}
		}
	}
	if pruned {
		s.dirtyGen++
	}
	s.mu.Unlock()
}

func buildPersistedState(
	nextSeqID int,
	settings BillingSettings,
	tokenMap map[string]*TokenRecord,
	weeklyMap map[string]*WeeklyLedgerEntry,
	previousWeek *WeeklyHistory,
	bucketMap map[string][]*TimeBucket,
	updatedAt time.Time,
) PersistedState {
	tokens := make([]TokenRecord, 0, len(tokenMap))
	for _, tok := range tokenMap {
		if tok != nil {
			tokens = append(tokens, cloneToken(*tok))
		}
	}
	sort.Slice(tokens, func(i, j int) bool {
		if tokens[i].SeqID != tokens[j].SeqID {
			return tokens[i].SeqID < tokens[j].SeqID
		}
		return tokens[i].ID < tokens[j].ID
	})

	weekly := make(map[string]*WeeklyLedgerEntry, len(weeklyMap))
	for id, entry := range weeklyMap {
		if entry != nil {
			weekly[id] = cloneWeeklyEntry(entry)
		}
	}

	buckets := make(map[string][]*TimeBucket, len(bucketMap))
	for id, list := range bucketMap {
		if len(list) == 0 {
			continue
		}
		cloned := make([]*TimeBucket, 0, len(list))
		for _, b := range list {
			if b != nil {
				cloned = append(cloned, cloneTimeBucket(b))
			}
		}
		if len(cloned) > 0 {
			buckets[id] = cloned
		}
	}

	var prev *WeeklyHistory
	if previousWeek != nil {
		prev = cloneWeeklyHistory(previousWeek)
	}

	return PersistedState{
		Version:      stateVersion,
		NextSeqID:    nextSeqID,
		Settings:     cloneSettings(settings),
		Tokens:       tokens,
		Weekly:       weekly,
		PreviousWeek: prev,
		Buckets:      buckets,
		UpdatedAt:    updatedAt,
	}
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
	cp.Runtime = cloneWeeklySource(in.Runtime)
	cp.LegacyBaseline = cloneWeeklySource(in.LegacyBaseline)
	cp.Unattributed = cloneWeeklySource(in.Unattributed)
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
