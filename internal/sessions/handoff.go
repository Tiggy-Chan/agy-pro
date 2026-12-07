package sessions

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

var (
	ErrSessionActive  = errors.New("session is currently active in another Antigravity process; close it before handoff")
	ErrSessionExists  = errors.New("target surface already contains this session (pass --force to overwrite)")
	ErrSessionMissing = errors.New("conversation database not found on source surface")
)

type HandoffOptions struct {
	ConvID      string
	FromSurface string // optional: "cli" or "desktop" (inferred opposite of ToSurface when empty)
	ToSurface   string // required: "desktop" or "cli"
	Force       bool
	DryRun      bool
	CLIDir      string // optional test override
	DesktopDir  string // optional test override
}

type HandoffResult struct {
	ConvID        string `json:"conversation_id"`
	FromSurface   string `json:"from"`
	ToSurface     string `json:"to"`
	Title         string `json:"title"`
	CopiedDBBytes int64  `json:"copied_db_bytes"`
	CopiedBrain   bool   `json:"copied_brain"`
	SummarySynced bool   `json:"summary_synced"`
	DryRun        bool   `json:"dry_run,omitempty"`
}

func normalizeSurfaceName(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "desktop", "app":
		return SurfaceDesktop
	case "cli", "agy":
		return SurfaceCLI
	default:
		return ""
	}
}

