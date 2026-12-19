package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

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
