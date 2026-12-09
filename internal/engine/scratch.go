package engine

import (
	"os"
	"path/filepath"
)

// Scratch is a temporary directory for plan artifacts. DriftGuard writes binary
// plan files (dg-*.tfplan) here rather than into the user's module directory so
// that runs never litter the working tree, never leak plan contents into a
// commit, and never collide when two runs touch the same unit. Callers create a
// Scratch, defer Cleanup, and pass Path(name) as PlanOpts.Out.
type Scratch struct{ Dir string }

// NewScratch creates a fresh, uniquely-named temporary directory for plan
// artifacts. The directory lives under the OS temp dir, never under the unit.
func NewScratch() (*Scratch, error) {
	d, err := os.MkdirTemp("", "driftguard-plan-*")
	if err != nil {
		return nil, err
	}
	return &Scratch{Dir: d}, nil
}

// Path returns an absolute path for a plan artifact named name inside the
// scratch directory.
func (s *Scratch) Path(name string) string { return filepath.Join(s.Dir, name) }

// Cleanup removes the scratch directory and everything in it. It is safe to
// call on a nil or zero-value Scratch and safe to defer.
func (s *Scratch) Cleanup() {
	if s == nil || s.Dir == "" {
		return
	}
	_ = os.RemoveAll(s.Dir)
}
