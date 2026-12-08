package sessions

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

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
	ConvID         string `json:"conversation_id"`
	FromSurface    string `json:"from"`
	ToSurface      string `json:"to"`
	Title          string `json:"title"`
	CopiedDBBytes  int64  `json:"copied_db_bytes"`
	CopiedBrain    bool   `json:"copied_brain"`
	SummarySynced  bool   `json:"summary_synced"`
	SummaryWarning string `json:"summary_warning,omitempty"`
	DryRun         bool   `json:"dry_run,omitempty"`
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
//   - Source database is NEVER opened read-write (strictly read-only file copy + verified WAL checkpoint on temp copy).
//   - Rejects path-traversal IDs and empty IDs before touching any filesystem path.
//   - Refuses immediately if presence/<id>.lock is held on either source or target surface.
//   - Refuses to overwrite an existing conversation on target unless Force is set.
//   - Stages existing target DB / brain backups on --force and rolls back cleanly on mid-flight error.
func HandoffSession(opts HandoffOptions) (*HandoffResult, error) {
	rawID := strings.TrimSpace(opts.ConvID)
	if rawID == "" {
		return nil, errors.New("conversation ID is required")
	}
	if !IsSafeConvID(rawID) {
		return nil, fmt.Errorf("invalid conversation ID %q", opts.ConvID)
	}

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
	sess, _, err := resolveSessionInTargets(srcTargets, rawID)
	if err != nil {
		return nil, err
	}
	convID := strings.TrimSpace(sess.ID)
	if !IsSafeConvID(convID) {
		return nil, fmt.Errorf("invalid resolved conversation ID %q", convID)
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
	dstDBExists := false
	if _, statErr := os.Stat(dstDB); statErr == nil {
		dstDBExists = true
		if !opts.Force {
			return nil, fmt.Errorf("%w: %s", ErrSessionExists, convID)
		}
	}

	// Use Lstat so a symlinked root brain/<id> cannot trick WalkDir into ENOENT
	srcBrain := filepath.Join(srcDir, "brain", convID)
	hasBrain := false
	if bInfo, bErr := os.Lstat(srcBrain); bErr == nil && bInfo.Mode().IsDir() {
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

	// 1. Copy conversations/<id>.db (+ optional -wal, never -shm which SQLite rebuilds cleanly)
	//    into a unique temp file in destination, verify WAL checkpoint strictly on the temp copy.
	if err := os.MkdirAll(dstConvDir, 0o700); err != nil {
		return nil, err
	}
	tmpF, err := os.CreateTemp(dstConvDir, ".handoff-"+convID+"-*.db")
	if err != nil {
		return nil, fmt.Errorf("create temp conversation db: %w", err)
	}
	tmpBase := tmpF.Name()
	_ = tmpF.Close()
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
	if walInfo, sErr := os.Stat(srcDB + "-wal"); sErr == nil && !walInfo.IsDir() && walInfo.Size() > 0 {
		if err := copyFileRegular(srcDB+"-wal", tmpBase+"-wal", 0o600); err != nil {
			return nil, fmt.Errorf("copy conversation -wal: %w", err)
		}
		hasWAL = true
	}
	if hasWAL {
		if err := consolidateSQLiteWAL(tmpBase); err != nil {
			return nil, fmt.Errorf("consolidate conversation WAL: %w", err)
		}
		_ = os.Remove(tmpBase + "-wal")
		_ = os.Remove(tmpBase + "-shm")
	}

	if stTmp, sErr := os.Stat(tmpBase); sErr == nil {
		res.CopiedDBBytes = stTmp.Size()
	}

	// 2. Stage brain/<id>/ copy BEFORE installing dstDB so any copy error leaves destination untouched.
	var tmpBrain, dstBrain, backupBrain string
	installBrain := false
	if hasBrain {
		dstBrainRoot := filepath.Join(dstDir, "brain")
		if err := os.MkdirAll(dstBrainRoot, 0o700); err != nil {
			return nil, fmt.Errorf("create target brain dir: %w", err)
		}
		dstBrain = filepath.Join(dstBrainRoot, convID)
		_, dstBrainStatErr := os.Lstat(dstBrain)
		dstBrainExists := dstBrainStatErr == nil
		if dstBrainExists && !opts.Force {
			res.CopiedBrain = false
		} else {
			tb, mkErr := os.MkdirTemp(dstBrainRoot, ".handoff-brain-"+convID+"-*")
			if mkErr != nil {
				return nil, fmt.Errorf("create staging brain dir: %w", mkErr)
			}
			tmpBrain = tb
			if err := copyDirRecursive(srcBrain, tmpBrain); err != nil {
				_ = os.RemoveAll(tmpBrain)
				return nil, fmt.Errorf("copy brain directory: %w", err)
			}
			installBrain = true
		}
	}
	defer func() {
		if tmpBrain != "" {
			_ = os.RemoveAll(tmpBrain)
		}
	}()

	// 3. Install dstDB (staging a backup on --force for rollback safety).
	var backupDB string
	if dstDBExists {
		backupDB = tmpBase + ".bak"
		if err := renameWithRetry(dstDB, backupDB); err != nil {
			return nil, fmt.Errorf("backup existing target conversation db: %w", err)
		}
	}
	if err := renameWithRetry(tmpBase, dstDB); err != nil {
		if backupDB != "" {
			_ = renameWithRetry(backupDB, dstDB)
		}
		return nil, fmt.Errorf("install target conversation db: %w", err)
	}

	// 4. Install brain/<id>/ (rolling back dstDB + dstBrain if anything fails).
	if installBrain {
		if _, statErr := os.Lstat(dstBrain); statErr == nil {
			backupBrain = tmpBrain + ".bak"
			if err := renameWithRetry(dstBrain, backupBrain); err != nil {
				_ = rollbackDB(dstDB, backupDB)
				return nil, fmt.Errorf("backup existing target brain directory: %w", err)
			}
		}
		if err := renameWithRetry(tmpBrain, dstBrain); err != nil {
			if backupBrain != "" {
				_ = renameWithRetry(backupBrain, dstBrain)
			}
			_ = rollbackDB(dstDB, backupDB)
			return nil, fmt.Errorf("install target brain directory: %w", err)
		}
		tmpBrain = ""
		if backupBrain != "" {
			_ = os.RemoveAll(backupBrain)
		}
	}

	// Only remove target stale WAL/SHM and backup DB AFTER both DB and brain succeeded!
	_ = os.Remove(dstDB + "-wal")
	_ = os.Remove(dstDB + "-shm")
	if backupDB != "" {
		_ = os.Remove(backupDB)
	}

	// 5. Upsert summary row into target conversation_summaries.db when both DBs exist
	srcSummaryDB := filepath.Join(srcDir, "conversation_summaries.db")
	dstSummaryDB := filepath.Join(dstDir, "conversation_summaries.db")
	targetAppData := "antigravity-cli"
	if toSurf == SurfaceDesktop {
		targetAppData = "antigravity"
	}
	if synced, sErr := syncSummaryRow(srcSummaryDB, dstSummaryDB, convID, targetAppData); sErr == nil && synced {
		res.SummarySynced = true
	} else if sErr != nil && !os.IsNotExist(sErr) {
		res.SummaryWarning = sErr.Error()
	}

	return res, nil
}

func consolidateSQLiteWAL(dbPath string) error {
	cdb, err := sql.Open("sqlite", vault.SQLiteReadWriteDSN(dbPath, 5000))
	if err != nil {
		return err
	}
	defer cdb.Close()

	var busy, logFrames, checkpointed int
	if err := cdb.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("wal_checkpoint: %w", err)
	}
	if busy != 0 || (logFrames > 0 && checkpointed < logFrames) {
		return fmt.Errorf("incomplete WAL checkpoint (busy=%d log=%d checkpointed=%d)", busy, logFrames, checkpointed)
	}
	return cdb.Close()
}

func renameWithRetry(src, dst string) error {
	var err error
	attempts := 1
	if runtime.GOOS == "windows" {
		attempts = 6
	}
	for i := 0; i < attempts; i++ {
		err = os.Rename(src, dst)
		if err == nil {
			return nil
		}
		time.Sleep(time.Duration(i+1) * 40 * time.Millisecond)
	}
	return err
}

func rollbackDB(dstDB, backupDB string) error {
	if backupDB != "" {
		_ = os.Remove(dstDB)
		return renameWithRetry(backupDB, dstDB)
	}
	return os.Remove(dstDB)
}

func tableColumnSet(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil && name != "" {
			cols[name] = true
		}
	}
	return cols, rows.Err()
}

