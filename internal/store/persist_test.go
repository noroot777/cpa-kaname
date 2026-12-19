package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteStateFileDoesNotClobberSiblingTmpFileOrSymlink(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 16, 19, 0, 0, 0, loc)
	dir := t.TempDir()

	pathA := filepath.Join(dir, "state.json")
	pathB := pathA + ".tmp"

	// 1. Store A on state.json (Alice) and Store B on state.json.tmp (Bob).
	stA := NewStore()
	stA.SetClock(func() time.Time { return now })
	if err := stA.Configure(PluginConfig{Enabled: true, StateFile: pathA}); err != nil {
		t.Fatalf("configure A: %v", err)
	}
	mult := DefaultMultiplierUnits
	alice, _, err := stA.CreateToken(CreateTokenInput{Name: "Alice", MultiplierUnits: &mult})
	if err != nil {
		t.Fatalf("create Alice: %v", err)
	}

	stB := NewStore()
	stB.SetClock(func() time.Time { return now })
	if err := stB.Configure(PluginConfig{Enabled: true, StateFile: pathB}); err != nil {
		t.Fatalf("configure B: %v", err)
	}
	if _, _, err := stB.CreateToken(CreateTokenInput{Name: "Bob", MultiplierUnits: &mult}); err != nil {
		t.Fatalf("create Bob: %v", err)
	}

	// Record $10 unflushed usage on A, then switch A to state.json.tmp (pathB).
	stA.RecordUsage(alice.TokenID, "", "gpt-4.1", false, UsageDetail{InputTokens: 5_000_000})
	if err := stA.Configure(PluginConfig{Enabled: true, StateFile: pathB}); err != nil {
		t.Fatalf("switch A -> state.json.tmp: %v", err)
	}

	// Candidate state.json.tmp MUST still exist on disk and reload Bob cleanly.
	if _, err := os.Stat(pathB); err != nil {
		t.Fatalf("state.json.tmp vanished after Configure switch: %v", err)
	}
	reloadedB := NewStore()
	reloadedB.SetClock(func() time.Time { return now })
	if err := reloadedB.Configure(PluginConfig{Enabled: true, StateFile: pathB}); err != nil {
		t.Fatalf("reload state.json.tmp: %v", err)
	}
	quotasB, _ := reloadedB.ListQuotas()
	if len(quotasB) != 1 || quotasB[0].Name != "Bob" {
		t.Fatalf("expected Bob preserved on state.json.tmp after restart, got %+v", quotasB)
	}

	// Original state.json MUST also still have Alice with her $10 usage flushed.
	reloadedA := NewStore()
	reloadedA.SetClock(func() time.Time { return now })
	if err := reloadedA.Configure(PluginConfig{Enabled: true, StateFile: pathA}); err != nil {
		t.Fatalf("reload state.json: %v", err)
	}
	detA, err := reloadedA.TokenDetail(alice.TokenID)
	if err != nil || detA.Quota.UsedMicroUSD != 10_000_000 {
		t.Fatalf("expected Alice $10 preserved on state.json, got det=%+v err=%v", detA, err)
	}

	// 2. Pre-existing symlink named "<target>.tmp" pointing to another file must never be
	// followed, truncated, renamed away, or removed even on PersistNow or rename failure.
	symDir := filepath.Join(dir, "sym")
	if err := os.MkdirAll(symDir, 0o700); err != nil {
		t.Fatalf("mkdir sym: %v", err)
	}
	targetPath := filepath.Join(symDir, "primary.json")
	otherPath := filepath.Join(symDir, "protected.json")
	const protectedContent = `{"sentinel":"keep-me"}`
	if err := os.WriteFile(otherPath, []byte(protectedContent), 0o600); err != nil {
		t.Fatalf("write protected: %v", err)
	}
	tmpSymlink := targetPath + ".tmp"
	if err := os.Symlink(otherPath, tmpSymlink); err != nil {
		t.Fatalf("symlink .tmp: %v", err)
	}
	stSym := NewStore()
	stSym.SetClock(func() time.Time { return now })
	if err := stSym.Configure(PluginConfig{Enabled: true, StateFile: targetPath}); err != nil {
		t.Fatalf("configure primary: %v", err)
	}
	if _, _, err := stSym.CreateToken(CreateTokenInput{Name: "Carol", MultiplierUnits: &mult}); err != nil {
		t.Fatalf("create Carol: %v", err)
	}
	gotProtected, err := os.ReadFile(otherPath)
	if err != nil || string(gotProtected) != protectedContent {
		t.Fatalf("protected symlink target was modified: %q err=%v", string(gotProtected), err)
	}
	if fi, err := os.Lstat(tmpSymlink); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("pre-existing .tmp symlink was removed or replaced: fi=%v err=%v", fi, err)
	}

	// 3. On rename failure (target replaced by non-empty dir), only the exclusively created
	// temp file is cleaned up; pre-existing .tmp symlink remains and no stray temp files leak.
	if err := os.Remove(targetPath); err != nil {
		t.Fatalf("remove target: %v", err)
	}
	if err := os.Mkdir(targetPath, 0o700); err != nil {
		t.Fatalf("mkdir blocking target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(targetPath, "block"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write block: %v", err)
	}
	if err := writeStateFile(targetPath, PersistedState{Version: stateVersion}); err == nil {
		t.Fatalf("expected rename failure when target is non-empty directory")
	}
	if fi, err := os.Lstat(tmpSymlink); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("rename failure deleted pre-existing .tmp symlink: fi=%v err=%v", fi, err)
	}
	entries, err := os.ReadDir(symDir)
	if err != nil {
		t.Fatalf("readdir sym: %v", err)
	}
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), ".cpa-kaname-state-") {
			t.Fatalf("leaked temporary working file after rename failure: %s", ent.Name())
		}
	}
}
