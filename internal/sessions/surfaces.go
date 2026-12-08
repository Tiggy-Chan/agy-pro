package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	SurfaceCLI     = "cli"
	SurfaceDesktop = "desktop"
	SurfaceAll     = "all"
)

// SurfaceTarget binds a logical surface name ("cli" or "desktop") to its data directory.
type SurfaceTarget struct {
	Name string
	Dir  string
}

func DesktopDBPath() string {
	return filepath.Join(vault.DesktopDir(), "conversation_summaries.db")
}

func DesktopPresenceDir() string {
	return filepath.Join(vault.DesktopDir(), "presence")
}

func SurfaceDirFor(surface string) string {
	if strings.EqualFold(strings.TrimSpace(surface), SurfaceDesktop) {
		return vault.DesktopDir()
	}
	return vault.AgyDir()
}

// SurfaceTargets resolves a surface selector ("cli", "desktop", "all") into concrete directories.
// Under "all", a surface is skipped if its root directory does not exist on this machine.
func SurfaceTargets(mode string) []SurfaceTarget {
	return surfaceTargetsWithDirs(mode, vault.AgyDir(), vault.DesktopDir())
}

// IsSafeConvID verifies that id is a single, non-traversing path component suitable
// for joining under conversations/, brain/, and presence/.
func IsSafeConvID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	if strings.TrimSpace(id) != id {
		return false
	}
	if strings.ContainsAny(id, "/\\\x00") {
		return false
	}
	return filepath.Base(id) == id
}

func surfaceTargetsWithDirs(mode, cliDir, desktopDir string) []SurfaceTarget {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case SurfaceDesktop, "app":
		return []SurfaceTarget{{Name: SurfaceDesktop, Dir: desktopDir}}
	case SurfaceAll:
		var out []SurfaceTarget
		cliInfo, cliErr := os.Stat(cliDir)
		if cliErr == nil {
			out = append(out, SurfaceTarget{Name: SurfaceCLI, Dir: cliDir})
		}
		if deskInfo, deskErr := os.Stat(desktopDir); deskErr == nil {
			// Avoid double-counting when cliDir and desktopDir resolve to the same directory (e.g. symlink).
			if cliErr != nil || !os.SameFile(cliInfo, deskInfo) {
				out = append(out, SurfaceTarget{Name: SurfaceDesktop, Dir: desktopDir})
			}
		}
		if len(out) == 0 {
			out = append(out, SurfaceTarget{Name: SurfaceCLI, Dir: cliDir})
		}
		return out
	default:
		return []SurfaceTarget{{Name: SurfaceCLI, Dir: cliDir}}
	}
}

// HasLocalConvStore reports whether agyDir actually owns conversations/<id>.db(.pb) or brain/<id>.
// Official Antigravity cross-indexes CLI and Desktop summaries into both conversation_summaries.db
// files, so this check determines which surface truly holds the conversation's files on disk.
func HasLocalConvStore(agyDir, convID string) bool {
	if strings.TrimSpace(agyDir) == "" || !IsSafeConvID(convID) {
		return false
	}
	for _, suf := range []string{".db", ".pb"} {
		if info, err := os.Stat(filepath.Join(agyDir, "conversations", convID+suf)); err == nil && !info.IsDir() {
			return true
		}
	}
	if info, err := os.Stat(filepath.Join(agyDir, "brain", convID)); err == nil && info.IsDir() {
		return true
	}
	return false
}

// SearchFullTextSurfaces runs FTS5 full-text search across CLI, Desktop, or both surfaces,
// deduplicating cross-indexed IDs in favor of the surface that owns the local .db / brain files.
func SearchFullTextSurfaces(mode, query string, limit int) ([]SearchHit, error) {
	return searchFullTextTargets(SurfaceTargets(mode), query, limit)
}

