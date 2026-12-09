// Package backup snapshots source files before DriftGuard's resolve edits them,
// so a run can be undone with `driftguard revert`. Snapshots live under
// <root>/.driftguard/backups mirroring the repo tree. They contain source (which
// may include values), so they are written 0600 and meant to be gitignored;
// each resolve run starts a fresh set, so revert always restores the state from
// just before the most recent run.
package backup

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Set tracks the files backed up during one resolve run.
type Set struct {
	root  string
	saved map[string]bool
}

// Dir returns the backup directory for a project root.
func Dir(root string) string { return filepath.Join(root, ".driftguard", "backups") }

// NewSet starts a fresh backup set, clearing any previous run's snapshots so a
// later Revert restores the state from just before THIS run.
func NewSet(root string) (*Set, error) {
	if err := os.RemoveAll(Dir(root)); err != nil {
		return nil, err
	}
	return &Set{root: root, saved: map[string]bool{}}, nil
}

// Save snapshots absFile's current contents (first-write-wins within the run),
// so a subsequent edit can be undone. absFile must live within root.
func (s *Set) Save(absFile string) error {
	rel, err := filepath.Rel(s.root, absFile)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to back up %s outside %s", absFile, s.root)
	}
	if s.saved[rel] {
		return nil
	}
	data, err := os.ReadFile(absFile)
	if err != nil {
		return err
	}
	dst := filepath.Join(Dir(s.root), rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	s.saved[rel] = true
	return nil
}

// Revert restores every snapshot to its original location and removes the backup
// directory, returning the restored relative paths. A missing backup directory
// is not an error (nothing to revert).
func Revert(root string) ([]string, error) {
	dir := Dir(root)
	var restored []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if werr := os.WriteFile(filepath.Join(root, rel), data, 0o644); werr != nil {
			return werr
		}
		restored = append(restored, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	sort.Strings(restored)
	_ = os.RemoveAll(dir)
	return restored, nil
}
