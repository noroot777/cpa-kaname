package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const maxSymlinkResolutions = 40

type pathResolveEnv struct {
	sep          byte
	isWindows    bool
	isSep        func(byte) bool
	volumeName   func(string) string
	getwd        func() (string, error)
	lstat        func(string) (os.FileInfo, error)
	readlink     func(string) (string, error)
	evalSymlinks func(string) (string, error)
	abs          func(string) (string, error)
}

func osPathResolveEnv() pathResolveEnv {
	return pathResolveEnv{
		sep:          byte(os.PathSeparator),
		isWindows:    runtime.GOOS == "windows",
		isSep:        os.IsPathSeparator,
		volumeName:   filepath.VolumeName,
		getwd:        os.Getwd,
		lstat:        os.Lstat,
		readlink:     os.Readlink,
		evalSymlinks: filepath.EvalSymlinks,
		abs:          filepath.Abs,
	}
}

// splitRawPathSegmentsWith splits p on every separator recognized by isSep without
// lexically collapsing "." or ".." so component-by-component traversal preserves
// exact symlink + ".." semantics and trailing directory indicators.
func splitRawPathSegmentsWith(p string, isSep func(byte) bool) (segs []string, trailingSep bool) {
	if len(p) > 0 && isSep(p[len(p)-1]) {
		trailingSep = true
	}
	start := 0
	for i := 0; i <= len(p); i++ {
		if i == len(p) || isSep(p[i]) {
			if i > start {
				segs = append(segs, p[start:i])
			}
			start = i + 1
		}
	}
	return segs, trailingSep
}

