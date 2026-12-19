package store

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordUsageMonotonicWeekAndSortedBuckets(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	sunday := time.Date(2026, 12, 20, 23, 55, 0, 0, loc)
	monday := time.Date(2026, 12, 21, 0, 10, 0, 0, loc)
	sundayWeekStart, _ := WeekBounds(sunday)
	mondayWeekStart, _ := WeekBounds(monday)

	st, clock := newTestStore(t, monday)
	mult := DefaultMultiplierUnits
	created, _, err := st.CreateToken(CreateTokenInput{Name: "Alice", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// 1. Monday $10 call (gpt-4.1 = $2/1M input => 5,000,000 input tokens).
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 5_000_000})

	// 2. Late / clock-stepped Sunday $6 call (3,000,000 input tokens) arrives AFTER Monday is active.
	*clock = sunday
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 3_000_000})
	*clock = monday

	// Monday quota MUST remain $10 (never regressed to $0 or $6).
	detail, err := st.TokenDetail(created.TokenID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if detail.Quota.WeekStart != mondayWeekStart || detail.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("expected monday quota $10 at %d, got used=%d week=%d", mondayWeekStart, detail.Quota.UsedMicroUSD, detail.Quota.WeekStart)
	}

	// Previous week daily spend should capture Sunday's $6 (day index 6).
	st.mu.RLock()
	prev := cloneWeeklyHistory(st.previousWeek)
	buckets := st.buckets[created.TokenID]
	st.mu.RUnlock()
	if prev == nil || prev.WeekStart != sundayWeekStart || prev.DailyMicroUSD[6] != 6_000_000 {
		t.Fatalf("expected previousWeek Sunday daily=$6, got %+v", prev)
	}
	if len(buckets) != 2 || !(buckets[0].StartTS < buckets[1].StartTS) {
		t.Fatalf("expected 2 strictly sorted buckets (Sunday < Monday), got %+v", buckets)
	}

	// 7-day QueryUsage must show both buckets totaling $16.
	rep := st.QueryUsage(created.TokenID, monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(rep.Keys) != 1 || rep.Keys[0].CostMicroUSD != 16_000_000 {
		t.Fatalf("expected $16 across Sunday+Monday buckets, got %+v", rep.Keys)
	}

	// Persist and reload: Monday quota must STILL be $10 and buckets sorted ($16).
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return monday })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: st.statePath}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	detailReload, _ := reloaded.TokenDetail(created.TokenID)
	if detailReload.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("reloaded monday quota expected $10, got %d", detailReload.Quota.UsedMicroUSD)
	}
	repReload := reloaded.QueryUsage(created.TokenID, monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
	if len(repReload.Keys) != 1 || repReload.Keys[0].CostMicroUSD != 16_000_000 {
		t.Fatalf("reloaded 7d buckets expected $16, got %+v", repReload.Keys)
	}
}

func TestConfigureEquivalentPathSpellingsPreserveUnflushedUsage(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, loc)
	baseDir := t.TempDir()
	realDir := filepath.Join(baseDir, "real")
	subDir := filepath.Join(realDir, "sub")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	linkDir := filepath.Join(baseDir, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	origPath := filepath.Join(realDir, "state.json")
	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: origPath}); err != nil {
		t.Fatalf("configure orig: %v", err)
	}
	mult := DefaultMultiplierUnits
	created, _, err := st.CreateToken(CreateTokenInput{Name: "Alice", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Record $10 unflushed usage (gpt-4.1 = $2/1M input => 5,000,000 tokens).
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 5_000_000})

	aliases := []string{
		realDir + "/sub/../state.json",
		realDir + "/./state.json",
		realDir + "//state.json",
		filepath.Join(linkDir, "state.json"),
	}
	for _, alias := range aliases {
		if err := st.Configure(PluginConfig{Enabled: true, StateFile: alias}); err != nil {
			t.Fatalf("configure alias %q: %v", alias, err)
		}
		detail, err := st.TokenDetail(created.TokenID)
		if err != nil {
			t.Fatalf("detail after alias %q: %v", alias, err)
		}
		if detail.Quota.UsedMicroUSD != 10_000_000 {
			t.Fatalf("alias %q dropped unflushed usage: expected $10, got %d", alias, detail.Quota.UsedMicroUSD)
		}
	}

	// Record $1 more (500,000 tokens), PersistNow, reload from origPath -> must be $11.
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 500_000})
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return now })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: origPath}); err != nil {
		t.Fatalf("reload orig: %v", err)
	}
	detailReload, _ := reloaded.TokenDetail(created.TokenID)
	if detailReload.Quota.UsedMicroUSD != 11_000_000 {
		t.Fatalf("reloaded quota expected $11, got %d", detailReload.Quota.UsedMicroUSD)
	}
}

