package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// CleanupStaleTempDirs removes abandoned `agy-seamless-ca-*` and `agy_login_*` temporary
// directories inside stateDir that are older than minAge and not currently referenced by
// any live process. Safe to call best-effort at startup/exit or from `agy-pro clean --apply`.
func CleanupStaleTempDirs(stateDir string, minAge time.Duration) (removed int, freedBytes int64) {
	dir := strings.TrimSpace(stateDir)
	if dir == "" {
		dir = DefaultStateDir()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	inUse := collectActiveProcPaths()
	cutoff := time.Now().Add(-minAge)

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "agy-seamless-ca-") && !strings.HasPrefix(name, "agy_login_") {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := e.Info()
		if err != nil {
			continue
		}
		if minAge > 0 && info.ModTime().After(cutoff) {
			continue
		}
		if isPathReferenced(full, inUse) {
			continue
		}
		sz := dirSizeBytes(full)
		if err := os.RemoveAll(full); err == nil {
			removed++
			freedBytes += sz
		}
	}
	return removed, freedBytes
}

func isPathReferenced(full string, refs []string) bool {
	if len(refs) == 0 {
		return false
	}
	clean := filepath.Clean(full)
	for _, r := range refs {
		if strings.Contains(r, clean) {
			return true
		}
	}
	return false
}

// collectActiveProcPaths inspects /proc/*/environ and /proc/*/cmdline on Linux so we never
// delete a temp CA or login dir that is actively mounted by a running agy/agy-pro process.
func collectActiveProcPaths() []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var refs []string
	for _, p := range procs {
		if !p.IsDir() {
			continue
		}
		name := p.Name()
		if len(name) == 0 || name[0] < '0' || name[0] > '9' {
			continue
		}
		for _, sub := range []string{"cmdline", "environ"} {
			raw, err := os.ReadFile(filepath.Join("/proc", name, sub))
			if err != nil || len(raw) == 0 {
				continue
			}
			if !bytes.Contains(raw, []byte("agy-seamless-ca-")) && !bytes.Contains(raw, []byte("agy_login_")) {
				continue
			}
			for _, part := range bytes.Split(raw, []byte{0}) {
				if bytes.Contains(part, []byte("agy-seamless-ca-")) || bytes.Contains(part, []byte("agy_login_")) {
					refs = append(refs, string(part))
				}
			}
		}
	}
	return refs
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}
