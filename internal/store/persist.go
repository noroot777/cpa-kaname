package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// normalizeSortedBuckets clones non-nil buckets, sorts them ascending by StartTS,
// and merges any duplicate StartTS entries so retention pruning and lookup invariants hold.
func normalizeSortedBuckets(raw []*TimeBucket) []*TimeBucket {
	if len(raw) == 0 {
		return nil
	}
	cloned := make([]*TimeBucket, 0, len(raw))
	for _, b := range raw {
		if b != nil {
			cloned = append(cloned, cloneTimeBucket(b))
		}
	}
	if len(cloned) <= 1 {
		return cloned
	}
	sort.SliceStable(cloned, func(i, j int) bool {
		return cloned[i].StartTS < cloned[j].StartTS
	})
	merged := make([]*TimeBucket, 0, len(cloned))
	for _, b := range cloned {
		if n := len(merged); n > 0 && merged[n-1].StartTS == b.StartTS {
			dst := merged[n-1]
			dst.Total += b.Total
			dst.Success += b.Success
			dst.Failed += b.Failed
			dst.InputTokens += b.InputTokens
			dst.OutputTokens += b.OutputTokens
			dst.CacheReadTokens += b.CacheReadTokens
			dst.CacheWriteTokens += b.CacheWriteTokens
			dst.ReasoningTokens += b.ReasoningTokens
			dst.CostMicroUSD += b.CostMicroUSD
			if dst.ByModel == nil && len(b.ByModel) > 0 {
				dst.ByModel = make(map[string]*ModelUsageStats, len(b.ByModel))
			}
			for mName, ms := range b.ByModel {
				if ms == nil {
					continue
				}
				agg := dst.ByModel[mName]
				if agg == nil {
					cp := *ms
					dst.ByModel[mName] = &cp
					continue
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
		} else {
			merged = append(merged, b)
		}
	}
	return merged
}

func writeStateFile(path string, snapshot PersistedState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	// Exclusively create a unique temporary working file in the target directory
	// (O_RDWR|O_CREATE|O_EXCL, 0600) so no pre-existing file or symlink — including
	// another valid state file named "<path>.tmp" — can ever be truncated, followed,
	// renamed away, or removed on failure.
	tmpFile, err := os.CreateTemp(dir, ".cpa-kaname-state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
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
		kept := make([]*TimeBucket, 0, len(list))
		for _, b := range list {
			if b == nil || b.StartTS < cutoffTS {
				pruned = true
				continue
			}
			kept = append(kept, b)
		}
		if len(kept) == 0 {
			if len(list) > 0 {
				delete(s.buckets, id)
			}
		} else if len(kept) != len(list) {
			s.buckets[id] = kept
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