func TestV1PreviousWeekArchiveMigrationFlagsUncertainOverlapAndVerifiesCleanItems(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	monday := time.Date(2026, 12, 21, 10, 0, 0, 0, loc)
	prevWeekStart, _ := WeekBounds(monday.Add(-24 * time.Hour))
	prevBucketTS := (monday.Add(-36*time.Hour).Unix() / BucketSeconds) * BucketSeconds

	dir := t.TempDir()
	stateFile := filepath.Join(dir, "v1-prev-week.json")

	hA, _ := HashKey("cpa_prev_arch_alice_1111111")
	hB, _ := HashKey("cpa_prev_arch_bob_222222222")
	hC, _ := HashKey("cpa_prev_arch_carol_3333333")

	v1State := PersistedState{
		Version:   1,
		NextSeqID: 4,
		Settings:  defaultSettings(),
		Tokens: []TokenRecord{
			{ID: "alice", SeqID: 1, Name: "Alice", Status: TokenStatusActive, Revision: 1, KeyHash: hA, MultiplierUnits: DefaultMultiplierUnits, CreatedAt: monday.Add(-72 * time.Hour), UpdatedAt: monday},
			{ID: "bob", SeqID: 2, Name: "Bob", Status: TokenStatusActive, Revision: 1, KeyHash: hB, MultiplierUnits: DefaultMultiplierUnits, CreatedAt: monday.Add(-72 * time.Hour), UpdatedAt: monday},
			{ID: "carol", SeqID: 3, Name: "Carol", Status: TokenStatusActive, Revision: 1, KeyHash: hC, MultiplierUnits: DefaultMultiplierUnits, CreatedAt: monday.Add(-72 * time.Hour), UpdatedAt: monday},
		},
		PreviousWeek: &WeeklyHistory{
			WeekStart:     prevWeekStart,
			DailyMicroUSD: [7]int64{0, 0, 0, 0, 0, 10_000_000, 0},
			LegacyWeekly: []LegacyWeeklyUsageItem{
				{TokenID: "alice", SeqID: 1, TokenName: "Alice", WeekStart: prevWeekStart, Source: "unattributed", Requests: 1, InputTokens: 100000, CostMicroUSD: 10_000_000},
				{TokenID: "bob", SeqID: 2, TokenName: "Bob", WeekStart: prevWeekStart, Source: "unattributed", Requests: 2, InputTokens: 150000, CostMicroUSD: 15_000_000},
				{TokenID: "carol", SeqID: 3, TokenName: "Carol", WeekStart: prevWeekStart, Source: "legacy_migration", Requests: 3, InputTokens: 120000, CostMicroUSD: 12_000_000},
			},
		},
		Buckets: map[string][]*TimeBucket{
			"alice": {{StartTS: prevBucketTS, Total: 1, Success: 1, InputTokens: 100000, CostMicroUSD: 10_000_000}},
			"carol": {{StartTS: prevBucketTS, Total: 1, Success: 1, InputTokens: 40000, CostMicroUSD: 4_000_000}},
		},
		UpdatedAt: monday,
	}
	raw, err := json.Marshal(v1State)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(stateFile, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return monday })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("configure v1 prev-week: %v", err)
	}

	verify := func(label string, target *Store) {
		rep := target.QueryUsage("", monday.Add(-7*24*time.Hour).Unix(), monday.Unix())
		byTok := make(map[string]LegacyWeeklyUsageItem, len(rep.LegacyWeekly))
		for _, it := range rep.LegacyWeekly {
			byTok[it.TokenID] = it
		}
		a, okA := byTok["alice"]
		if !okA || !a.OverlapUncertain || a.OverlapBucketCostMicroUSD != 10_000_000 {
			t.Fatalf("%s: alice expected OverlapUncertain=true OverlapBucketCost=$10, got %+v", label, a)
		}
		b, okB := byTok["bob"]
		if !okB || b.OverlapUncertain || b.OverlapBucketCostMicroUSD != 0 {
			t.Fatalf("%s: bob (no buckets) expected verified OverlapUncertain=false, got %+v", label, b)
		}
		c, okC := byTok["carol"]
		if !okC || c.OverlapUncertain || c.OverlapBucketCostMicroUSD != 0 {
			t.Fatalf("%s: carol (legacy_migration) expected verified OverlapUncertain=false, got %+v", label, c)
		}
	}

	verify("migrated-live", st)
	if err := st.PersistNow(); err != nil {
		t.Fatalf("persist v2: %v", err)
	}

	// Verify disk persisted ProvenanceVersion == stateVersion and survives reload verbatim.
	diskRaw, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read disk: %v", err)
	}
	var diskState PersistedState
	if err := json.Unmarshal(diskRaw, &diskState); err != nil {
		t.Fatalf("unmarshal disk: %v", err)
	}
	if diskState.Version != stateVersion || diskState.PreviousWeek == nil || diskState.PreviousWeek.ProvenanceVersion != stateVersion {
		t.Fatalf("expected disk Version=%d ProvenanceVersion=%d, got v=%d prev=%+v", stateVersion, stateVersion, diskState.Version, diskState.PreviousWeek)
	}

	reloaded := NewStore()
	reloaded.SetClock(func() time.Time { return monday })
	if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: stateFile}); err != nil {
		t.Fatalf("reload v2: %v", err)
	}
	verify("reloaded-v2", reloaded)
}