// HandoffSession performs a safe, offline, idle-only one-way clone of a saved conversation
// between Antigravity CLI (~/.gemini/antigravity-cli) and Antigravity Desktop (~/.gemini/antigravity).
//
// Safety invariants:
//   - Source database is NEVER opened read-write (strictly read-only file copy + WAL consolidation on the temp copy).
//   - Refuses immediately if presence/<id>.lock is held on either source or target surface.
//   - Refuses to overwrite an existing conversation on target unless Force is set.
func HandoffSession(opts HandoffOptions) (*HandoffResult, error) {
	toSurf := normalizeSurfaceName(opts.ToSurface)
	if toSurf == "" {
		return nil, fmt.Errorf("invalid target surface %q (expected desktop or cli)", opts.ToSurface)
	}
	fromSurf := normalizeSurfaceName(opts.FromSurface)
	if fromSurf == "" {
		if toSurf == SurfaceDesktop {
			fromSurf = SurfaceCLI
		} else {
			fromSurf = SurfaceDesktop
		}
	}
	if fromSurf == toSurf {
		return nil, fmt.Errorf("source and target surfaces are identical (%s)", toSurf)
	}

	cliDir := strings.TrimSpace(opts.CLIDir)
	if cliDir == "" {
		cliDir = vault.AgyDir()
	}
	deskDir := strings.TrimSpace(opts.DesktopDir)
	if deskDir == "" {
		deskDir = vault.DesktopDir()
	}
	dirFor := func(surf string) string {
		if surf == SurfaceDesktop {
			return deskDir
		}
		return cliDir
	}
	srcDir := dirFor(fromSurf)
	dstDir := dirFor(toSurf)

	// Resolve full UUID or unambiguous prefix on source surface
	srcTargets := []SurfaceTarget{{Name: fromSurf, Dir: srcDir}}
	sess, _, err := resolveSessionInTargets(srcTargets, opts.ConvID)
	if err != nil {
		return nil, err
	}
	convID := strings.TrimSpace(sess.ID)
	if convID == "" {
		return nil, errors.New("conversation ID is required")
	}

	srcDB := filepath.Join(srcDir, "conversations", convID+".db")
	info, err := os.Stat(srcDB)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrSessionMissing, srcDB)
	}

	// Strict idle check on BOTH source and target presence locks!
	for _, lockDir := range []string{filepath.Join(srcDir, "presence"), filepath.Join(dstDir, "presence")} {
		lockPath := filepath.Join(lockDir, convID+".lock")
		if vault.IsFileLockedByOther(lockPath) {
			return nil, fmt.Errorf("%w (%s)", ErrSessionActive, convID)
		}
	}

	dstConvDir := filepath.Join(dstDir, "conversations")
	dstDB := filepath.Join(dstConvDir, convID+".db")
	if _, statErr := os.Stat(dstDB); statErr == nil && !opts.Force {
		return nil, fmt.Errorf("%w: %s", ErrSessionExists, convID)
	}

	srcBrain := filepath.Join(srcDir, "brain", convID)
	hasBrain := false
	if bInfo, bErr := os.Stat(srcBrain); bErr == nil && bInfo.IsDir() {
		hasBrain = true
	}

	res := &HandoffResult{
		ConvID:        convID,
		FromSurface:   fromSurf,
		ToSurface:     toSurf,
		Title:         sess.Title,
		CopiedDBBytes: convDBBytes(filepath.Join(srcDir, "conversations"), convID),
		CopiedBrain:   hasBrain,
		DryRun:        opts.DryRun,
	}
	if opts.DryRun {
		return res, nil
	}

	// 1. Copy conversations/<id>.db (+ optional WAL/SHM) into temp file in destination,
	//    consolidate WAL strictly on the destination copy, then atomically rename into place.
	if err := os.MkdirAll(dstConvDir, 0o700); err != nil {
		return nil, err
	}
	tmpBase := filepath.Join(dstConvDir, fmt.Sprintf(".handoff-%s-%d.db", convID, os.Getpid()))
	cleanupTmp := func() {
		for _, suf := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(tmpBase + suf)
		}
	}
	defer cleanupTmp()

	if err := copyFileRegular(srcDB, tmpBase, 0o600); err != nil {
		return nil, fmt.Errorf("copy conversation db: %w", err)
	}
	hasWAL := false
	for _, suf := range []string{"-wal", "-shm"} {
		if _, sErr := os.Stat(srcDB + suf); sErr == nil {
			if err := copyFileRegular(srcDB+suf, tmpBase+suf, 0o600); err != nil {
				return nil, fmt.Errorf("copy conversation %s: %w", suf, err)
			}
			if suf == "-wal" {
				hasWAL = true
			}
		}
	}
	if hasWAL {
		// Consolidate WAL strictly inside our temp copy so destination gets a single self-contained .db
		if cdb, oErr := sql.Open("sqlite", tmpBase+"?_pragma=busy_timeout(3000)"); oErr == nil {
			_, _ = cdb.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
			_ = cdb.Close()
		}
		_ = os.Remove(tmpBase + "-wal")
		_ = os.Remove(tmpBase + "-shm")
	}

	if stTmp, sErr := os.Stat(tmpBase); sErr == nil {
		res.CopiedDBBytes = stTmp.Size()
	}
	_ = os.Remove(dstDB + "-wal")
	_ = os.Remove(dstDB + "-shm")
	if err := os.Rename(tmpBase, dstDB); err != nil {
		return nil, fmt.Errorf("install target conversation db: %w", err)
	}

	// 2. Copy brain/<id>/ directory atomically if present
	if hasBrain {
		dstBrainRoot := filepath.Join(dstDir, "brain")
		if err := os.MkdirAll(dstBrainRoot, 0o700); err != nil {
			return nil, fmt.Errorf("create target brain dir: %w", err)
		}
		tmpBrain := filepath.Join(dstBrainRoot, fmt.Sprintf(".handoff-tmp-%s-%d", convID, os.Getpid()))
		_ = os.RemoveAll(tmpBrain)
		if err := copyDirRecursive(srcBrain, tmpBrain); err != nil {
			_ = os.RemoveAll(tmpBrain)
			return nil, fmt.Errorf("copy brain directory: %w", err)
		}
		dstBrain := filepath.Join(dstBrainRoot, convID)
		if opts.Force {
			_ = os.RemoveAll(dstBrain)
		}
		if _, err := os.Stat(dstBrain); os.IsNotExist(err) {
			if err := os.Rename(tmpBrain, dstBrain); err != nil {
				_ = os.RemoveAll(tmpBrain)
				return nil, fmt.Errorf("install target brain directory: %w", err)
			}
		} else {
			_ = os.RemoveAll(tmpBrain)
		}
	}

	// 3. Upsert summary row into target conversation_summaries.db when both DBs exist
	srcSummaryDB := filepath.Join(srcDir, "conversation_summaries.db")
	dstSummaryDB := filepath.Join(dstDir, "conversation_summaries.db")
	targetAppData := "antigravity-cli"
	if toSurf == SurfaceDesktop {
		targetAppData = "antigravity"
	}
	if synced, sErr := syncSummaryRow(srcSummaryDB, dstSummaryDB, convID, targetAppData); sErr == nil && synced {
		res.SummarySynced = true
	}

	return res, nil
}

