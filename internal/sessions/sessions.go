package sessions

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type Session struct {
	ID            string
	Title         string
	Preview       string
	Steps         int
	Turns         int
	Compacts      int
	ContextTokens int64
	Model         string
	Subagents     int
	ModifiedAt    time.Time
	Workspaces    []string
	Running       bool
	Open          bool
	Surface       string // "", "cli", or "desktop"
}

// SurfaceDir returns the root data directory owning this session ("desktop" -> ~/.gemini/antigravity,
// otherwise ~/.gemini/antigravity-cli).
func (s Session) SurfaceDir() string {
	if s.Surface == SurfaceDesktop {
		return vault.DesktopDir()
	}
	return vault.AgyDir()
}

func DefaultDBPath() string {
	return filepath.Join(vault.AgyDir(), "conversation_summaries.db")
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func pathsEqual(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func pathHasPrefix(p, prefix string) bool {
	if len(p) < len(prefix) {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(p[:len(prefix)], prefix)
	}
	return strings.HasPrefix(p, prefix)
}

// ParseWorkspaceURIs decodes agy's JSON array of URL-encoded file:// URIs into clean local paths.
func ParseWorkspaceURIs(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var uris []string
	if err := json.Unmarshal([]byte(s), &uris); err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(uris))
	for _, u := range uris {
		p := strings.TrimSpace(u)
		if strings.HasPrefix(p, "file://") {
			if parsed, err := url.Parse(p); err == nil && parsed.Path != "" {
				p = parsed.Path
			} else {
				p = strings.TrimPrefix(p, "file://")
				if unesc, err := url.PathUnescape(p); err == nil {
					p = unesc
				}
			}
			// Convert file:///C:/Users/... (or /c:/...) to C:/Users/... so filepath.Clean matches os.Getwd() on Windows.
			if len(p) >= 3 && p[0] == '/' && p[2] == ':' && isASCIIAlpha(p[1]) {
				p = p[1:]
			}
		}
		if p == "" {
			continue
		}
		p = filepath.Clean(filepath.FromSlash(p))
		key := p
		if runtime.GOOS == "windows" {
			key = strings.ToLower(p)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return out
}

func parseDBTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func singleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// List opens agy's conversation_summaries.db strictly read-only and returns
// top-level conversations ordered by last_modified_time DESC.
func List(dbPath string, limit int) ([]Session, error) {
	if dbPath == "" {
		dbPath = DefaultDBPath()
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 300
	}

	dsn := vault.SQLiteReadOnlyDSN(dbPath, 2000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(`
		SELECT conversation_id, title, preview, step_count, last_modified_time, workspace_uris, status
		FROM conversation_summaries
		WHERE nesting_depth = 0
		  AND (parent_conversation_id IS NULL OR parent_conversation_id = '')
		  AND (step_count > 0 OR TRIM(COALESCE(title, '')) != '' OR TRIM(COALESCE(preview, '')) != '')
		ORDER BY last_modified_time DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Session
	for rows.Next() {
		var id, title, preview, modRaw, wsRaw, status string
		var steps int
		if err := rows.Scan(&id, &title, &preview, &steps, &modRaw, &wsRaw, &status); err != nil {
			continue
		}
		tClean := singleLine(title)
		pClean := singleLine(preview)
		if tClean == "" {
			if pClean != "" {
				tClean = pClean
			} else {
				tClean = i18n.T("sessions.untitled")
			}
		}
		out = append(out, Session{
			ID:         id,
			Title:      tClean,
			Preview:    pClean,
			Steps:      steps,
			ModifiedAt: parseDBTime(modRaw),
			Workspaces: ParseWorkspaceURIs(wsRaw),
			Running:    strings.EqualFold(status, "CASCADE_RUN_STATUS_RUNNING") || strings.EqualFold(status, "CASCADE_RUN_STATUS_BUSY"),
		})
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	subCounts := loadSubagentCounts(db)
	for i := range out {
		out[i].Subagents = subCounts[out[i].ID]
	}
	PopulateMetrics(agyDirFor(dbPath), out)
	return out, nil
}

// MatchesDir reports whether this session belongs to cwd.
func (s Session) MatchesDir(cwd string) bool {
	if cwd == "" {
		return false
	}
	cleanCwd := filepath.Clean(cwd)
	evalCwd, _ := filepath.EvalSymlinks(cleanCwd)
	for _, w := range s.Workspaces {
		cw := filepath.Clean(w)
		if pathsEqual(cw, cleanCwd) {
			return true
		}
		if evalCwd != "" {
			if ew, err := filepath.EvalSymlinks(cw); err == nil && pathsEqual(ew, evalCwd) {
				return true
			}
		}
	}
	return false
}

// PrimaryWorkspace returns a compact display path for the session's first workspace.
func (s Session) PrimaryWorkspace(homeDir string) string {
	if len(s.Workspaces) == 0 {
		return "-"
	}
	p := s.Workspaces[0]
	if homeDir != "" {
		cleanHome := filepath.Clean(homeDir)
		if pathsEqual(p, cleanHome) {
			return "~"
		}
		if pathHasPrefix(p, cleanHome+string(os.PathSeparator)) {
			return "~" + p[len(cleanHome):]
		}
	}
	return p
}

// MatchesQuery performs case-insensitive multi-term substring matching across title, preview, workspace, and ID.
func (s Session) MatchesQuery(query string) bool {
	q := strings.TrimSpace(strings.ToLower(query))
	if q == "" {
		return true
	}
	haystack := strings.ToLower(s.Title + " " + s.Preview + " " + strings.Join(s.Workspaces, " ") + " " + s.ID)
	for _, term := range strings.Fields(q) {
		if !strings.Contains(haystack, term) {
			return false
		}
	}
	return true
}

func FmtRelativeTime(t time.Time, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return i18n.T("sessions.just_now")
	case d < time.Hour:
		return i18n.T("sessions.min_ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return i18n.T("sessions.hour_ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return i18n.T("sessions.day_ago", int(d.Hours()/24))
	default:
		return t.Local().Format("01-02")
	}
}

// ResolveRootID climbs parent_conversation_id links in conversation_summaries.db (strictly read-only)
// so a subagent conversation ID is always normalized back to its top-level user conversation ID.
// If the database or row does not exist, convID is returned unchanged.
func ResolveRootID(dbPath, convID string) string {
	id := strings.TrimSpace(convID)
	if id == "" {
		return ""
	}
	if dbPath == "" {
		dbPath = DefaultDBPath()
	}
	if _, err := os.Stat(dbPath); err != nil {
		return id
	}
	dsn := vault.SQLiteReadOnlyDSN(dbPath, 1000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return id
	}
	defer db.Close()

	seen := map[string]bool{id: true}
	cur := id
	for step := 0; step < 8; step++ {
		var parent string
		var depth int
		err := db.QueryRow(
			`SELECT COALESCE(parent_conversation_id, ''), COALESCE(nesting_depth, 0) FROM conversation_summaries WHERE conversation_id = ?`,
			cur,
		).Scan(&parent, &depth)
		if err != nil || depth <= 0 || strings.TrimSpace(parent) == "" {
			break
		}
		parent = strings.TrimSpace(parent)
		if seen[parent] {
			break
		}
		seen[parent] = true
		cur = parent
	}
	return cur
}

// Official agy SQLite step_type & status enums in conversations/<id>.db.
const (
	StepTypeUserInput  = 14
	StepTypePlanner    = 15
	StepTypeCheckpoint = 23
	StepTypeToolCall   = 132

	StepStatusPending    = 1
	StepStatusRunning    = 2
	StepStatusDone       = 3
	StepStatusGenerating = 8
	StepStatusWaiting    = 9
)

// ConvStepActivity captures real-time execution status from a conversation's private
// SQLite database (conversations/<id>.db), which is written exclusively by the single
// owning `agy` process and never clobbered by other terminals' summary reconciliation.
type ConvStepActivity struct {
	Known          bool
	HasActiveStep  bool
	HasWaitingStep bool
	LastStepIdx    int
	LastStepType   int
	LastStepStatus int
}

// InspectConversationSteps reads the latest 16 steps from conversations/<id>.db read-only
// (O(1) via PRIMARY KEY idx DESC) to detect active RUNNING/GENERATING/PENDING/WAITING steps.
func InspectConversationSteps(convDBPath string) ConvStepActivity {
	act := ConvStepActivity{LastStepIdx: -1}
	if strings.TrimSpace(convDBPath) == "" {
		return act
	}
	if _, err := os.Stat(convDBPath); err != nil {
		return act
	}
	db, err := sql.Open("sqlite", vault.SQLiteReadOnlyDSN(convDBPath, 500))
	if err != nil {
		return act
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	return queryConvStepActivity(db)
}

func queryConvStepActivity(db *sql.DB) ConvStepActivity {
	act := ConvStepActivity{LastStepIdx: -1}
	if db == nil {
		return act
	}
	rows, err := db.Query(`SELECT idx, step_type, status FROM steps ORDER BY idx DESC LIMIT 16`)
	if err != nil {
		return act
	}
	defer rows.Close()
	first := true
	for rows.Next() {
		var idx, stType, st int
		if err := rows.Scan(&idx, &stType, &st); err != nil {
			continue
		}
		act.Known = true
		if first {
			act.LastStepIdx = idx
			act.LastStepType = stType
			act.LastStepStatus = st
			first = false
		}
		switch st {
		case StepStatusPending, StepStatusRunning, StepStatusGenerating:
			act.HasActiveStep = true
		case StepStatusWaiting:
			act.HasActiveStep = true
			act.HasWaitingStep = true
		}
		// Never cross back past a USER_INPUT turn boundary: orphaned unfinished steps
		// from an earlier crashed turn must not pin the current finished turn as RUNNING.
		if stType == StepTypeUserInput {
			break
		}
	}
	return act
}

// LiveMeta holds lightweight real-time metadata for an active conversation.
type LiveMeta struct {
	Title          string
	Preview        string
	Running        bool
	Waiting        bool
	HasActiveStep  bool
	ActiveChild    bool
	LastStepIdx    int
	LastStepType   int
	LastStepStatus int
}

// MetaReader keeps lightweight read-only SQLite handles to conversation_summaries.db
// and the active conversation's private conversations/<id>.db for low-overhead (<0.2ms)
// live polling of conversation title (/rename) and tamper-proof run status.
type MetaReader struct {
	dbPath      string
	db          *sql.DB
	convID      string
	convDBPath  string
	convDB      *sql.DB
	cacheConvID string
	lastTitle   string
	lastPreview string
}

func OpenMetaReader(dbPath string) *MetaReader {
	if dbPath == "" {
		dbPath = DefaultDBPath()
	}
	return &MetaReader{dbPath: dbPath}
}

func (r *MetaReader) ensureOpen() bool {
	if r == nil {
		return false
	}
	if r.db != nil {
		return true
	}
	if _, err := os.Stat(r.dbPath); err != nil {
		return false
	}
	dsn := vault.SQLiteReadOnlyDSN(r.dbPath, 500)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return false
	}
	db.SetMaxOpenConns(1)
	r.db = db
	return true
}

func (r *MetaReader) ensureConvOpen(convID string) *sql.DB {
	if r == nil || convID == "" {
		return nil
	}
	targetPath := filepath.Join(convsDirFor(r.dbPath), convID+".db")
	if r.convDB != nil && r.convID == convID && r.convDBPath == targetPath {
		return r.convDB
	}
	if r.convDB != nil {
		_ = r.convDB.Close()
		r.convDB = nil
		r.convID = ""
		r.convDBPath = ""
	}
	if _, err := os.Stat(targetPath); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", vault.SQLiteReadOnlyDSN(targetPath, 500))
	if err != nil {
		return nil
	}
	db.SetMaxOpenConns(1)
	r.convDB = db
	r.convID = convID
	r.convDBPath = targetPath
	return r.convDB
}

func isMissingColumnErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such column")
}

func (r *MetaReader) hasActiveChildSubagent(convID string) bool {
	if r.db == nil || convID == "" {
		return false
	}
	var one int
	err := r.db.QueryRow(`
		SELECT 1
		FROM conversation_summaries
		WHERE parent_conversation_id = ?
		  AND (UPPER(status) IN ('CASCADE_RUN_STATUS_RUNNING','CASCADE_RUN_STATUS_BUSY') OR COALESCE(not_fully_idle, 0) != 0)
		LIMIT 1
	`, convID).Scan(&one)
	if err == nil {
		return one != 0
	}
	if isMissingColumnErr(err) {
		if err2 := r.db.QueryRow(`
			SELECT 1
			FROM conversation_summaries
			WHERE parent_conversation_id = ?
			  AND UPPER(status) IN ('CASCADE_RUN_STATUS_RUNNING','CASCADE_RUN_STATUS_BUSY')
			LIMIT 1
		`, convID).Scan(&one); err2 == nil {
			return one != 0
		}
	}
	return false
}

func (r *MetaReader) Lookup(convID string) (LiveMeta, bool) {
	id := strings.TrimSpace(convID)
	if id == "" {
		return LiveMeta{LastStepIdx: -1}, false
	}
	if id != r.cacheConvID {
		r.cacheConvID = id
		r.lastTitle = ""
		r.lastPreview = ""
	}
	var title, preview, status string
	var notFullyIdle int
	summaryOK := false
	if r.ensureOpen() {
		err := r.db.QueryRow(`
			SELECT COALESCE(title, ''), COALESCE(preview, ''), COALESCE(status, ''), COALESCE(not_fully_idle, 0)
			FROM conversation_summaries
			WHERE conversation_id = ?
		`, id).Scan(&title, &preview, &status, &notFullyIdle)
		if err == nil {
			summaryOK = true
		} else if isMissingColumnErr(err) {
			if err2 := r.db.QueryRow(`
				SELECT COALESCE(title, ''), COALESCE(preview, ''), COALESCE(status, '')
				FROM conversation_summaries
				WHERE conversation_id = ?
			`, id).Scan(&title, &preview, &status); err2 == nil {
				summaryOK = true
			}
		}
	}

	act := queryConvStepActivity(r.ensureConvOpen(id))
	if !summaryOK && !act.Known {
		return LiveMeta{LastStepIdx: -1}, false
	}

	if summaryOK {
		r.lastTitle = singleLine(title)
		r.lastPreview = singleLine(preview)
	}
	activeChild := false
	if summaryOK {
		activeChild = r.hasActiveChildSubagent(id)
	}

	up := strings.ToUpper(strings.TrimSpace(status))
	waiting := strings.Contains(up, "WAITING") || act.HasWaitingStep
	summaryRunning := summaryOK && (up == "CASCADE_RUN_STATUS_RUNNING" || up == "CASCADE_RUN_STATUS_BUSY" || strings.Contains(up, "WAITING") || notFullyIdle != 0)
	running := summaryRunning || act.HasActiveStep || activeChild
	return LiveMeta{
		Title:          r.lastTitle,
		Preview:        r.lastPreview,
		Running:        running,
		Waiting:        waiting,
		HasActiveStep:  act.HasActiveStep,
		ActiveChild:    activeChild,
		LastStepIdx:    act.LastStepIdx,
		LastStepType:   act.LastStepType,
		LastStepStatus: act.LastStepStatus,
	}, true
}

func (r *MetaReader) Close() {
	if r == nil {
		return
	}
	if r.convDB != nil {
		_ = r.convDB.Close()
		r.convDB = nil
		r.convID = ""
		r.convDBPath = ""
	}
	if r.db != nil {
		_ = r.db.Close()
		r.db = nil
	}
	r.cacheConvID = ""
	r.lastTitle = ""
	r.lastPreview = ""
}

// SchemaStatus summarizes read-only upstream schema compatibility for conversation_summaries.db.
type SchemaStatus struct {
	Exists        bool
	OK            bool
	Missing       []string
	TotalTopLevel int
	RunningCount  int
	Err           string
}

var requiredSummaryColumns = []string{
	"conversation_id",
	"title",
	"preview",
	"step_count",
	"last_modified_time",
	"workspace_uris",
	"status",
	"nesting_depth",
	"parent_conversation_id",
}

// CheckSchema inspects conversation_summaries.db read-only and verifies expected upstream columns.
func CheckSchema(dbPath string) SchemaStatus {
	if dbPath == "" {
		dbPath = DefaultDBPath()
	}
	if _, err := os.Stat(dbPath); err != nil {
		return SchemaStatus{Exists: false, Err: i18n.T("sessions.db_missing")}
	}
	dsn := vault.SQLiteReadOnlyDSN(dbPath, 1000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return SchemaStatus{Exists: true, Err: err.Error()}
	}
	defer db.Close()

	rows, err := db.Query(`PRAGMA table_info(conversation_summaries)`)
	if err != nil {
		return SchemaStatus{Exists: true, Err: err.Error()}
	}
	defer rows.Close()

	have := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			have[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	if len(have) == 0 {
		return SchemaStatus{Exists: true, Err: i18n.T("sessions.table_missing")}
	}
	var missing []string
	for _, col := range requiredSummaryColumns {
		if !have[col] {
			missing = append(missing, col)
		}
	}
	st := SchemaStatus{Exists: true, OK: len(missing) == 0, Missing: missing}
	if st.OK {
		_ = db.QueryRow(`SELECT COUNT(*) FROM conversation_summaries WHERE nesting_depth = 0 AND (parent_conversation_id IS NULL OR parent_conversation_id = '') AND (step_count > 0 OR TRIM(COALESCE(title, '')) != '' OR TRIM(COALESCE(preview, '')) != '')`).Scan(&st.TotalTopLevel)
		if have["not_fully_idle"] {
			_ = db.QueryRow(`SELECT COUNT(*) FROM conversation_summaries WHERE nesting_depth = 0 AND (parent_conversation_id IS NULL OR parent_conversation_id = '') AND (UPPER(status) IN ('CASCADE_RUN_STATUS_RUNNING','CASCADE_RUN_STATUS_BUSY') OR COALESCE(not_fully_idle,0) != 0)`).Scan(&st.RunningCount)
		} else {
			_ = db.QueryRow(`SELECT COUNT(*) FROM conversation_summaries WHERE nesting_depth = 0 AND (parent_conversation_id IS NULL OR parent_conversation_id = '') AND UPPER(status) IN ('CASCADE_RUN_STATUS_RUNNING','CASCADE_RUN_STATUS_BUSY')`).Scan(&st.RunningCount)
		}
	}
	return st
}

// ListActiveFirst returns top-level sessions with currently running sessions pinned to the top.
func ListActiveFirst(dbPath string, limit int) ([]Session, error) {
	list, err := List(dbPath, limit)
	if err != nil || len(list) == 0 {
		return list, err
	}
	running := make([]Session, 0, len(list))
	idle := make([]Session, 0, len(list))
	for _, s := range list {
		if s.Running {
			running = append(running, s)
		} else {
			idle = append(idle, s)
		}
	}
	return append(running, idle...), nil
}
