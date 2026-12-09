package webagent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// DefaultIgnoredDirs are skipped during recursive workspace traversal and search
// to avoid noisy dependency trees, VCS internals, and build artifacts.
var DefaultIgnoredDirs = map[string]bool{
	".git":          true,
	".hg":           true,
	".svn":          true,
	"node_modules":  true,
	"target":        true,
	"dist":          true,
	"build":         true,
	".next":         true,
	".nuxt":         true,
	".svelte-kit":   true,
	".venv":         true,
	"venv":          true,
	"__pycache__":   true,
	".mypy_cache":   true,
	".pytest_cache": true,
	".idea":         true,
	".vscode":       true,
	".gradle":       true,
	"coverage":      true,
}

// Workspace provides thread-safe, symlink-checked root confinement and
// zero-restart root switching for all sandboxed Web AI tools.
type Workspace struct {
	mu       sync.RWMutex
	root     string
	realRoot string
}

// NewWorkspace validates and locks a workspace root directory.
func NewWorkspace(root string) (*Workspace, error) {
	ws := &Workspace{}
	if err := ws.SetRoot(root); err != nil {
		return nil, err
	}
	return ws, nil
}

// Root returns the canonical absolute root directory currently locked.
func (w *Workspace) Root() string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.root
}

// SetRoot switches the locked workspace directory without restarting the gateway.
func (w *Workspace) SetRoot(dir string) error {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		var err error
		trimmed, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("resolve working directory: %w", err)
		}
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return fmt.Errorf("resolve workspace path %q: %w", trimmed, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("stat workspace %q: %w", abs, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace path %q is not a directory", abs)
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		realPath = abs
	}
	w.mu.Lock()
	w.root = filepath.Clean(abs)
	w.realRoot = filepath.Clean(realPath)
	w.mu.Unlock()
	return nil
}

// ResolvePath verifies that rel stays strictly within the locked workspace root,
// resolving symlinks (including ancestor directories for not-yet-created files).
// Returns (absolutePath, slashRelativePath, error).
func (w *Workspace) ResolvePath(rel string, allowCreate bool) (string, string, error) {
	w.mu.RLock()
	root := w.root
	realRoot := w.realRoot
	w.mu.RUnlock()

	if root == "" {
		return "", "", errors.New("workspace root is not configured")
	}

	raw := strings.TrimSpace(rel)
	if raw == "" || raw == "." {
		return root, ".", nil
	}
	if strings.ContainsRune(raw, 0) {
		return "", "", errors.New("path contains NUL byte")
	}

	var candidate string
	if filepath.IsAbs(raw) {
		candidate = filepath.Clean(raw)
	} else {
		candidate = filepath.Clean(filepath.Join(root, filepath.FromSlash(raw)))
	}

	if !isWithinRoot(root, candidate) {
		return "", "", fmt.Errorf("path %q escapes workspace root", rel)
	}

	// Verify realpath confinement to defeat symlink escapes.
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		if !isWithinRoot(realRoot, resolved) {
			return "", "", fmt.Errorf("path %q resolves outside workspace root via symlink", rel)
		}
		relSlash, rErr := relativeSlash(realRoot, resolved)
		if rErr != nil {
			return "", "", rErr
		}
		return resolved, relSlash, nil
	} else if !os.IsNotExist(err) {
		return "", "", fmt.Errorf("inspect path %q: %w", rel, err)
	}

	if !allowCreate {
		return "", "", fmt.Errorf("path %q does not exist", rel)
	}

	// Walk up until we find the nearest existing ancestor directory and ensure it stays in realRoot.
	cur := filepath.Dir(candidate)
	var tail []string
	tail = append(tail, filepath.Base(candidate))
	for {
		resolvedAncestor, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if !isWithinRoot(realRoot, resolvedAncestor) {
				return "", "", fmt.Errorf("ancestor of %q resolves outside workspace root via symlink", rel)
			}
			// Reconstruct full path under the resolved ancestor.
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolvedAncestor)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			finalAbs := filepath.Join(parts...)
			if !isWithinRoot(realRoot, finalAbs) {
				return "", "", fmt.Errorf("path %q escapes workspace root", rel)
			}
			relSlash, rErr := relativeSlash(realRoot, finalAbs)
			if rErr != nil {
				return "", "", rErr
			}
			return finalAbs, relSlash, nil
		}
		if !os.IsNotExist(err) {
			return "", "", fmt.Errorf("inspect parent of %q: %w", rel, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", fmt.Errorf("path %q has no existing ancestor", rel)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithinRoot(root, target string) bool {
	r := filepath.Clean(root)
	t := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(r, t) {
			return true
		}
		sep := string(filepath.Separator)
		if !strings.HasSuffix(r, sep) {
			r += sep
		}
		return len(t) >= len(r) && strings.EqualFold(t[:len(r)], r)
	}
	if r == t {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(r, sep) {
		r += sep
	}
	return strings.HasPrefix(t, r)
}

func relativeSlash(root, target string) (string, error) {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("path %q escapes workspace root", target)
	}
	return rel, nil
}

// isLikelyBinary inspects the leading bytes for NUL bytes to avoid dumping binaries into LLM context.
func isLikelyBinary(data []byte) bool {
	check := data
	if len(check) > 4096 {
		check = check[:4096]
	}
	for _, b := range check {
		if b == 0 {
			return true
		}
	}
	return false
}

// WalkFiles walks the workspace respecting ignored directories and maxDepth/maxFiles limits.
func (w *Workspace) WalkFiles(subPath string, maxDepth, maxFiles int) ([]string, bool, error) {
	if maxDepth <= 0 {
		maxDepth = 5
	}
	if maxFiles <= 0 {
		maxFiles = 400
	}
	startAbs, _, err := w.ResolvePath(subPath, false)
	if err != nil {
		return nil, false, err
	}
	w.mu.RLock()
	realRoot := w.realRoot
	w.mu.RUnlock()

	var files []string
	truncated := false
	err = filepath.WalkDir(startAbs, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == startAbs {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if DefaultIgnoredDirs[name] {
				return filepath.SkipDir
			}
			relFromStart, rErr := filepath.Rel(startAbs, p)
			if rErr == nil {
				depth := strings.Count(filepath.ToSlash(relFromStart), "/") + 1
				if depth > maxDepth {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, rErr := relativeSlash(realRoot, p)
		if rErr != nil {
			return nil
		}
		files = append(files, rel)
		if len(files) >= maxFiles {
			truncated = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, false, err
	}
	sort.Strings(files)
	return files, truncated, nil
}