func syncSummaryRow(srcSummaryDB, dstSummaryDB, convID, targetAppDataDir string) (bool, error) {
	if _, err := os.Stat(srcSummaryDB); err != nil {
		return false, err
	}
	if _, err := os.Stat(dstSummaryDB); err != nil {
		return false, err
	}

	srcDB, err := sql.Open("sqlite", vault.SQLiteReadOnlyDSN(srcSummaryDB, 2000))
	if err != nil {
		return false, err
	}
	defer srcDB.Close()

	var (
		title, preview, modTime, wsURIs, projID, agentName, parentID, battleID, winID, lastUserTime, groupID string
		stepCount, nestingDepth, lastUserStepIdx                                                              int
		killed                                                                                                int
		rawSummary                                                                                            []byte
	)
	err = srcDB.QueryRow(`
		SELECT
			COALESCE(title, ''), COALESCE(preview, ''), COALESCE(step_count, 0),
			COALESCE(last_modified_time, ''), COALESCE(workspace_uris, '[]'),
			COALESCE(project_id, ''), COALESCE(agent_name, ''), COALESCE(parent_conversation_id, ''),
			COALESCE(nesting_depth, 0), COALESCE(battle_id, ''), COALESCE(winning_conversation_id, ''),
			COALESCE(killed, 0), COALESCE(last_user_input_time, ''), COALESCE(last_user_input_step_index, -1),
			raw_summary, COALESCE(group_id, '')
		FROM conversation_summaries
		WHERE conversation_id = ?
	`, convID).Scan(
		&title, &preview, &stepCount,
		&modTime, &wsURIs,
		&projID, &agentName, &parentID,
		&nestingDepth, &battleID, &winID,
		&killed, &lastUserTime, &lastUserStepIdx,
		&rawSummary, &groupID,
	)
	if err != nil {
		return false, err
	}

	dstDB, err := sql.Open("sqlite", dstSummaryDB+"?_pragma=busy_timeout(3000)")
	if err != nil {
		return false, err
	}
	defer dstDB.Close()

	_, err = dstDB.Exec(`
		INSERT OR REPLACE INTO conversation_summaries (
			conversation_id, title, preview, step_count, last_modified_time, workspace_uris,
			status, source, project_id, agent_name, parent_conversation_id, nesting_depth,
			battle_id, winning_conversation_id, not_fully_idle, killed,
			last_user_input_time, last_user_input_step_index, app_data_dir, raw_summary, group_id
		) VALUES (?, ?, ?, ?, ?, ?, 'CASCADE_RUN_STATUS_IDLE', '', ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)
	`,
		convID, title, preview, stepCount, modTime, wsURIs,
		projID, agentName, parentID, nestingDepth,
		battleID, winID, killed,
		lastUserTime, lastUserStepIdx, targetAppDataDir, rawSummary, groupID,
	)
	if err != nil {
		return false, err
	}
	return true, nil
}

func copyFileRegular(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func copyDirRecursive(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if d.Type()&os.ModeSymlink != 0 {
			// Skip symlinks during offline handoff to avoid dangling or out-of-tree links
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o600
		}
		return copyFileRegular(p, target, perm)
	})
}