func normalizeWindowsExtendedPrefix(p string) string {
	// Windows os.Readlink commonly returns \??\C:\... or \\?\C:\...; strip the extended
	// drive prefix so canonical paths match regular C:\... / C:/... spellings.
	if len(p) >= 6 && (strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\??\`)) && p[5] == ':' {
		return p[4:]
	}
	return p
}

func isRootPathWith(cur string, env pathResolveEnv) bool {
	vol := env.volumeName(cur)
	rest := cur[len(vol):]
	return len(rest) == 1 && env.isSep(rest[0])
}

func joinPathSegWith(cur, seg string, env pathResolveEnv) string {
	if cur == "" {
		return seg
	}
	if env.isSep(cur[len(cur)-1]) {
		return cur + seg
	}
	return cur + string(env.sep) + seg
}

func parentDirWith(cur string, env pathResolveEnv) string {
	if isRootPathWith(cur, env) {
		return cur
	}
	vol := env.volumeName(cur)
	rest := cur[len(vol):]
	for len(rest) > 1 && env.isSep(rest[len(rest)-1]) {
		rest = rest[:len(rest)-1]
	}
	lastSep := -1
	for i := len(rest) - 1; i >= 0; i-- {
		if env.isSep(rest[i]) {
			lastSep = i
			break
		}
	}
	if lastSep <= 0 {
		return vol + string(env.sep)
	}
	return vol + rest[:lastSep]
}

func normalizeCanonicalRoot(vol string, env pathResolveEnv) string {
	if env.isWindows {
		// Normalize any forward slashes in UNC volume names (e.g. //server/share -> \\server\share)
		// and uppercase Windows drive letters (e.g. c: -> C:).
		b := make([]byte, len(vol))
		for i := 0; i < len(vol); i++ {
			if env.isSep(vol[i]) {
				b[i] = env.sep
			} else {
				b[i] = vol[i]
			}
		}
		if len(b) == 2 && b[1] == ':' && b[0] >= 'a' && b[0] <= 'z' {
			b[0] -= 'a' - 'A'
		}
		vol = string(b)
	}
	return vol + string(env.sep)
}

func canonicalizeSeparatorOnly(p string, env pathResolveEnv) string {
	if !env.isWindows {
		return p
	}
	b := make([]byte, len(p))
	for i := 0; i < len(p); i++ {
		if env.isSep(p[i]) {
			b[i] = env.sep
		} else {
			b[i] = p[i]
		}
	}
	if len(b) >= 2 && b[1] == ':' && b[0] >= 'a' && b[0] <= 'z' {
		b[0] -= 'a' - 'A'
	}
	return string(b)
}

// resolveStatePath resolves raw to a canonical absolute file path following
// component-by-component traversal across all separators supported by the OS
// (both '/' and '\' on Windows, '/' on POSIX). Symlinks along existing prefixes
// are expanded BEFORE resolving subsequent ".." segments, "." is preserved during
// traversal so invalid file-as-directory paths (e.g. state.json/.) fail, and
// non-existent trailing segments are appended without collapsing ".." across
// symlinks or missing directories.
func resolveStatePath(raw string) (string, error) {
	return resolveStatePathWith(raw, osPathResolveEnv())
}

func resolveStatePathWith(raw string, env pathResolveEnv) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		p = DefaultPluginConfig().StateFile
	}
	if env.isWindows {
		p = normalizeWindowsExtendedPrefix(p)
	}
	if len(p) > 0 && env.isSep(p[len(p)-1]) {
		return "", fmt.Errorf("state file path must not end with separator: %q", raw)
	}

	vol := env.volumeName(p)
	afterVol := p[len(vol):]
	hasRootSep := len(afterVol) > 0 && env.isSep(afterVol[0])

	var cur string
	var rest []string
	var trailingSep bool
	switch {
	case vol != "" && hasRootSep:
		// Absolute path with volume (Windows C:\..., C:/..., \\server\share\...).
		cur = normalizeCanonicalRoot(vol, env)
		rest, trailingSep = splitRawPathSegmentsWith(afterVol, env.isSep)
	case vol == "" && hasRootSep:
		// POSIX absolute (/...) or Windows drive-rooted (\..., /...).
		rootVol := ""
		if env.isWindows {
			wd, err := env.getwd()
			if err != nil {
				return "", fmt.Errorf("resolve working directory: %w", err)
			}
			rootVol = env.volumeName(wd)
		}
		cur = normalizeCanonicalRoot(rootVol, env)
		rest, trailingSep = splitRawPathSegmentsWith(afterVol, env.isSep)
	case vol != "" && !hasRootSep:
		// Windows drive-relative path (e.g. C:foo\bar).
		baseDir, err := env.abs(vol + ".")
		if err != nil {
			return "", fmt.Errorf("resolve drive directory %s: %w", vol, err)
		}
		if resolvedBase, err := env.evalSymlinks(baseDir); err == nil {
			baseDir = resolvedBase
		}
		cur = canonicalizeSeparatorOnly(baseDir, env)
		rest, trailingSep = splitRawPathSegmentsWith(afterVol, env.isSep)
	default:
		// Relative path from current working directory.
		wd, err := env.getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working directory: %w", err)
		}
		if resolvedWD, err := env.evalSymlinks(wd); err == nil {
			wd = resolvedWD
		}
		cur = canonicalizeSeparatorOnly(wd, env)
		rest, trailingSep = splitRawPathSegmentsWith(p, env.isSep)
	}

	if trailingSep || len(rest) == 0 {
		return "", fmt.Errorf("state file path must specify a file: %q", raw)
	}
	if last := rest[len(rest)-1]; last == "." || last == ".." {
		return "", fmt.Errorf("state file path must specify a file, not a directory: %q", raw)
	}

	missing := false
	symlinks := 0
	for len(rest) > 0 {
		seg := rest[0]
		rest = rest[1:]

		if seg == "." {
			// Because we already rejected "." as a final segment and rejected non-directory
			// intermediates when len(rest) > 0, "." here validates/preserves the current dir.
			continue
		}
		if seg == ".." {
			if missing {
				return "", fmt.Errorf("cannot traverse '..' through non-existent directory %s", cur)
			}
			cur = parentDirWith(cur, env)
			continue
		}

		if missing {
			cur = joinPathSegWith(cur, seg, env)
			continue
		}

		candidate := joinPathSegWith(cur, seg, env)
		fi, err := env.lstat(candidate)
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
			target, err := env.readlink(candidate)
			if err != nil {
				return "", err
			}
			if env.isWindows {
				target = normalizeWindowsExtendedPrefix(target)
			}
			tVol := env.volumeName(target)
			tAfter := target[len(tVol):]
			tRooted := len(tAfter) > 0 && env.isSep(tAfter[0])
			tSegs, tTrailingSep := splitRawPathSegmentsWith(tAfter, env.isSep)
			if tTrailingSep && len(rest) == 0 {
				return "", fmt.Errorf("state file symlink target must specify a file: %q", raw)
			}
			if len(rest) == 0 && (len(tSegs) == 0 || tSegs[len(tSegs)-1] == "." || tSegs[len(tSegs)-1] == "..") {
				return "", fmt.Errorf("state file symlink target must specify a file: %q", raw)
			}
			if tVol != "" && tRooted {
				cur = normalizeCanonicalRoot(tVol, env)
				rest = append(tSegs, rest...)
			} else if tVol == "" && tRooted {
				rootVol := ""
				if env.isWindows {
					rootVol = env.volumeName(cur)
				}
				cur = normalizeCanonicalRoot(rootVol, env)
				rest = append(tSegs, rest...)
			} else {
				rest = append(tSegs, rest...)
			}
			continue
		}

		if !fi.IsDir() && len(rest) > 0 {
			return "", fmt.Errorf("path component %s is not a directory", candidate)
		}
		cur = candidate
	}
	return cur, nil
}

type stateFileIdentity int

const (
	stateFileDifferent stateFileIdentity = iota
	stateFileSame
	stateFileUncertain
)

// classifyStateFileIdentity determines whether two state paths refer to the same
// canonical directory entry, definitely different directory entries, or an uncertain
// relationship (e.g. a non-literal OS filename alias alongside a third hard link in
// the same directory, an unreadable directory listing, or both files missing in the
// same directory). Errors from resolving or inspecting paths are propagated rather
// than folded into stateFileDifferent.
func classifyStateFileIdentity(a, b string) (stateFileIdentity, error) {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return stateFileDifferent, nil
	}
	ca, errA := resolveStatePath(a)
	if errA != nil {
		return stateFileUncertain, errA
	}
	cb, errB := resolveStatePath(b)
	if errB != nil {
		return stateFileUncertain, errB
	}
	if ca == cb {
		return stateFileSame, nil
	}
	dirPathA, dirPathB := filepath.Dir(ca), filepath.Dir(cb)
	dirA, errDA := os.Stat(dirPathA)
	dirB, errDB := os.Stat(dirPathB)
	if errors.Is(errDA, os.ErrNotExist) || errors.Is(errDB, os.ErrNotExist) {
		return stateFileDifferent, nil
	}
	if errDA != nil {
		return stateFileUncertain, errDA
	}
	if errDB != nil {
		return stateFileUncertain, errDB
	}
	if !os.SameFile(dirA, dirB) {
		return stateFileDifferent, nil
	}
	baseA, baseB := filepath.Base(ca), filepath.Base(cb)
	if baseA == baseB {
		return stateFileSame, nil
	}

	fiA, errFA := os.Lstat(ca)
	fiB, errFB := os.Lstat(cb)
	if errors.Is(errFA, os.ErrNotExist) && errors.Is(errFB, os.ErrNotExist) {
		// Both missing in the same existing directory (e.g. oldPath deleted externally);
		// let Configure resolve after rebuilding oldPath.
		return stateFileUncertain, nil
	}
	if errors.Is(errFA, os.ErrNotExist) || errors.Is(errFB, os.ErrNotExist) {
		return stateFileDifferent, nil
	}
	if errFA != nil {
		return stateFileUncertain, errFA
	}
	if errFB != nil {
		return stateFileUncertain, errFB
	}
	if !os.SameFile(fiA, fiB) {
		return stateFileDifferent, nil
	}

	// Both exist in the same directory and share an inode. Enumerate directory entries
	// without ignoring errors:
	// - exactly 1 non-symlink entry with this inode -> proven stateFileSame;
	// - >= 2 entries AND both literal basenames appear -> proven stateFileDifferent (hard links);
	// - otherwise (non-literal alias alongside another hard link, or unreadable dir/entry) ->
	//   stateFileUncertain so Configure resolves via atomic flush + re-stat.
	entries, err := os.ReadDir(dirPathA)
	if err != nil {
		return stateFileUncertain, nil
	}
	sameInodeCount := 0
	exactA := false
	exactB := false
	for _, ent := range entries {
		entInfo, err := os.Lstat(filepath.Join(dirPathA, ent.Name()))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return stateFileUncertain, nil
		}
		if os.SameFile(entInfo, fiA) {
			sameInodeCount++
			if ent.Name() == baseA {
				exactA = true
			}
			if ent.Name() == baseB {
				exactB = true
			}
		}
	}
	if sameInodeCount == 1 {
		return stateFileSame, nil
	}
	if exactA && exactB {
		return stateFileDifferent, nil
	}
	return stateFileUncertain, nil
}

func isSameStateFile(a, b string) bool {
	id, err := classifyStateFileIdentity(a, b)
	return err == nil && id == stateFileSame
}