func TestConfigureNonExistentSymlinkParentTraversalPreservesPOSIXTarget(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, loc)
	baseDir := t.TempDir()

	lexDir := filepath.Join(baseDir, "lex")
	realDir := filepath.Join(baseDir, "real")
	realSub := filepath.Join(realDir, "sub")
	if err := os.MkdirAll(lexDir, 0o700); err != nil {
		t.Fatalf("mkdir lex: %v", err)
	}
	if err := os.MkdirAll(realSub, 0o700); err != nil {
		t.Fatalf("mkdir real/sub: %v", err)
	}

	// Create an unrelated valid state file in lex/state.json containing a token.
	unrelatedPath := filepath.Join(lexDir, "state.json")
	seed := NewStore()
	seed.SetClock(func() time.Time { return now })
	if err := seed.Configure(PluginConfig{Enabled: true, StateFile: unrelatedPath}); err != nil {
		t.Fatalf("seed configure: %v", err)
	}
	mult := DefaultMultiplierUnits
	_, unrelatedKey, err := seed.CreateToken(CreateTokenInput{Name: "Unrelated", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("seed create token: %v", err)
	}

	// Symlink lex/link -> real/sub; lex/link/../state.json MUST resolve to real/state.json (non-existent),
	// NEVER lexically collapsed to lex/state.json!
	linkPath := filepath.Join(lexDir, "link")
	if err := os.Symlink(realSub, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	rawTarget := linkPath + "/../state.json"
	if _, err := os.Stat(rawTarget); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist before Configure, got err=%v", rawTarget, err)
	}

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: rawTarget}); err != nil {
		t.Fatalf("configure symlink/.. non-existent target: %v", err)
	}

	// Must have initialized an EMPTY state in real/state.json, NOT loaded unrelated lex/state.json.
	if quotas, _ := st.ListQuotas(); len(quotas) != 0 {
		t.Fatalf("expected 0 tokens in new real/state.json, mistakenly loaded %d token(s): %+v", len(quotas), quotas)
	}
	expectedReal, err := resolveStatePath(filepath.Join(realDir, "state.json"))
	if err != nil {
		t.Fatalf("resolve expected real: %v", err)
	}
	if st.statePath != expectedReal {
		t.Fatalf("expected statePath=%q, got %q", expectedReal, st.statePath)
	}
	if _, err := os.Stat(expectedReal); err != nil {
		t.Fatalf("expected new state file created at %q, got err=%v", expectedReal, err)
	}
	hdr := http.Header{"Authorization": []string{"Bearer " + unrelatedKey}}
	if auth := st.Authenticate("POST", "/v1/chat/completions", hdr, nil, nil); auth.Allowed {
		t.Fatalf("unrelated key from lex/state.json must NOT authenticate against real/state.json")
	}

	// Symlink loop, '..' through a non-existent dir, trailing '.' / '..', and non-directory intermediates must all error cleanly.
	loopA := filepath.Join(baseDir, "loopA")
	loopB := filepath.Join(baseDir, "loopB")
	_ = os.Symlink(loopB, loopA)
	_ = os.Symlink(loopA, loopB)
	fileLink := filepath.Join(lexDir, "file-link")
	_ = os.Symlink(unrelatedPath, fileLink)
	badTargetLink := filepath.Join(lexDir, "bad-dot-target")
	_ = os.Symlink(unrelatedPath+"/.", badTargetLink)
	badPaths := []string{
		filepath.Join(loopA, "state.json"),
		realDir + "/missing_dir/../state.json",
		unrelatedPath + "/child/state.json",
		unrelatedPath + "/.",
		unrelatedPath + "/",
		fileLink + "/.",
		fileLink + "/./child",
		badTargetLink,
		realDir + "/.",
		realDir + "/..",
	}
	for _, bp := range badPaths {
		if err := st.Configure(PluginConfig{Enabled: true, StateFile: bp}); err == nil {
			t.Fatalf("expected error configuring invalid path %q, got nil", bp)
		}
	}
	if st.statePath != expectedReal {
		t.Fatalf("failed Configure must preserve existing statePath %q, got %q", expectedReal, st.statePath)
	}
}

