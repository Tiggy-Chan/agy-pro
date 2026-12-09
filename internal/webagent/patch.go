package webagent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// PatchHunk describes a single exact target replacement inside a file.
type PatchHunk struct {
	Target      string `json:"target"`
	Replacement string `json:"replacement"`
	ReplaceAll  bool   `json:"replace_all,omitempty"`
}

// FilePatchOp describes a file creation or multi-hunk edit within a safe_patch batch.
type FilePatchOp struct {
	Path      string      `json:"path"`
	Create    bool        `json:"create,omitempty"`
	Overwrite bool        `json:"overwrite,omitempty"`
	Content   string      `json:"content,omitempty"`
	Hunks     []PatchHunk `json:"hunks,omitempty"`
}

// SnapshotFile records the pre-patch state of a single file so rollback_last can restore it cleanly.
type SnapshotFile struct {
	RelPath  string      `json:"rel_path"`
	AbsPath  string      `json:"abs_path"`
	Existed  bool        `json:"existed"`
	Mode     os.FileMode `json:"mode"`
	BlobName string      `json:"blob_name,omitempty"`
}

// PatchSnapshot is persisted per atomic safe_patch operation.
type PatchSnapshot struct {
	ID        string         `json:"id"`
	Workspace string         `json:"workspace"`
	CreatedAt float64        `json:"created_at"`
	Files     []SnapshotFile `json:"files"`
}

// PatchResult summarizes an executed safe_patch call.
type PatchResult struct {
	SnapshotID     string   `json:"snapshot_id"`
	FilesChanged   []string `json:"files_changed"`
	Created        []string `json:"created,omitempty"`
	HunksApplied   int      `json:"hunks_applied"`
	Verified       bool     `json:"verified,omitempty"`
	VerifyCommand  string   `json:"verify_command,omitempty"`
	VerifyOutput   string   `json:"verify_output,omitempty"`
	RolledBackAuto bool     `json:"rolled_back_auto,omitempty"`
}

// RollbackResult summarizes a rollback_last call.
type RollbackResult struct {
	SnapshotID string   `json:"snapshot_id"`
	Restored   []string `json:"restored,omitempty"`
	Deleted    []string `json:"deleted,omitempty"`
}

// PatchEngine executes two-stage atomic multi-file patches with disk-backed rollback snapshots.
type PatchEngine struct {
	store *Store
	mu    sync.Mutex
}

func NewPatchEngine(store *Store) *PatchEngine {
	return &PatchEngine{store: store}
}

type plannedWrite struct {
	relPath    string
	absPath    string
	existed    bool
	origData   []byte
	origMode   os.FileMode
	newData    []byte
	hunkCount  int
	isCreation bool
}

