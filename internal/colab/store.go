package colab

import (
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

// Store persists Colab runtime sessions, cached CCU snapshots, and billing metadata
// inside <StateDir>/colab/ using atomic 0o600 writes.
type Store struct {
	Dir          string
	SessionsFile string
	StateFile    string
	LockFile     string
	mu           sync.Mutex
}

type PersistedState struct {
	Billing   map[string]*AccountBilling `json:"billing,omitempty"`
	Snapshots map[string]*AccountStatus  `json:"snapshots,omitempty"`
}

func NewStore(stateDir string) *Store {
	if stateDir == "" {
		stateDir = vault.DefaultStateDir()
	}
	dir := filepath.Join(stateDir, "colab")
	return &Store{
		Dir:          dir,
		SessionsFile: filepath.Join(dir, "sessions.json"),
		StateFile:    filepath.Join(dir, "state.json"),
		LockFile:     filepath.Join(dir, ".lock"),
	}
}

func (s *Store) withLock(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(s.LockFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		_ = vault.LockFileExclusive(lf)
		defer func() {
			_ = vault.UnlockFile(lf)
			_ = lf.Close()
		}()
	}
	return fn()
}

func (s *Store) LoadState() *PersistedState {
	ps := &PersistedState{
		Billing:   map[string]*AccountBilling{},
		Snapshots: map[string]*AccountStatus{},
	}
	data, err := os.ReadFile(s.StateFile)
	if err != nil {
		return ps
	}
	if err := json.Unmarshal(data, ps); err != nil {
		return &PersistedState{
			Billing:   map[string]*AccountBilling{},
			Snapshots: map[string]*AccountStatus{},
		}
	}
	if ps.Billing == nil {
		ps.Billing = map[string]*AccountBilling{}
	}
	if ps.Snapshots == nil {
		ps.Snapshots = map[string]*AccountStatus{}
	}
	return ps
}

func (s *Store) SaveState(ps *PersistedState) error {
	if ps == nil {
		return nil
	}
	data, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return err
	}
	return vault.AtomicWriteFile(s.StateFile, data, 0o600)
}

func (s *Store) UpdateState(fn func(*PersistedState)) error {
	return s.withLock(func() error {
		ps := s.LoadState()
		fn(ps)
		return s.SaveState(ps)
	})
}

func (s *Store) LoadSessions() map[string]*SessionRecord {
	out := map[string]*SessionRecord{}
	data, err := os.ReadFile(s.SessionsFile)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(data, &out)
	return out
}

func (s *Store) SaveSessions(sessions map[string]*SessionRecord) error {
	if sessions == nil {
		sessions = map[string]*SessionRecord{}
	}
	data, err := json.MarshalIndent(sessions, "", "  ")
	if err != nil {
		return err
	}
	return vault.AtomicWriteFile(s.SessionsFile, data, 0o600)
}

func (s *Store) PutSession(rec *SessionRecord) error {
	if rec == nil || strings.TrimSpace(rec.Name) == "" {
		return errors.New("session name required")
	}
	return s.withLock(func() error {
		all := s.LoadSessions()
		cp := *rec
		all[rec.Name] = &cp
		return s.SaveSessions(all)
	})
}

func (s *Store) GetSession(name string) *SessionRecord {
	all := s.LoadSessions()
	if rec, ok := all[name]; ok && rec != nil {
		cp := *rec
		return &cp
	}
	return nil
}

func (s *Store) RemoveSession(name string) error {
	return s.withLock(func() error {
		all := s.LoadSessions()
		if _, ok := all[name]; !ok {
			return nil
		}
		delete(all, name)
		return s.SaveSessions(all)
	})
}