type fakeFileInfo struct {
	name string
	mode os.FileMode
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return nil }

func TestResolveStatePathWindowsSeparatorEquivalence(t *testing.T) {
	isWinSep := func(c byte) bool { return c == '\\' || c == '/' }
	winVol := func(p string) string {
		if len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' {
			return p[:2]
		}
		if len(p) >= 2 && isWinSep(p[0]) && isWinSep(p[1]) {
			// UNC \\server\share
			rest := p[2:]
			i := 0
			for i < len(rest) && !isWinSep(rest[i]) {
				i++
			}
			if i == 0 || i >= len(rest) {
				return ""
			}
			j := i + 1
			for j < len(rest) && !isWinSep(rest[j]) {
				j++
			}
			if j == i+1 {
				return ""
			}
			return p[:2+j]
		}
		return ""
	}

	dirs := map[string]bool{
		`C:\review`:          true,
		`C:\review\lex`:      true,
		`C:\review\real`:     true,
		`C:\review\real\sub`: true,
	}
	files := map[string]bool{
		`C:\review\lex\state.json`: true,
	}
	links := map[string]string{
		`C:\review\lex\link`:     `\??\C:\review\real\sub`,
		`C:\review\lex\rel-link`: `../real/sub`,
	}

	env := pathResolveEnv{
		sep:        '\\',
		isWindows:  true,
		isSep:      isWinSep,
		volumeName: winVol,
		getwd:      func() (string, error) { return `C:\review`, nil },
		evalSymlinks: func(p string) (string, error) {
			return p, nil
		},
		abs: func(p string) (string, error) {
			if strings.EqualFold(p, "C:.") {
				return `C:\review`, nil
			}
			return p, nil
		},
		lstat: func(p string) (os.FileInfo, error) {
			if _, ok := links[p]; ok {
				return fakeFileInfo{name: p, mode: os.ModeSymlink}, nil
			}
			if dirs[p] {
				return fakeFileInfo{name: p, mode: os.ModeDir}, nil
			}
			if files[p] {
				return fakeFileInfo{name: p, mode: 0o600}, nil
			}
			return nil, os.ErrNotExist
		},
		readlink: func(p string) (string, error) {
			if target, ok := links[p]; ok {
				return target, nil
			}
			return "", os.ErrNotExist
		},
	}

	// All equivalent Windows separator/case/relative spellings crossing lex\link\..\state.json
	// MUST resolve identically to C:\review\real\state.json (NEVER C:\review\lex\state.json!).
	equivalents := []string{
		`C:\review\lex\link\..\state.json`,
		`C:/review/lex/link/../state.json`,
		`c:/review/lex/link/../state.json`,
		`C:\review/lex\link/../state.json`,
		`C:/review/lex/rel-link/../state.json`,
		`C:\review\lex\rel-link\..\state.json`,
		`lex/link/../state.json`,
		`lex\link\..\state.json`,
		`/review/lex/link/../state.json`,
		`\review\lex\link\..\state.json`,
		`C:lex/link/../state.json`,
	}
	const want = `C:\review\real\state.json`
	for _, raw := range equivalents {
		got, err := resolveStatePathWith(raw, env)
		if err != nil {
			t.Fatalf("resolveStatePathWith(%q) unexpected error: %v", raw, err)
		}
		if got != want {
			t.Fatalf("resolveStatePathWith(%q) = %q, want %q", raw, got, want)
		}
	}

	// Forward-slash trailing separator, trailing '.', non-existent '..' traversal, and file-as-dir must fail.
	invalid := []string{
		`C:/review/real/state.json/`,
		`C:\review\real\state.json\`,
		`C:/review/lex/state.json/.`,
		`C:\review\lex\state.json\.`,
		`C:/review/real/missing/../state.json`,
		`C:/review/lex/state.json/child/state.json`,
	}
	for _, raw := range invalid {
		if got, err := resolveStatePathWith(raw, env); err == nil {
			t.Fatalf("resolveStatePathWith(%q) expected error, got %q", raw, got)
		}
	}
}

func TestConfigureFilesystemEquivalentFilenamesPreserveUnflushedUsage(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 17, 0, 0, 0, loc)
	dir := t.TempDir()

	// NFC ("caf\u00e9.json") vs NFD ("cafe\u0301.json"): visually identical, strings.EqualFold == false.
	nfcPath := filepath.Join(dir, "caf\u00e9.json")
	nfdPath := filepath.Join(dir, "cafe\u0301.json")

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: nfcPath}); err != nil {
		t.Fatalf("configure NFC: %v", err)
	}
	mult := DefaultMultiplierUnits
	created, _, err := st.CreateToken(CreateTokenInput{Name: "Alice", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Add an extra symlink in the same directory pointing to the state file to verify
	// Lstat directory-entry counting is not fooled by same-directory symlinks.
	sameDirSymlink := filepath.Join(dir, "alias-link.json")
	if err := os.Symlink(nfcPath, sameDirSymlink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Record $10 unflushed usage (gpt-4.1 = $2/1M input => 5,000,000 tokens).
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 5_000_000})

	// If the host filesystem treats NFC/NFD as the same file (e.g. macOS APFS/HFS+),
	// reconfiguring with the NFD spelling MUST preserve the unflushed $10.
	fiNFC, errNFC := os.Lstat(nfcPath)
	fiNFD, errNFD := os.Lstat(nfdPath)
	if errNFC == nil && errNFD == nil && os.SameFile(fiNFC, fiNFD) {
		if !isSameStateFile(nfcPath, nfdPath) {
			t.Fatalf("expected isSameStateFile(NFC, NFD) == true on normalizing host volume")
		}
		if err := st.Configure(PluginConfig{Enabled: true, StateFile: nfdPath}); err != nil {
			t.Fatalf("configure NFD alias: %v", err)
		}
		detail, err := st.TokenDetail(created.TokenID)
		if err != nil {
			t.Fatalf("detail after NFD reconfigure: %v", err)
		}
		if detail.Quota.UsedMicroUSD != 10_000_000 {
			t.Fatalf("NFD alias dropped unflushed usage: expected $10, got %d", detail.Quota.UsedMicroUSD)
		}

		// Record $2 more (1,000,000 tokens), PersistNow, reload from NFC spelling -> must be $12!
		st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 1_000_000})
		if err := st.PersistNow(); err != nil {
			t.Fatalf("persist: %v", err)
		}
		reloaded := NewStore()
		reloaded.SetClock(func() time.Time { return now })
		if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: nfcPath}); err != nil {
			t.Fatalf("reload NFC: %v", err)
		}
		detailReload, _ := reloaded.TokenDetail(created.TokenID)
		if detailReload.Quota.UsedMicroUSD != 12_000_000 {
			t.Fatalf("reloaded NFC quota expected $12, got %d", detailReload.Quota.UsedMicroUSD)
		}
	}

	// Distinct hard-linked directory entry in the same directory MUST NOT be classified as same file.
	hardLinkPath := filepath.Join(dir, "hardlink-copy.json")
	if err := os.Link(nfcPath, hardLinkPath); err == nil {
		id, err := classifyStateFileIdentity(nfcPath, hardLinkPath)
		if err != nil || id != stateFileDifferent {
			t.Fatalf("expected distinct hard-linked directory entries to be stateFileDifferent, got id=%v err=%v", id, err)
		}
	}
}

func TestConfigureAliasAlongsideHardlinkBackupAndUnreadableDir(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 18, 0, 0, 0, loc)
	dir := t.TempDir()

	origPath := filepath.Join(dir, "state.json")
	upperPath := filepath.Join(dir, "STATE.JSON")
	backupPath := filepath.Join(dir, "backup.json")
	upperBackupPath := filepath.Join(dir, "BACKUP.JSON")

	st := NewStore()
	st.SetClock(func() time.Time { return now })
	if err := st.Configure(PluginConfig{Enabled: true, StateFile: origPath}); err != nil {
		t.Fatalf("configure orig: %v", err)
	}
	mult := DefaultMultiplierUnits
	created, _, err := st.CreateToken(CreateTokenInput{Name: "Alice", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Create a third hard-linked backup in the SAME directory BEFORE recording usage and testing aliases.
	if err := os.Link(origPath, backupPath); err != nil {
		t.Fatalf("create hardlink backup: %v", err)
	}
	if id, err := classifyStateFileIdentity(origPath, backupPath); err != nil || id != stateFileDifferent {
		t.Fatalf("expected literal hardlink backup to be stateFileDifferent, got id=%v err=%v", id, err)
	}

	// Record $10 unflushed usage on state.json (gpt-4.1 = $2/1M input => 5,000,000 tokens).
	st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 5_000_000})

	fiOrig, errOrig := os.Lstat(origPath)
	fiUpper, errUpper := os.Lstat(upperPath)
	if errOrig == nil && errUpper == nil && os.SameFile(fiOrig, fiUpper) {
		// With backup.json sharing the inode, STATE.JSON must be classified uncertain (never false Different!).
		if id, err := classifyStateFileIdentity(origPath, upperPath); err != nil || id != stateFileUncertain {
			t.Fatalf("expected STATE.JSON alongside hardlink backup to be stateFileUncertain, got id=%v err=%v", id, err)
		}
		// Configure(STATE.JSON) must resolve via atomic flush + re-stat and preserve $10!
		if err := st.Configure(PluginConfig{Enabled: true, StateFile: upperPath}); err != nil {
			t.Fatalf("configure STATE.JSON alongside backup: %v", err)
		}
		detail, err := st.TokenDetail(created.TokenID)
		if err != nil {
			t.Fatalf("detail after STATE.JSON: %v", err)
		}
		if detail.Quota.UsedMicroUSD != 10_000_000 {
			t.Fatalf("STATE.JSON alongside hardlink backup dropped usage: expected $10, got %d", detail.Quota.UsedMicroUSD)
		}

		// Record $2 more -> PersistNow -> reload from origPath -> must be $12!
		st.RecordUsage(created.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 1_000_000})
		if err := st.PersistNow(); err != nil {
			t.Fatalf("persist: %v", err)
		}
		reloaded := NewStore()
		reloaded.SetClock(func() time.Time { return now })
		if err := reloaded.Configure(PluginConfig{Enabled: true, StateFile: origPath}); err != nil {
			t.Fatalf("reload orig: %v", err)
		}
		detailReload, _ := reloaded.TokenDetail(created.TokenID)
		if detailReload.Quota.UsedMicroUSD != 12_000_000 {
			t.Fatalf("reloaded orig expected $12, got %d", detailReload.Quota.UsedMicroUSD)
		}

		// Switching to BACKUP.JSON (alias of the distinct hardlink backup) MUST switch to the $0 backup
		// while preserving $12 on state.json!
		if err := st.Configure(PluginConfig{Enabled: true, StateFile: upperBackupPath}); err != nil {
			t.Fatalf("configure BACKUP.JSON: %v", err)
		}
		detailBackup, _ := st.TokenDetail(created.TokenID)
		if detailBackup.Quota.UsedMicroUSD != 0 {
			t.Fatalf("expected independent backup.json to have $0 used, got %d", detailBackup.Quota.UsedMicroUSD)
		}
		if err := st.Configure(PluginConfig{Enabled: true, StateFile: origPath}); err != nil {
			t.Fatalf("switch back to orig: %v", err)
		}
		detailBack, _ := st.TokenDetail(created.TokenID)
		if detailBack.Quota.UsedMicroUSD != 12_000_000 {
			t.Fatalf("expected orig state.json to retain $12, got %d", detailBack.Quota.UsedMicroUSD)
		}

		// Unreadable (searchable+writable 0300, ReadDir fails with EACCES) directory must still preserve usage on alias reconfigure.
		noListDir := filepath.Join(dir, "nolist")
		if err := os.MkdirAll(noListDir, 0o700); err != nil {
			t.Fatalf("mkdir nolist: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(noListDir, 0o700) })
		nlOrig := filepath.Join(noListDir, "state.json")
		nlUpper := filepath.Join(noListDir, "STATE.JSON")
		stNL := NewStore()
		stNL.SetClock(func() time.Time { return now })
		if err := stNL.Configure(PluginConfig{Enabled: true, StateFile: nlOrig}); err != nil {
			t.Fatalf("configure nolist orig: %v", err)
		}
		nlTok, _, err := stNL.CreateToken(CreateTokenInput{Name: "Bob", MultiplierUnits: &mult})
		if err != nil {
			t.Fatalf("create bob: %v", err)
		}
		stNL.RecordUsage(nlTok.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 5_000_000})
		if err := os.Chmod(noListDir, 0o300); err == nil {
			if _, rdErr := os.ReadDir(noListDir); rdErr != nil {
				if err := stNL.Configure(PluginConfig{Enabled: true, StateFile: nlUpper}); err != nil {
					t.Fatalf("configure alias in unreadable dir: %v", err)
				}
				detNL, _ := stNL.TokenDetail(nlTok.TokenID)
				if detNL.Quota.UsedMicroUSD != 10_000_000 {
					t.Fatalf("alias in unreadable dir dropped usage: expected $10, got %d", detNL.Quota.UsedMicroUSD)
				}
			}
			_ = os.Chmod(noListDir, 0o700)
		}
	}
}
