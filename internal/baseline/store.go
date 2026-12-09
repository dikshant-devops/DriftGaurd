package baseline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Path returns the on-disk baseline location for a project dir.
func Path(dir string) string { return filepath.Join(dir, ".driftguard", "state.json") }

// Load reads the baseline at path. A missing file is not an error — it returns
// an empty baseline (so every finding is "new"). A state whose schema version
// is newer than supported is rejected with an actionable message.
func Load(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return New(), nil
		}
		return nil, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if s.Version > SchemaVersion {
		return nil, fmt.Errorf(
			"baseline %s has schema version %d, but this driftguard supports up to %d; upgrade driftguard",
			path, s.Version, SchemaVersion)
	}
	if s.Entries == nil {
		s.Entries = map[string]Entry{}
	}
	if s.Version == 0 {
		s.Version = SchemaVersion // adopt a pre-versioning file at the current version
	}
	return &s, nil
}

// Save writes the baseline as pretty JSON (0644 — it contains no secrets).
func Save(path string, s *State) error {
	if s.Version == 0 {
		s.Version = SchemaVersion
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
