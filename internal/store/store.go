package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	stateVersion       = 2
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
	statePath, err := resolveStatePath(cfg.StateFile)
	if err != nil {
		return fmt.Errorf("resolve state file %s: %w", cfg.StateFile, err)
	}

	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.RLock()
	oldPath := s.statePath
	s.mu.RUnlock()

	identity, idErr := classifyStateFileIdentity(oldPath, statePath)
	if idErr != nil {
		return fmt.Errorf("identify state file %s: %w", statePath, idErr)
	}
	if identity == stateFileUncertain && oldPath != "" {
		// Resolve ambiguous same-directory identity (e.g. OS filename alias alongside a third
		// hard link, unreadable directory listing, or externally deleted oldPath) with kernel
		// certainty: atomically flush oldPath to a fresh inode, then re-stat both paths.
		// Any true OS alias of oldPath follows the new inode; any distinct hard link or other
		// file stays on the old inode or does not exist.
		s.mu.RLock()
		probeSnap := s.buildPersistedStateLocked()
		probeGen := s.dirtyGen
		s.mu.RUnlock()
		if err := writeStateFile(oldPath, probeSnap); err != nil {
			return fmt.Errorf("flush previous state file %s: %w", oldPath, err)
		}
		s.mu.Lock()
		if probeGen > s.flushedGen {
			s.flushedGen = probeGen
		}
		s.mu.Unlock()

		fiOld, errOld := os.Lstat(oldPath)
		if errOld != nil {
			return fmt.Errorf("stat flushed state file %s: %w", oldPath, errOld)
		}
		fiNew, errNew := os.Lstat(statePath)
		switch {
		case errNew == nil && os.SameFile(fiOld, fiNew):
			identity = stateFileSame
		case errors.Is(errNew, os.ErrNotExist) || (errNew == nil && !os.SameFile(fiOld, fiNew)):
			identity = stateFileDifferent
		default:
			return fmt.Errorf("stat candidate state file %s: %w", statePath, errNew)
		}
	}

	if identity == stateFileSame {
		s.mu.RLock()
		hasDirty := s.dirtyGen > s.flushedGen
		dirtyGen := s.dirtyGen
		var liveSnapshot PersistedState
		if hasDirty {
			liveSnapshot = s.buildPersistedStateLocked()
		}
		s.mu.RUnlock()

		if hasDirty {
			if err := writeStateFile(statePath, liveSnapshot); err != nil {
				return err
			}
			s.mu.Lock()
			if dirtyGen > s.flushedGen {
				s.flushedGen = dirtyGen
			}
			s.statePath = statePath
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
			s.statePath = statePath
			s.enabled = cfg.Enabled
			s.mu.Unlock()
			return nil
		} else {
			return fmt.Errorf("read state file %s: %w", statePath, err)
		}
		s.mu.Lock()
		s.statePath = statePath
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
			if sorted := normalizeSortedBuckets(list); len(sorted) > 0 {
				nextBuckets[id] = sorted
			}
		}
		needsV2Migration := loaded.Version < stateVersion
		for id, entry := range loaded.Weekly {
			if entry != nil {
				cp := cloneWeeklyEntry(entry)
				if needsV2Migration {
					upgradeV1WeeklyEntry(cp, nextBuckets[id])
				} else {
					ensureWeeklyRuntime(cp)
				}
				nextWeekly[id] = cp
			}
		}
		if loaded.PreviousWeek != nil {
			nextPrev = cloneWeeklyHistory(loaded.PreviousWeek)
			if needsV2Migration || nextPrev.ProvenanceVersion < stateVersion {
				if upgradeV1PreviousWeek(nextPrev, nextBuckets) {
					upgradedSchema = true
				}
			}
		}
		if needsV2Migration {
			upgradedSchema = true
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

	// Before initializing or switching to a different state file, flush any pending dirty events
	// already accepted on the previous state path so switching away and back never loses usage.
	if oldPath != "" {
		s.mu.RLock()
		oldDirty := s.statePath == oldPath && s.dirtyGen > s.flushedGen
		oldGen := s.dirtyGen
		var oldSnap PersistedState
		if oldDirty {
			oldSnap = s.buildPersistedStateLocked()
		}
		s.mu.RUnlock()
		if oldDirty {
			if err := writeStateFile(oldPath, oldSnap); err != nil {
				return fmt.Errorf("flush previous state file %s: %w", oldPath, err)
			}
			s.mu.Lock()
			if oldGen > s.flushedGen {
				s.flushedGen = oldGen
			}
			s.mu.Unlock()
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
	// Drain any concurrent usage/mutations accepted on oldPath while loading or initializing statePath.
	if oldPath != "" && s.statePath == oldPath && s.dirtyGen > s.flushedGen {
		finalOldSnap := s.buildPersistedStateLocked()
		if err := writeStateFile(oldPath, finalOldSnap); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("flush previous state file %s: %w", oldPath, err)
		}
		s.flushedGen = s.dirtyGen
	}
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
		// Mark dirty so the v2 schema and Runtime/Unattributed provenance split persist to disk.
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
	diverged := s.dirtyGen != gen+1
	if !diverged {
		s.flushedGen = s.dirtyGen
	} else if gen > s.flushedGen {
		// Concurrent RecordUsage or cross-week apply reconciliation occurred during disk write.
		s.flushedGen = gen
	}
	var reconciledSnapshot PersistedState
	reconciledGen := s.dirtyGen
	if diverged && path != "" {
		reconciledSnapshot = s.buildPersistedStateLocked()
	}
	s.mu.Unlock()

	if diverged && path != "" {
		// Re-persist immediately while still holding persistMu so disk matches live memory;
		// if this secondary write fails, dirtyGen remains > flushedGen for background retry.
		if err := writeStateFile(path, reconciledSnapshot); err == nil {
			s.mu.Lock()
			if reconciledGen > s.flushedGen {
				s.flushedGen = reconciledGen
			}
			s.mu.Unlock()
		}
	}
	return nil
}
