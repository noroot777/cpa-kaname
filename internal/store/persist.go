package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maxSymlinkResolutions = 40

func splitRawPathSegments(p string) []string {
	parts := strings.Split(p, string(os.PathSeparator))
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, seg)
	}
	return out
}

// resolveStatePath resolves raw to a canonical absolute file path following POSIX
// component-by-component traversal: symlinks along existing prefixes are expanded
// BEFORE resolving subsequent ".." segments, and non-existent trailing segments are
// appended verbatim without lexically collapsing ".." across symlinks or missing dirs.
// Filesystem errors (symlink loops, non-directory intermediates, permission errors)
// are returned rather than silently redirecting to another path.
func resolveStatePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		p = DefaultPluginConfig().StateFile
	}
	if p != string(os.PathSeparator) && strings.HasSuffix(p, string(os.PathSeparator)) {
		return "", fmt.Errorf("state file path must not end with separator: %q", raw)
	}

	var cur string
	var rest []string
	if filepath.IsAbs(p) {
		vol := filepath.VolumeName(p)
		cur = vol + string(os.PathSeparator)
		rest = splitRawPathSegments(p[len(vol):])
	} else {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working directory: %w", err)
		}
		if resolvedWD, err := filepath.EvalSymlinks(wd); err == nil {
			cur = filepath.Clean(resolvedWD)
		} else {
			cur = filepath.Clean(wd)
		}
		rest = splitRawPathSegments(p)
	}

	if len(rest) == 0 {
		return "", fmt.Errorf("state file path must specify a file: %q", raw)
	}

	missing := false
	symlinks := 0
	for len(rest) > 0 {
		seg := rest[0]
		rest = rest[1:]

		if seg == ".." {
			if missing {
				return "", fmt.Errorf("cannot traverse '..' through non-existent directory %s", cur)
			}
			cur = filepath.Dir(cur)
			continue
		}

		if missing {
			cur = filepath.Join(cur, seg)
			continue
		}

		candidate := filepath.Join(cur, seg)
		fi, err := os.Lstat(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				missing = true
				cur = candidate
				continue
			}
			return "", err
		}

		if fi.Mode()&os.ModeSymlink != 0 {
			symlinks++
			if symlinks > maxSymlinkResolutions {
				return "", fmt.Errorf("too many levels of symbolic links resolving %q", raw)
			}
			target, err := os.Readlink(candidate)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				vol := filepath.VolumeName(target)
				cur = vol + string(os.PathSeparator)
				rest = append(splitRawPathSegments(target[len(vol):]), rest...)
			} else {
				rest = append(splitRawPathSegments(target), rest...)
			}
			continue
		}

		if !fi.IsDir() && len(rest) > 0 {
			return "", fmt.Errorf("path component %s is not a directory", candidate)
		}
		cur = candidate
	}
	return filepath.Clean(cur), nil
}

// isSameStateFile reports whether two resolved state paths refer to the same
// canonical storage location (covering symlinks, unclean segments, and case-insensitive
// filesystem aliases, without conflating distinct-named hard links broken by atomic rename).
func isSameStateFile(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, errA := resolveStatePath(a)
	if errA != nil {
		return false
	}
	cb, errB := resolveStatePath(b)
	if errB != nil {
		return false
	}
	if ca == cb {
		return true
	}
	dirA, errDA := os.Stat(filepath.Dir(ca))
	dirB, errDB := os.Stat(filepath.Dir(cb))
	if errDA != nil || errDB != nil || !os.SameFile(dirA, dirB) {
		return false
	}
	baseA, baseB := filepath.Base(ca), filepath.Base(cb)
	if baseA == baseB {
		return true
	}
	if strings.EqualFold(baseA, baseB) {
		fiA, errFA := os.Stat(ca)
		fiB, errFB := os.Stat(cb)
		if errFA == nil && errFB == nil && os.SameFile(fiA, fiB) {
			return true
		}
	}
	return false
}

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
