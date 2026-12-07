package sessions

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type diskCacheEntry struct {
	checkedAt time.Time
	bytes     int64
}

var (
	diskCacheMu sync.RWMutex
	diskCache   = map[string]diskCacheEntry{}
)

// FmtBytes formats a byte count compactly (e.g. 1.18 GB, 220.9 MB, 48 KB).
func FmtBytes(b int64) string {
	switch {
	case b <= 0:
		return "0 B"
	case b >= 1_000_000_000:
		return fmt.Sprintf("%.2f GB", float64(b)/1e9)
	case b >= 100_000_000:
		return fmt.Sprintf("%.0f MB", float64(b)/1e6)
	case b >= 1_000_000:
		return fmt.Sprintf("%.1f MB", float64(b)/1e6)
	case b >= 1_000:
		return fmt.Sprintf("%.0f KB", float64(b)/1e3)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func convDBBytes(convsDir, convID string) int64 {
	var sum int64
	for _, suf := range []string{".db", ".db-wal", ".db-shm"} {
		if info, err := os.Stat(filepath.Join(convsDir, convID+suf)); err == nil && !info.IsDir() {
			sum += info.Size()
		}
	}
	return sum
}

// SessionDiskUsage computes total local storage (conversations/<id>.db* + brain/<id>/)
// for a single session, cached for 30s so TUI redraws stay sub-millisecond.
func SessionDiskUsage(agyDir, convID string) int64 {
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return 0
	}
	if strings.TrimSpace(agyDir) == "" {
		agyDir = vault.AgyDir()
	}
	key := agyDir + "|" + convID
	now := time.Now()
	diskCacheMu.RLock()
	if ent, ok := diskCache[key]; ok && now.Sub(ent.checkedAt) < 30*time.Second {
		diskCacheMu.RUnlock()
		return ent.bytes
	}
	diskCacheMu.RUnlock()

	total := convDBBytes(filepath.Join(agyDir, "conversations"), convID)
	brainPath := filepath.Join(agyDir, "brain", convID)
	if info, err := os.Stat(brainPath); err == nil && info.IsDir() {
		total += dirSizeBytes(brainPath)
	}

	diskCacheMu.Lock()
	diskCache[key] = diskCacheEntry{checkedAt: now, bytes: total}
	diskCacheMu.Unlock()
	return total
}

type DiskSessionRow struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Steps      int    `json:"steps"`
	DBBytes    int64  `json:"db_bytes"`
	BrainBytes int64  `json:"brain_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Open       bool   `json:"open"`
	Surface    string `json:"surface,omitempty"`
}

type DiskAuditReport struct {
	AgyDir             string           `json:"agy_dir"`
	ConversationsBytes int64            `json:"conversations_bytes"`
	BrainBytes         int64            `json:"brain_bytes"`
	LogsBytes          int64            `json:"logs_bytes"`
	TotalBytes         int64            `json:"total_bytes"`
	SessionCount       int              `json:"session_count"`
	TopSessions        []DiskSessionRow `json:"top_sessions"`
	OldLogFiles        []string         `json:"old_log_files,omitempty"`
	OldLogBytes        int64            `json:"old_log_bytes"`
	OrphanBrainDirs    []string         `json:"orphan_brain_dirs,omitempty"`
	OrphanBrainBytes   int64            `json:"orphan_brain_bytes"`
	ElapsedMs          int64            `json:"elapsed_ms"`
}

func (r DiskAuditReport) ReclaimableBytes() int64 {
	return r.OldLogBytes + r.OrphanBrainBytes
}

// AuditDisk inspects ~/.gemini/antigravity-cli/ strictly read-only to report storage breakdown,
// heaviest historical sessions, and safe-to-reclaim bloat (logs >7d + orphan brain dirs).
func AuditDisk(agyDir string, openIDs map[string]bool) DiskAuditReport {
	t0 := time.Now()
	if strings.TrimSpace(agyDir) == "" {
		agyDir = vault.AgyDir()
	}
	if openIDs == nil {
		openIDs = map[string]bool{}
		if ids, err := FindOpenConversationIDs(filepath.Join(agyDir, "presence")); err == nil {
			for _, id := range ids {
				openIDs[id] = true
			}
		}
	}

	rep := DiskAuditReport{AgyDir: agyDir}
	convsDir := filepath.Join(agyDir, "conversations")
	brainDir := filepath.Join(agyDir, "brain")
	logDir := filepath.Join(agyDir, "log")

	// 1. Load summary metadata for titles/steps
	metaByID := map[string]Session{}
	if list, err := List(filepath.Join(agyDir, "conversation_summaries.db"), 2000); err == nil {
		for _, s := range list {
			metaByID[s.ID] = s
		}
	}

	// 2. Scan conversations/*.db*
	dbBytesByID := map[string]int64{}
	if entries, err := os.ReadDir(convsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			sz := info.Size()
			rep.ConversationsBytes += sz
			name := e.Name()
			var cid string
			switch {
			case strings.HasSuffix(name, ".db"):
				cid = strings.TrimSuffix(name, ".db")
			case strings.HasSuffix(name, ".db-wal"):
				cid = strings.TrimSuffix(name, ".db-wal")
			case strings.HasSuffix(name, ".db-shm"):
				cid = strings.TrimSuffix(name, ".db-shm")
			}
			if len(cid) == 36 {
				dbBytesByID[cid] += sz
			}
		}
	}

	// 3. Scan brain/<uuid> sizes concurrently
	brainBytesByID := map[string]int64{}
	if entries, err := os.ReadDir(brainDir); err == nil {
		var dirs []string
		for _, e := range entries {
			if e.IsDir() && len(e.Name()) == 36 {
				dirs = append(dirs, e.Name())
			}
		}
		var mu sync.Mutex
		workers := 8
		if len(dirs) < workers {
			workers = len(dirs)
		}
		if workers > 0 {
			jobs := make(chan string, len(dirs))
			for _, d := range dirs {
				jobs <- d
			}
			close(jobs)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for cid := range jobs {
						sz := dirSizeBytes(filepath.Join(brainDir, cid))
						mu.Lock()
						brainBytesByID[cid] = sz
						rep.BrainBytes += sz
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
		}
	}

	// 4. Scan log/ (identify logs older than 7 days, never touching active cli.log symlink target)
	activeLogTarget := ""
	if resolved, err := filepath.EvalSymlinks(filepath.Join(agyDir, "cli.log")); err == nil {
		activeLogTarget = filepath.Clean(resolved)
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	if entries, err := os.ReadDir(logDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			sz := info.Size()
			rep.LogsBytes += sz
			full := filepath.Clean(filepath.Join(logDir, e.Name()))
			if full == activeLogTarget {
				continue
			}
			if info.ModTime().Before(cutoff) {
				rep.OldLogFiles = append(rep.OldLogFiles, full)
				rep.OldLogBytes += sz
			}
		}
	}
	sort.Strings(rep.OldLogFiles)

	// 5. Build per-session leaderboard & identify orphan brain directories (no DB, not open)
	allIDs := map[string]bool{}
	for cid := range dbBytesByID {
		allIDs[cid] = true
	}
	for cid := range brainBytesByID {
		allIDs[cid] = true
		if dbBytesByID[cid] == 0 && !openIDs[cid] {
			rep.OrphanBrainDirs = append(rep.OrphanBrainDirs, filepath.Join(brainDir, cid))
			rep.OrphanBrainBytes += brainBytesByID[cid]
		}
	}
	sort.Strings(rep.OrphanBrainDirs)

	rows := make([]DiskSessionRow, 0, len(allIDs))
	for cid := range allIDs {
		dbSz := dbBytesByID[cid]
		brSz := brainBytesByID[cid]
		tot := dbSz + brSz
		if tot == 0 {
			continue
		}
		title := cid[:8]
		steps := 0
		if s, ok := metaByID[cid]; ok {
			title = s.Title
			steps = s.Steps
		}
		rows = append(rows, DiskSessionRow{
			ID:         cid,
			Title:      title,
			Steps:      steps,
			DBBytes:    dbSz,
			BrainBytes: brSz,
			TotalBytes: tot,
			Open:       openIDs[cid],
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].TotalBytes != rows[j].TotalBytes {
			return rows[i].TotalBytes > rows[j].TotalBytes
		}
		return rows[i].ID < rows[j].ID
	})
	rep.SessionCount = len(rows)
	if len(rows) > 10 {
		rep.TopSessions = rows[:10]
	} else {
		rep.TopSessions = rows
	}
	rep.TotalBytes = rep.ConversationsBytes + rep.BrainBytes + rep.LogsBytes
	rep.ElapsedMs = time.Since(t0).Milliseconds()
	return rep
}

// CleanSafe removes ONLY verified safe-to-reclaim bloat from rep:
// old CLI log files (>7d, never active cli.log) and orphan brain directories with no DB.
// Never touches any real conversation DB or open session.
func CleanSafe(rep DiskAuditReport) (freedBytes int64, removedItems int) {
	for _, p := range rep.OldLogFiles {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			sz := info.Size()
			if os.Remove(p) == nil {
				freedBytes += sz
				removedItems++
			}
		}
	}
	for _, dir := range rep.OrphanBrainDirs {
		sz := dirSizeBytes(dir)
		if os.RemoveAll(dir) == nil {
			freedBytes += sz
			removedItems++
		}
	}
	return freedBytes, removedItems
}