func searchFullTextTargets(targets []SurfaceTarget, query string, limit int) ([]SearchHit, error) {
	if limit <= 0 {
		limit = 30
	}
	if len(targets) == 1 {
		t := targets[0]
		hits, err := SearchFullText(filepath.Join(t.Dir, "conversation_summaries.db"), query, limit)
		if err != nil {
			return nil, err
		}
		for i := range hits {
			hits[i].Session.Surface = t.Name
		}
		return hits, nil
	}

	type mergedHit struct {
		hit    SearchHit
		owned  bool
		rank   int
	}
	byID := map[string]mergedHit{}
	var order []string
	var firstErr error
	anyOK := false

	for _, t := range targets {
		dbPath := filepath.Join(t.Dir, "conversation_summaries.db")
		hits, err := SearchFullText(dbPath, query, limit)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		anyOK = true
		for rank, h := range hits {
			h.Session.Surface = t.Name
			owned := HasLocalConvStore(t.Dir, h.Session.ID)
			key := strings.ToLower(strings.TrimSpace(h.Session.ID))
			if prev, exists := byID[key]; exists {
				// Prefer the surface that actually owns the conversation files on disk; break ties by recency.
				if (owned && !prev.owned) || (owned == prev.owned && h.Session.ModifiedAt.After(prev.hit.Session.ModifiedAt)) {
					byID[key] = mergedHit{hit: h, owned: owned, rank: prev.rank}
				}
				continue
			}
			byID[key] = mergedHit{hit: h, owned: owned, rank: rank}
			order = append(order, key)
		}
	}
	if !anyOK && firstErr != nil {
		return nil, firstErr
	}

	out := make([]SearchHit, 0, len(order))
	for _, key := range order {
		out = append(out, byID[key].hit)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri := byID[strings.ToLower(strings.TrimSpace(out[i].Session.ID))].rank
		rj := byID[strings.ToLower(strings.TrimSpace(out[j].Session.ID))].rank
		if ri != rj {
			return ri < rj
		}
		return out[i].Session.ModifiedAt.After(out[j].Session.ModifiedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListSurfaces lists historical conversations across CLI, Desktop, or both surfaces,
// deduplicating cross-indexed IDs in favor of the owning surface and sorting newest first.
func ListSurfaces(mode string, limit int) ([]Session, error) {
	return listTargets(SurfaceTargets(mode), limit)
}

func listTargets(targets []SurfaceTarget, limit int) ([]Session, error) {
	if limit <= 0 {
		limit = 300
	}
	if len(targets) == 1 {
		t := targets[0]
		list, err := List(filepath.Join(t.Dir, "conversation_summaries.db"), limit)
		if err != nil {
			return nil, err
		}
		for i := range list {
			list[i].Surface = t.Name
		}
		return list, nil
	}

	type entry struct {
		s     Session
		owned bool
	}
	byID := map[string]entry{}
	var firstErr error
	anyOK := false
	for _, t := range targets {
		list, err := List(filepath.Join(t.Dir, "conversation_summaries.db"), limit)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		anyOK = true
		for _, s := range list {
			s.Surface = t.Name
			owned := HasLocalConvStore(t.Dir, s.ID)
			key := strings.ToLower(strings.TrimSpace(s.ID))
			if prev, ok := byID[key]; ok {
				if owned && !prev.owned {
					byID[key] = entry{s: s, owned: true}
				} else if owned == prev.owned && s.ModifiedAt.After(prev.s.ModifiedAt) {
					byID[key] = entry{s: s, owned: owned}
				}
				continue
			}
			byID[key] = entry{s: s, owned: owned}
		}
	}
	if !anyOK && firstErr != nil {
		return nil, firstErr
	}

	out := make([]Session, 0, len(byID))
	for _, e := range byID {
		out = append(out, e.s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		return out[i].ModifiedAt.After(out[j].ModifiedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListOpenAllSurfaces detects live open conversations across BOTH CLI and Desktop presence locks.
func ListOpenAllSurfaces() ([]Session, error) {
	return listOpenTargets(SurfaceTargets(SurfaceAll))
}

func listOpenTargets(targets []SurfaceTarget) ([]Session, error) {
	type openEntry struct {
		s     Session
		owned bool
	}
	byID := map[string]openEntry{}
	for _, t := range targets {
		openList, err := ListOpen(
			filepath.Join(t.Dir, "conversation_summaries.db"),
			filepath.Join(t.Dir, "presence"),
		)
		if err != nil {
			continue
		}
		for _, s := range openList {
			s.Surface = t.Name
			owned := HasLocalConvStore(t.Dir, s.ID)
			key := strings.ToLower(strings.TrimSpace(s.ID))
			if prev, exists := byID[key]; exists {
				if (owned && !prev.owned) || (owned == prev.owned && s.ModifiedAt.After(prev.s.ModifiedAt)) {
					byID[key] = openEntry{s: s, owned: owned}
				}
				continue
			}
			byID[key] = openEntry{s: s, owned: owned}
		}
	}
	out := make([]Session, 0, len(byID))
	for _, e := range byID {
		out = append(out, e.s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		return out[i].ModifiedAt.After(out[j].ModifiedAt)
	})
	return out, nil
}

// ResolveSessionInSurfaces resolves a full UUID or unambiguous prefix across the selected surface(s),
// returning the matched Session and the concrete agyDir owning its local database/brain files.
func ResolveSessionInSurfaces(mode, idOrPrefix string) (Session, string, error) {
	return resolveSessionInTargets(SurfaceTargets(mode), idOrPrefix)
}

func resolveSessionInTargets(targets []SurfaceTarget, idOrPrefix string) (Session, string, error) {
	if len(targets) == 0 {
		return Session{}, "", fmt.Errorf("no surface directories configured")
	}
	trimmed := strings.TrimSpace(idOrPrefix)
	if trimmed != "" && !IsSafeConvID(trimmed) {
		return Session{}, "", fmt.Errorf("invalid conversation ID %q", idOrPrefix)
	}
	low := strings.ToLower(trimmed)
	list, _ := listTargets(targets, 1000)

	dirFor := func(surfName string) string {
		for _, t := range targets {
			if t.Name == surfName {
				return t.Dir
			}
		}
		return targets[0].Dir
	}

	if low == "" {
		if len(list) == 0 {
			return Session{}, "", fmt.Errorf("no conversations found")
		}
		s := list[0]
		return s, dirFor(s.Surface), nil
	}

	var hits []Session
	for _, s := range list {
		if strings.ToLower(s.ID) == low {
			hits = []Session{s}
			break
		}
		if strings.HasPrefix(strings.ToLower(s.ID), low) {
			hits = append(hits, s)
		}
	}
	if len(hits) == 1 {
		s := hits[0]
		ownerDir := dirFor(s.Surface)
		if !HasLocalConvStore(ownerDir, s.ID) {
			for _, t := range targets {
				if HasLocalConvStore(t.Dir, s.ID) {
					s.Surface = t.Name
					ownerDir = t.Dir
					break
				}
			}
		}
		return s, ownerDir, nil
	}
	if len(hits) > 1 {
		return Session{}, "", fmt.Errorf("ambiguous session prefix %q (%d matches)", idOrPrefix, len(hits))
	}

	// Fallback: check direct file existence on any target dir
	for _, t := range targets {
		if HasLocalConvStore(t.Dir, trimmed) {
			return Session{ID: trimmed, Title: trimmed, Surface: t.Name}, t.Dir, nil
		}
	}
	return Session{ID: trimmed, Title: trimmed, Surface: targets[0].Name}, targets[0].Dir, nil
}

// AuditDiskSurfaces audits storage across CLI, Desktop, or both surfaces combined,
// strictly checking each surface's presence/*.lock so active sessions are never marked reclaimable.
func AuditDiskSurfaces(mode string) DiskAuditReport {
	return auditDiskTargets(SurfaceTargets(mode))
}

func auditDiskTargets(targets []SurfaceTarget) DiskAuditReport {
	if len(targets) == 0 {
		return AuditDisk("", nil)
	}
	if len(targets) == 1 {
		rep := AuditDisk(targets[0].Dir, nil)
		for i := range rep.TopSessions {
			rep.TopSessions[i].Surface = targets[0].Name
		}
		return rep
	}

	merged := DiskAuditReport{}
	var dirs []string
	var allRows []DiskSessionRow
	for _, t := range targets {
		rep := AuditDisk(t.Dir, nil)
		dirs = append(dirs, rep.AgyDir)
		merged.ConversationsBytes += rep.ConversationsBytes
		merged.BrainBytes += rep.BrainBytes
		merged.LogsBytes += rep.LogsBytes
		merged.TotalBytes += rep.TotalBytes
		merged.SessionCount += rep.SessionCount
		merged.OldLogFiles = append(merged.OldLogFiles, rep.OldLogFiles...)
		merged.OldLogBytes += rep.OldLogBytes
		merged.OrphanBrainDirs = append(merged.OrphanBrainDirs, rep.OrphanBrainDirs...)
		merged.OrphanBrainBytes += rep.OrphanBrainBytes
		merged.ElapsedMs += rep.ElapsedMs
		for _, r := range rep.TopSessions {
			r.Surface = t.Name
			allRows = append(allRows, r)
		}
	}
	merged.AgyDir = strings.Join(dirs, " + ")
	sort.Slice(allRows, func(i, j int) bool { return allRows[i].TotalBytes > allRows[j].TotalBytes })
	if len(allRows) > 20 {
		allRows = allRows[:20]
	}
	merged.TopSessions = allRows
	return merged
}