func syncSummaryRow(srcSummaryDB, dstSummaryDB, convID, targetAppDataDir string) (bool, error) {
	if _, err := os.Stat(srcSummaryDB); err != nil {
		return false, err
	}
	if _, err := os.Stat(dstSummaryDB); err != nil {
		return false, err
	}

	srcDB, err := sql.Open("sqlite", vault.SQLiteReadOnlyDSN(srcSummaryDB, 3000))
	if err != nil {
		return false, err
	}
	defer srcDB.Close()

	dstDB, err := sql.Open("sqlite", vault.SQLiteReadWriteDSN(dstSummaryDB, 5000))
	if err != nil {
		return false, err
	}
	defer dstDB.Close()

	srcCols, err := tableColumnSet(srcDB, "conversation_summaries")
	if err != nil {
		return false, err
	}
	dstCols, err := tableColumnSet(dstDB, "conversation_summaries")
	if err != nil {
		return false, err
	}
	if !srcCols["conversation_id"] || !dstCols["conversation_id"] {
		return false, fmt.Errorf("conversation_summaries schema missing conversation_id")
	}

	// Copy the exact intersection of known columns present in both source and target schemas,
	// avoiding breakage across older/newer Antigravity versions.
	knownCols := []string{
		"conversation_id", "title", "preview", "step_count", "last_modified_time", "workspace_uris",
		"status", "source", "project_id", "agent_name", "parent_conversation_id", "nesting_depth",
		"battle_id", "winning_conversation_id", "not_fully_idle", "killed",
		"last_user_input_time", "last_user_input_step_index", "app_data_dir", "raw_summary", "group_id",
	}
	var selectCols []string
	for _, c := range knownCols {
		if srcCols[c] && dstCols[c] {
			selectCols = append(selectCols, c)
		}
	}

	qSelect := "SELECT " + strings.Join(selectCols, ", ") + " FROM conversation_summaries WHERE conversation_id = ?"
	rawVals := make([]any, len(selectCols))
	scanPtrs := make([]any, len(selectCols))
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}
	if err := srcDB.QueryRow(qSelect, convID).Scan(scanPtrs...); err != nil {
		return false, err
	}

	// Apply handoff overrides for columns present in target
	overrides := map[string]any{
		"status":         "CASCADE_RUN_STATUS_IDLE",
		"source":         "",
		"not_fully_idle": 0,
		"app_data_dir":   targetAppDataDir,
	}
	insertCols := make([]string, 0, len(selectCols)+len(overrides))
	insertVals := make([]any, 0, len(selectCols)+len(overrides))
	seenCol := map[string]bool{}
	for i, c := range selectCols {
		seenCol[c] = true
		insertCols = append(insertCols, c)
		if ov, ok := overrides[c]; ok {
			insertVals = append(insertVals, ov)
		} else {
			insertVals = append(insertVals, rawVals[i])
		}
	}
	for c, ov := range overrides {
		if dstCols[c] && !seenCol[c] {
			insertCols = append(insertCols, c)
			insertVals = append(insertVals, ov)
		}
	}

	placeholders := make([]string, len(insertCols))
	for i := range placeholders {
		placeholders[i] = "?"
	}
	qInsert := fmt.Sprintf("INSERT OR REPLACE INTO conversation_summaries (%s) VALUES (%s)",
		strings.Join(insertCols, ", "), strings.Join(placeholders, ", "))
	if _, err := dstDB.Exec(qInsert, insertVals...); err != nil {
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
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm|0o600)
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
		// Strictly skip symlinks, FIFOs, sockets, and device nodes so offline handoff never hangs or escapes tree.
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// Ensure owner read+write so future --force cleanups on Windows never fail on 0444 files.
		perm := info.Mode().Perm() | 0o600
		return copyFileRegular(p, target, perm)
	})
}
