package sessions

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// SearchHit represents a single conversation matched by full-text search (FTS5)
// along with a contextual snippet marking matched terms between « and ».
type SearchHit struct {
	Session    Session
	Snippet    string
	MatchedIn  string // "user", "agent", or "title"
	FirstStep  int
	LastStep   int
}

const (
	SnippetMarkOpen  = "«"
	SnippetMarkClose = "»"
)

// BuildFTSQuery converts arbitrary user input into a safe FTS5 MATCH expression
// that never triggers syntax errors on punctuation, flags (--foo), paths, or CJK text.
func BuildFTSQuery(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.TrimSpace(f)
		if clean == "" {
			continue
		}
		escaped := strings.ReplaceAll(clean, `"`, `""`)
		// Enable prefix search for ASCII word tokens of length >= 2 (matches FTS5 prefix='1 2 3').
		if isPrefixEligible(clean) {
			parts = append(parts, `"`+escaped+`"*`)
		} else {
			parts = append(parts, `"`+escaped+`"`)
		}
	}
	return strings.Join(parts, " ")
}

func isPrefixEligible(s string) bool {
	if len(s) < 2 {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_') {
			return false
		}
	}
	return true
}

// SearchFullText queries official agy's read-only FTS5 index (`conversations_fts`)
// across all historical user prompts, agent replies, titles, and workspaces.
// Deduplicates by top-level conversation_id keeping the highest-ranked snippet.
func SearchFullText(dbPath, query string, limit int) ([]SearchHit, error) {
	ftsQ := BuildFTSQuery(query)
	if ftsQ == "" {
		return nil, nil
	}
	if dbPath == "" {
		dbPath = DefaultDBPath()
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 30
	}

	dsn := vault.SQLiteReadOnlyDSN(dbPath, 2000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	// Over-fetch chunks so deduplicating multiple chunks per conversation still yields `limit` unique sessions.
	chunkLimit := limit * 6
	if chunkLimit < 60 {
		chunkLimit = 60
	}

	// Columns in conversations_fts:
	// 10=title, 11=workspace, 12=project, 13=user_body, 14=agent_body
	rows, err := db.Query(`
		SELECT
			conversation_id,
			COALESCE(chunk_first_step, 0),
			COALESCE(chunk_last_step, 0),
			snippet(conversations_fts, 13, ?, ?, '…', 14),
			snippet(conversations_fts, 14, ?, ?, '…', 14),
			snippet(conversations_fts, 10, ?, ?, '…', 12)
		FROM conversations_fts
		WHERE conversations_fts MATCH ?
		ORDER BY bm25(conversations_fts)
		LIMIT ?
	`, SnippetMarkOpen, SnippetMarkClose, SnippetMarkOpen, SnippetMarkClose, SnippetMarkOpen, SnippetMarkClose, ftsQ, chunkLimit)
	if err != nil {
		// Graceful fallback if an older agy DB lacks conversations_fts
		return fallbackSummarySearch(db, dbPath, query, limit)
	}
	defer rows.Close()

	type rawHit struct {
		convID    string
		firstStep int
		lastStep  int
		snippet   string
		matchedIn string
	}
	seen := map[string]bool{}
	var ordered []rawHit
	for rows.Next() {
		var cid, uSnip, aSnip, tSnip string
		var firstStep, lastStep int
		if err := rows.Scan(&cid, &firstStep, &lastStep, &uSnip, &aSnip, &tSnip); err != nil {
			continue
		}
		cid = strings.TrimSpace(cid)
		if cid == "" || seen[cid] {
			continue
		}
		snip, where := pickBestSnippet(uSnip, aSnip, tSnip)
		seen[cid] = true
		ordered = append(ordered, rawHit{
			convID:    cid,
			firstStep: firstStep,
			lastStep:  lastStep,
			snippet:   snip,
			matchedIn: where,
		})
		if len(ordered) >= limit {
			break
		}
	}
	if len(ordered) == 0 {
		return nil, nil
	}

	// Hydrate matching sessions from conversation_summaries in a single query.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ordered)), ",")
	args := make([]any, len(ordered))
	for i, h := range ordered {
		args[i] = h.convID
	}
	q := fmt.Sprintf(`
		SELECT conversation_id, COALESCE(title, ''), COALESCE(preview, ''), COALESCE(step_count, 0),
		       COALESCE(last_modified_time, ''), COALESCE(workspace_uris, ''), COALESCE(status, ''),
		       COALESCE(nesting_depth, 0), COALESCE(parent_conversation_id, '')
		FROM conversation_summaries
		WHERE conversation_id IN (%s)
	`, placeholders)
	sMap := map[string]Session{}
	if sRows, qErr := db.Query(q, args...); qErr == nil {
		defer sRows.Close()
		for sRows.Next() {
			var id, title, preview, modRaw, wsRaw, status, parent string
			var steps, depth int
			if sRows.Scan(&id, &title, &preview, &steps, &modRaw, &wsRaw, &status, &depth, &parent) != nil {
				continue
			}
			if depth > 0 || strings.TrimSpace(parent) != "" {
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
			up := strings.ToUpper(strings.TrimSpace(status))
			sMap[id] = Session{
				ID:         id,
				Title:      tClean,
				Preview:    pClean,
				Steps:      steps,
				ModifiedAt: parseDBTime(modRaw),
				Workspaces: ParseWorkspaceURIs(wsRaw),
				Running:    up == "CASCADE_RUN_STATUS_RUNNING" || up == "CASCADE_RUN_STATUS_BUSY",
			}
		}
	}

	subCounts := loadSubagentCounts(db)
	hits := make([]SearchHit, 0, len(ordered))
	sessSlice := make([]Session, 0, len(ordered))
	for _, h := range ordered {
		s, ok := sMap[h.convID]
		if !ok {
			continue
		}
		s.Subagents = subCounts[s.ID]
		sessSlice = append(sessSlice, s)
		hits = append(hits, SearchHit{
			Session:   s,
			Snippet:   h.snippet,
			MatchedIn: h.matchedIn,
			FirstStep: h.firstStep,
			LastStep:  h.lastStep,
		})
	}
	PopulateMetrics(agyDirFor(dbPath), sessSlice)
	for i := range hits {
		hits[i].Session = sessSlice[i]
	}
	return hits, nil
}

func pickBestSnippet(userSnip, agentSnip, titleSnip string) (string, string) {
	u := singleLine(userSnip)
	a := singleLine(agentSnip)
	t := singleLine(titleSnip)
	if strings.Contains(u, SnippetMarkOpen) {
		return u, "user"
	}
	if strings.Contains(a, SnippetMarkOpen) {
		return a, "agent"
	}
	if strings.Contains(t, SnippetMarkOpen) {
		return t, "title"
	}
	if u != "" {
		return u, "user"
	}
	if a != "" {
		return a, "agent"
	}
	return t, "title"
}

func fallbackSummarySearch(db *sql.DB, dbPath, query string, limit int) ([]SearchHit, error) {
	list, err := List(dbPath, 300)
	if err != nil {
		return nil, err
	}
	var out []SearchHit
	for _, s := range list {
		if s.MatchesQuery(query) {
			snip := s.Preview
			if snip == "" {
				snip = s.Title
			}
			out = append(out, SearchHit{
				Session:   s,
				Snippet:   snip,
				MatchedIn: "title",
			})
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}
