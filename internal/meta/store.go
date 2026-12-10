package meta

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Entry holds persistent organization metadata for a directory or session.
type Entry struct {
	Project string   `json:"project,omitempty"`
	Tags    []string `json:"tags,omitempty"`
}

// PinnedDir is a persistent bookmarked directory shown in the sidebar even when
// no tmux session is currently running in it.
type PinnedDir struct {
	Dir   string   `json:"dir"`
	Host  string   `json:"host,omitempty"`
	Label string   `json:"label,omitempty"`
	Tags  []string `json:"tags,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// Store persists project, tag, and pinned-directory metadata across restarts in a single JSON file.
type Store struct {
	mu         sync.Mutex
	path       string
	modTime    time.Time
	ByDir      map[string]Entry `json:"by_dir"`
	BySession  map[string]Entry `json:"by_session"`
	PinnedDirs []PinnedDir      `json:"pinned_dirs"`
}

// DefaultPath returns ~/.local/state/ntmux/meta.json (respecting XDG_STATE_HOME).
func DefaultPath() string {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "ntmux", "meta.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ntmux-meta.json"
	}
	return filepath.Join(home, ".local", "state", "ntmux", "meta.json")
}

// Open loads (or initializes) a Store at path.
func Open(path string) *Store {
	if path == "" {
		path = DefaultPath()
	}
	s := &Store{
		path:      path,
		ByDir:     map[string]Entry{},
		BySession: map[string]Entry{},
	}
	_ = s.reloadLocked()
	return s
}

func (s *Store) reloadLocked() error {
	fi, err := os.Stat(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !s.modTime.IsZero() && fi.ModTime().Equal(s.modTime) {
		return nil
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	var disk struct {
		ByDir      map[string]Entry `json:"by_dir"`
		BySession  map[string]Entry `json:"by_session"`
		PinnedDirs []PinnedDir      `json:"pinned_dirs"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		return err
	}
	if disk.ByDir != nil {
		s.ByDir = disk.ByDir
	}
	if disk.BySession != nil {
		s.BySession = disk.BySession
	}
	s.PinnedDirs = disk.PinnedDirs
	s.modTime = fi.ModTime()
	return nil
}

func (s *Store) saveLocked() error {
	// Notes, tags and pinned folders describe what the user is working on: keep them private.
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	pinned := s.PinnedDirs
	if pinned == nil {
		pinned = []PinnedDir{}
	}
	raw, err := json.MarshalIndent(map[string]any{
		"by_dir":      s.ByDir,
		"by_session":  s.BySession,
		"pinned_dirs": pinned,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(s.path), ".meta-*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(raw); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if fi, err := os.Stat(s.path); err == nil {
		s.modTime = fi.ModTime()
	}
	return nil
}

// Lookup merges saved project and tags for (sessionID, dir) with tmux-level overrides.
func (s *Store) Lookup(sessionID, dir, tmuxProject string, tmuxTags []string) (project string, tags []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	dirKey := cleanDir(dir)
	dEntry := s.ByDir[dirKey]
	sEntry := s.BySession[sessionID]

	switch {
	case strings.TrimSpace(tmuxProject) != "":
		project = strings.TrimSpace(tmuxProject)
	case sEntry.Project != "":
		project = sEntry.Project
	case dEntry.Project != "":
		project = dEntry.Project
	}

	tags = NormalizeTags(append(append(append([]string{}, dEntry.Tags...), sEntry.Tags...), tmuxTags...))
	return project, tags
}

// SetProject persists a project override for both the session ID and its working directory.
func (s *Store) SetProject(sessionID, dir, project string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	project = strings.TrimSpace(project)
	if sessionID != "" {
		e := s.BySession[sessionID]
		e.Project = project
		s.BySession[sessionID] = e
	}
	if dirKey := cleanDir(dir); dirKey != "" {
		e := s.ByDir[dirKey]
		e.Project = project
		s.ByDir[dirKey] = e
	}
	return s.saveLocked()
}

// SetTags replaces the persistent tag set for a session and updates its directory tags.
func (s *Store) SetTags(sessionID, dir string, tags []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	clean := NormalizeTags(tags)
	if sessionID != "" {
		e := s.BySession[sessionID]
		e.Tags = clean
		s.BySession[sessionID] = e
	}
	if dirKey := cleanDir(dir); dirKey != "" {
		e := s.ByDir[dirKey]
		e.Tags = clean
		s.ByDir[dirKey] = e
	}
	return clean, s.saveLocked()
}

// AddTags appends tags to both the session and directory metadata.
func (s *Store) AddTags(sessionID, dir string, toAdd []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	dirKey := cleanDir(dir)
	merged := append([]string{}, s.ByDir[dirKey].Tags...)
	merged = append(merged, s.BySession[sessionID].Tags...)
	merged = append(merged, toAdd...)
	clean := NormalizeTags(merged)

	if sessionID != "" {
		e := s.BySession[sessionID]
		e.Tags = clean
		s.BySession[sessionID] = e
	}
	if dirKey != "" {
		e := s.ByDir[dirKey]
		e.Tags = clean
		s.ByDir[dirKey] = e
	}
	return clean, s.saveLocked()
}

// RemoveTags removes tags from both the session and directory metadata.
func (s *Store) RemoveTags(sessionID, dir string, toRemove []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	rem := make(map[string]bool, len(toRemove))
	for _, t := range NormalizeTags(toRemove) {
		rem[t] = true
	}

	filter := func(in []string) []string {
		var out []string
		for _, t := range NormalizeTags(in) {
			if !rem[t] {
				out = append(out, t)
			}
		}
		return out
	}

	dirKey := cleanDir(dir)
	merged := append([]string{}, s.ByDir[dirKey].Tags...)
	merged = append(merged, s.BySession[sessionID].Tags...)
	clean := filter(merged)

	if sessionID != "" {
		e := s.BySession[sessionID]
		e.Tags = filter(e.Tags)
		s.BySession[sessionID] = e
	}
	if dirKey != "" {
		e := s.ByDir[dirKey]
		e.Tags = filter(e.Tags)
		s.ByDir[dirKey] = e
	}
	return clean, s.saveLocked()
}

// RenameSession migrates session-keyed metadata when a session is renamed.
func (s *Store) RenameSession(oldID, newID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()
	if e, ok := s.BySession[oldID]; ok {
		s.BySession[newID] = e
		delete(s.BySession, oldID)
		return s.saveLocked()
	}
	return nil
}

// ParseTagCSV splits a comma-separated tag list into normalized tags.
func ParseTagCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return NormalizeTags(strings.Split(raw, ","))
}