// Apply validates all file edits in memory first (Stage 1), persists a rollback snapshot,
// and atomically commits all files (Stage 2). If any hunk fails validation, zero files are modified.
func (p *PatchEngine) Apply(ws *Workspace, ops []FilePatchOp) (*PatchResult, error) {
	if len(ops) == 0 {
		return nil, errors.New("at least one file edit operation is required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	seenPaths := make(map[string]bool, len(ops))
	plans := make([]plannedWrite, 0, len(ops))

	// Stage 1: Validate every file and compute final bytes completely in memory.
	for idx, op := range ops {
		if strings.TrimSpace(op.Path) == "" {
			return nil, fmt.Errorf("edit[%d]: path is required", idx)
		}
		if op.Create && len(op.Hunks) > 0 {
			return nil, fmt.Errorf("edit[%d] (%s): create=true and hunks are mutually exclusive", idx, op.Path)
		}
		if !op.Create && len(op.Hunks) == 0 {
			return nil, fmt.Errorf("edit[%d] (%s): specify create=true with content or non-empty hunks", idx, op.Path)
		}

		absPath, relSlash, err := ws.ResolvePath(op.Path, op.Create)
		if err != nil {
			return nil, fmt.Errorf("edit[%d] (%s): %w", idx, op.Path, err)
		}
		if seenPaths[relSlash] {
			return nil, fmt.Errorf("duplicate edit entry for %q in one batch; combine hunks under one entry", relSlash)
		}
		seenPaths[relSlash] = true

		info, statErr := os.Stat(absPath)
		existed := statErr == nil
		if statErr != nil && !os.IsNotExist(statErr) {
			return nil, fmt.Errorf("edit[%d] (%s): stat failed: %w", idx, relSlash, statErr)
		}
		if existed && info.IsDir() {
			return nil, fmt.Errorf("edit[%d] (%s): target is a directory", idx, relSlash)
		}

		pw := plannedWrite{
			relPath:  relSlash,
			absPath:  absPath,
			existed:  existed,
			origMode: 0o644,
		}
		if existed {
			orig, rErr := os.ReadFile(absPath)
			if rErr != nil {
				return nil, fmt.Errorf("edit[%d] (%s): read failed: %w", idx, relSlash, rErr)
			}
			pw.origData = orig
			pw.origMode = info.Mode().Perm()
			if pw.origMode == 0 {
				pw.origMode = 0o644
			}
		}

		if op.Create {
			if existed && !op.Overwrite {
				return nil, fmt.Errorf("edit[%d] (%s): file already exists (set overwrite=true or use hunks)", idx, relSlash)
			}
			pw.newData = []byte(op.Content)
			pw.isCreation = !existed
			pw.hunkCount = 1
		} else {
			if !existed {
				return nil, fmt.Errorf("edit[%d] (%s): file does not exist", idx, relSlash)
			}
			if isLikelyBinary(pw.origData) {
				return nil, fmt.Errorf("edit[%d] (%s): refusing to patch binary file", idx, relSlash)
			}
			cur := string(pw.origData)
			for hi, h := range op.Hunks {
				if h.Target == "" {
					return nil, fmt.Errorf("edit[%d] (%s) hunk[%d]: target must not be empty", idx, relSlash, hi)
				}
				cnt := strings.Count(cur, h.Target)
				if cnt == 0 {
					return nil, fmt.Errorf("edit[%d] (%s) hunk[%d]: target text not found", idx, relSlash, hi)
				}
				if cnt > 1 && !h.ReplaceAll {
					return nil, fmt.Errorf("edit[%d] (%s) hunk[%d]: target matched %d times (provide more surrounding context or set replace_all=true)", idx, relSlash, hi, cnt)
				}
				if h.ReplaceAll {
					cur = strings.ReplaceAll(cur, h.Target, h.Replacement)
				} else {
					cur = strings.Replace(cur, h.Target, h.Replacement, 1)
				}
				pw.hunkCount++
			}
			pw.newData = []byte(cur)
		}
		plans = append(plans, pw)
	}

	// Stage 2a: Persist pre-patch rollback snapshot.
	snapID := newSnapshotID()
	snapDir := filepath.Join(p.store.SnapshotsDir(), snapID)
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		return nil, fmt.Errorf("create snapshot directory: %w", err)
	}
	snap := PatchSnapshot{
		ID:        snapID,
		Workspace: ws.Root(),
		CreatedAt: nowUnix(),
		Files:     make([]SnapshotFile, 0, len(plans)),
	}
	for i, pw := range plans {
		sf := SnapshotFile{
			RelPath: pw.relPath,
			AbsPath: pw.absPath,
			Existed: pw.existed,
			Mode:    pw.origMode,
		}
		if pw.existed {
			blob := fmt.Sprintf("file_%03d.bak", i)
			if err := os.WriteFile(filepath.Join(snapDir, blob), pw.origData, 0o600); err != nil {
				_ = os.RemoveAll(snapDir)
				return nil, fmt.Errorf("write snapshot backup for %s: %w", pw.relPath, err)
			}
			sf.BlobName = blob
		}
		snap.Files = append(snap.Files, sf)
	}
	metaBytes, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		_ = os.RemoveAll(snapDir)
		return nil, err
	}
	if err := vault.AtomicWriteFile(filepath.Join(snapDir, "manifest.json"), append(metaBytes, '\n'), 0o600); err != nil {
		_ = os.RemoveAll(snapDir)
		return nil, fmt.Errorf("write snapshot manifest: %w", err)
	}

	// Stage 2b: Atomically commit all files; on any unexpected I/O failure, roll back partial writes.
	res := &PatchResult{
		SnapshotID: snapID,
	}
	committed := 0
	for _, pw := range plans {
		if err := os.MkdirAll(filepath.Dir(pw.absPath), 0o755); err != nil {
			p.restoreSnapshotLocked(snapDir, &snap, committed)
			return nil, fmt.Errorf("create parent directory for %s: %w", pw.relPath, err)
		}
		if err := vault.AtomicWriteFile(pw.absPath, pw.newData, pw.origMode); err != nil {
			p.restoreSnapshotLocked(snapDir, &snap, committed)
			return nil, fmt.Errorf("write %s: %w", pw.relPath, err)
		}
		committed++
		res.FilesChanged = append(res.FilesChanged, pw.relPath)
		if pw.isCreation {
			res.Created = append(res.Created, pw.relPath)
		}
		res.HunksApplied += pw.hunkCount
	}

	p.pruneOldSnapshotsLocked(30)
	return res, nil
}