func (s *Store) RemoveByEndpoint(endpoint string) error {
	return s.withLock(func() error {
		all := s.LoadSessions()
		changed := false
		for k, v := range all {
			if v != nil && v.Endpoint == endpoint {
				delete(all, k)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return s.SaveSessions(all)
	})
}

// ListSessionsSorted returns persisted sessions ordered by CreatedAt descending, then Name.
func (s *Store) ListSessionsSorted(emailFilter string) []*SessionRecord {
	all := s.LoadSessions()
	normFilter := strings.ToLower(strings.TrimSpace(emailFilter))
	out := make([]*SessionRecord, 0, len(all))
	for _, r := range all {
		if r == nil {
			continue
		}
		if normFilter != "" && strings.ToLower(r.Email) != normFilter {
			continue
		}
		cp := *r
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ReconcileAccount updates local sessions for one account against live cloud assignments:
// prunes dead sessions, refreshes runtime proxy tokens/URLs on surviving sessions,
// and adopts orphaned cloud VMs (e.g. opened from Colab Web) under a deterministic short name.
func (s *Store) ReconcileAccount(email string, live []Assignment) []*SessionRecord {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	var active []*SessionRecord
	_ = s.withLock(func() error {
		all := s.LoadSessions()

		byEndpoint := make(map[string]Assignment, len(live))
		for _, a := range live {
			byEndpoint[a.Endpoint] = a
		}

		seenEndpoints := make(map[string]bool, len(live))
		changed := false

		for name, rec := range all {
			if rec == nil || strings.ToLower(rec.Email) != normEmail {
				continue
			}
			a, ok := byEndpoint[rec.Endpoint]
			if !ok {
				delete(all, name)
				changed = true
				continue
			}
			seenEndpoints[rec.Endpoint] = true
			if a.Proxy.Token != "" && (rec.Token != a.Proxy.Token || !rec.TokenExpiresAt.Equal(a.Proxy.ExpiresAt)) {
				rec.Token = a.Proxy.Token
				rec.TokenExpiresAt = a.Proxy.ExpiresAt
				changed = true
			}
			if a.Proxy.URL != "" && rec.URL != a.Proxy.URL {
				rec.URL = a.Proxy.URL
				changed = true
			}
			newAccel := HardwareLabel(a.Accelerator)
			newVar := a.VariantLabel()
			newShape := a.MachineShape.DisplayLabel()
			if rec.Accelerator != newAccel || rec.Variant != newVar || rec.Shape != newShape {
				rec.Accelerator = newAccel
				rec.Variant = newVar
				rec.Shape = newShape
				changed = true
			}
			cp := *rec
			active = append(active, &cp)
		}

		// Adopt live assignments not yet tracked locally
		for _, a := range live {
			if seenEndpoints[a.Endpoint] {
				continue
			}
			hw := strings.ToLower(HardwareLabel(a.Accelerator))
			shortEP := shortEndpointID(a.Endpoint)
			name := fmt.Sprintf("%s-%s", hw, shortEP)
			if existing, exists := all[name]; exists && existing.Endpoint != a.Endpoint {
				name = fmt.Sprintf("%s-%s-%d", hw, shortEP, time.Now().Unix()%1000)
			}
			rec := &SessionRecord{
				Name:           name,
				Email:          normEmail,
				Endpoint:       a.Endpoint,
				URL:            a.Proxy.URL,
				Token:          a.Proxy.Token,
				TokenExpiresAt: a.Proxy.ExpiresAt,
				Variant:        a.VariantLabel(),
				Accelerator:    HardwareLabel(a.Accelerator),
				Shape:          a.MachineShape.DisplayLabel(),
				CreatedAt:      time.Now().UTC(),
			}
			all[name] = rec
			changed = true
			cp := *rec
			active = append(active, &cp)
		}

		if changed {
			return s.SaveSessions(all)
		}
		return nil
	})

	sort.Slice(active, func(i, j int) bool { return active[i].Name < active[j].Name })
	return active
}

func shortEndpointID(ep string) string {
	parts := strings.Split(ep, "-")
	tail := parts[len(parts)-1]
	if len(tail) > 6 {
		tail = tail[:6]
	}
	if tail == "" {
		return "vm"
	}
	return strings.ToLower(tail)
}

// ResolveSession selects a session by explicit name/endpoint prefix, or the sole active session.
func ResolveSession(sessions []*SessionRecord, nameOrEP string) (*SessionRecord, error) {
	q := strings.TrimSpace(nameOrEP)
	if len(sessions) == 0 {
		return nil, errors.New("no active Colab sessions found (create one with `agy-pro colab new`)")
	}
	if q == "" {
		if len(sessions) == 1 {
			return sessions[0], nil
		}
		names := make([]string, 0, len(sessions))
		for _, s := range sessions {
			names = append(names, s.Name)
		}
		return nil, fmt.Errorf("multiple active Colab sessions (%s); specify one with -s <name>", strings.Join(names, ", "))
	}
	low := strings.ToLower(q)
	for _, s := range sessions {
		if strings.ToLower(s.Name) == low || strings.ToLower(s.Endpoint) == low {
			return s, nil
		}
	}
	var hits []*SessionRecord
	for _, s := range sessions {
		if strings.Contains(strings.ToLower(s.Name), low) || strings.Contains(strings.ToLower(s.Endpoint), low) {
			hits = append(hits, s)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) > 1 {
		names := make([]string, 0, len(hits))
		for _, h := range hits {
			names = append(names, h.Name)
		}
		return nil, fmt.Errorf("ambiguous session %q matches: %s", q, strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("Colab session %q not found", q)
}
