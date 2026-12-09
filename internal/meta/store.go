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

// Store persists project & tag assignments across session restarts in a single JSON file.
type Store struct {
	mu        sync.Mutex
	path      string
	modTime   time.Time
	ByDir     map[string]Entry `json:"by_dir"`
	BySession map[string]Entry `json:"by_session"`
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
		ByDir     map[string]Entry `json:"by_dir"`
		BySession map[string]Entry `json:"by_session"`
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
	s.modTime = fi.ModTime()
	return nil
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(map[string]any{
		"by_dir":     s.ByDir,
		"by_session": s.BySession,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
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
	return filepath.Clean(d)
}