// RollbackLast restores the most recent snapshot matching workspaceRoot (or the global latest if empty).
func (p *PatchEngine) RollbackLast(workspaceRoot string) (*RollbackResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	snapDir, snap, err := p.findLatestSnapshotLocked(workspaceRoot)
	if err != nil {
		return nil, err
	}
	return p.applyRollbackLocked(snapDir, snap)
}

// RollbackByID restores a specific snapshot by ID (used for auto-rollback on verify failure).
func (p *PatchEngine) RollbackByID(snapID string) (*RollbackResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	snapDir := filepath.Join(p.store.SnapshotsDir(), filepath.Base(snapID))
	raw, err := os.ReadFile(filepath.Join(snapDir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("snapshot %q not found: %w", snapID, err)
	}
	var snap PatchSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, err
	}
	return p.applyRollbackLocked(snapDir, &snap)
}

// SnapshotCount returns the number of rollback snapshots currently stored.
func (p *PatchEngine) SnapshotCount() int {
	entries, err := os.ReadDir(p.store.SnapshotsDir())
	if err != nil {
		return 0
	}
	cnt := 0
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(p.store.SnapshotsDir(), e.Name(), "manifest.json")); err == nil {
				cnt++
			}
		}
	}
	return cnt
}

func (p *PatchEngine) applyRollbackLocked(snapDir string, snap *PatchSnapshot) (*RollbackResult, error) {
	res := &RollbackResult{SnapshotID: snap.ID}
	for i := len(snap.Files) - 1; i >= 0; i-- {
		sf := snap.Files[i]
		if !sf.Existed {
			if err := os.Remove(sf.AbsPath); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("remove created file %s: %w", sf.RelPath, err)
			}
			res.Deleted = append(res.Deleted, sf.RelPath)
			continue
		}
		orig, err := os.ReadFile(filepath.Join(snapDir, sf.BlobName))
		if err != nil {
			return nil, fmt.Errorf("read backup blob for %s: %w", sf.RelPath, err)
		}
		if err := os.MkdirAll(filepath.Dir(sf.AbsPath), 0o755); err != nil {
			return nil, err
		}
		mode := sf.Mode
		if mode == 0 {
			mode = 0o644
		}
		if err := vault.AtomicWriteFile(sf.AbsPath, orig, mode); err != nil {
			return nil, fmt.Errorf("restore %s: %w", sf.RelPath, err)
		}
		res.Restored = append(res.Restored, sf.RelPath)
	}
	_ = os.RemoveAll(snapDir)
	return res, nil
}

func (p *PatchEngine) restoreSnapshotLocked(snapDir string, snap *PatchSnapshot, upTo int) {
	for i := upTo - 1; i >= 0; i-- {
		sf := snap.Files[i]
		if !sf.Existed {
			_ = os.Remove(sf.AbsPath)
			continue
		}
		if orig, err := os.ReadFile(filepath.Join(snapDir, sf.BlobName)); err == nil {
			_ = vault.AtomicWriteFile(sf.AbsPath, orig, sf.Mode)
		}
	}
	_ = os.RemoveAll(snapDir)
}

func (p *PatchEngine) findLatestSnapshotLocked(workspaceRoot string) (string, *PatchSnapshot, error) {
	base := p.store.SnapshotsDir()
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, errors.New("no patch snapshots available to roll back")
		}
		return "", nil, err
	}
	cleanRoot := ""
	if strings.TrimSpace(workspaceRoot) != "" {
		cleanRoot = filepath.Clean(workspaceRoot)
	}
	var bestDir string
	var best *PatchSnapshot
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		raw, rErr := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if rErr != nil {
			continue
		}
		var snap PatchSnapshot
		if json.Unmarshal(raw, &snap) != nil {
			continue
		}
		if cleanRoot != "" && filepath.Clean(snap.Workspace) != cleanRoot {
			continue
		}
		if best == nil || snap.CreatedAt > best.CreatedAt {
			cp := snap
			best = &cp
			bestDir = dir
		}
	}
	if best == nil {
		return "", nil, errors.New("no patch snapshots available for current workspace")
	}
	return bestDir, best, nil
}

func (p *PatchEngine) pruneOldSnapshotsLocked(keep int) {
	base := p.store.SnapshotsDir()
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) <= keep {
		return
	}
	type item struct {
		dir string
		at  float64
	}
	var items []item
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			continue
		}
		var snap PatchSnapshot
		if json.Unmarshal(raw, &snap) == nil {
			items = append(items, item{dir: dir, at: snap.CreatedAt})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at > items[j].at })
	for i := keep; i < len(items); i++ {
		_ = os.RemoveAll(items[i].dir)
	}
}

func newSnapshotID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%d-%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}