// NormalizeTags trims, lowercases, deduplicates, and sorts tags.
func NormalizeTags(tags []string) []string {
	seen := make(map[string]bool, len(tags))
	var out []string
	for _, t := range tags {
		t = strings.ToLower(strings.TrimSpace(t))
		t = strings.Trim(t, "#,")
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func cleanDir(d string) string {
	d = strings.TrimSpace(d)
	if d == "" {
		return ""
	}
	if d == "~" || strings.HasPrefix(d, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if d == "~" {
				d = home
			} else {
				d = filepath.Join(home, d[2:])
			}
		}
	}
	return filepath.Clean(d)
}

func normHost(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return "local"
	}
	return h
}

// ListPinnedDirs returns all pinned directories sorted by label/basename, then path.
func (s *Store) ListPinnedDirs() []PinnedDir {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	out := make([]PinnedDir, len(s.PinnedDirs))
	copy(out, s.PinnedDirs)
	for i := range out {
		out[i].Host = normHost(out[i].Host)
		out[i].Dir = cleanDir(out[i].Dir)
		if out[i].Label == "" {
			out[i].Label = filepath.Base(out[i].Dir)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li := strings.ToLower(out[i].Label)
		lj := strings.ToLower(out[j].Label)
		if li != lj {
			return li < lj
		}
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Dir < out[j].Dir
	})
	return out
}

// PinDir adds or updates a pinned directory entry keyed by (host, dir).
func (s *Store) PinDir(p PinnedDir) (PinnedDir, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	p.Host = normHost(p.Host)
	p.Dir = cleanDir(p.Dir)
	if p.Dir == "" {
		return PinnedDir{}, errors.New("dir is required")
	}
	p.Label = strings.TrimSpace(p.Label)
	if p.Label == "" {
		p.Label = filepath.Base(p.Dir)
	}
	p.Tags = NormalizeTags(p.Tags)
	p.Note = strings.TrimSpace(p.Note)

	updated := false
	for i := range s.PinnedDirs {
		if normHost(s.PinnedDirs[i].Host) == p.Host && cleanDir(s.PinnedDirs[i].Dir) == p.Dir {
			s.PinnedDirs[i] = p
			updated = true
			break
		}
	}
	if !updated {
		s.PinnedDirs = append(s.PinnedDirs, p)
	}
	if err := s.saveLocked(); err != nil {
		return PinnedDir{}, err
	}
	return p, nil
}

// UnpinDir removes a pinned directory keyed by (host, dir).
func (s *Store) UnpinDir(host, dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	h := normHost(host)
	d := cleanDir(dir)
	kept := s.PinnedDirs[:0]
	for _, item := range s.PinnedDirs {
		if normHost(item.Host) == h && cleanDir(item.Dir) == d {
			continue
		}
		kept = append(kept, item)
	}
	s.PinnedDirs = kept
	return s.saveLocked()
}

// RepointDir updates a pinned directory's path (e.g. after a folder is moved/renamed).
func (s *Store) RepointDir(host, oldDir, newDir string) (PinnedDir, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked()

	h := normHost(host)
	oldKey := cleanDir(oldDir)
	newKey := cleanDir(newDir)
	if newKey == "" {
		return PinnedDir{}, errors.New("new dir is required")
	}
	for i := range s.PinnedDirs {
		if normHost(s.PinnedDirs[i].Host) == h && cleanDir(s.PinnedDirs[i].Dir) == oldKey {
			// If the destination is already pinned on this host, merge tags and remove the duplicate.
			for j := range s.PinnedDirs {
				if j != i && normHost(s.PinnedDirs[j].Host) == h && cleanDir(s.PinnedDirs[j].Dir) == newKey {
					s.PinnedDirs[j].Tags = NormalizeTags(append(s.PinnedDirs[j].Tags, s.PinnedDirs[i].Tags...))
					res := s.PinnedDirs[j]
					s.PinnedDirs = append(s.PinnedDirs[:i], s.PinnedDirs[i+1:]...)
					if err := s.saveLocked(); err != nil {
						return PinnedDir{}, err
					}
					return res, nil
				}
			}
			oldBase := filepath.Base(oldKey)
			s.PinnedDirs[i].Dir = newKey
			if s.PinnedDirs[i].Label == "" || s.PinnedDirs[i].Label == oldBase {
				s.PinnedDirs[i].Label = filepath.Base(newKey)
			}
			res := s.PinnedDirs[i]
			if err := s.saveLocked(); err != nil {
				return PinnedDir{}, err
			}
			return res, nil
		}
	}
	return PinnedDir{}, os.ErrNotExist
}
