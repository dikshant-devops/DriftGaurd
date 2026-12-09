package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveAndRevertRestoresOriginal(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "u", "main.tf")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := NewSet(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(f); err != nil {
		t.Fatal(err)
	}
	// Edit, then Save again: first-write-wins means the backup keeps the original.
	if err := os.WriteFile(f, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(f); err != nil {
		t.Fatal(err)
	}

	restored, err := Revert(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 {
		t.Fatalf("restored = %v, want 1 file", restored)
	}
	data, _ := os.ReadFile(f)
	if string(data) != "original\n" {
		t.Errorf("revert did not restore the original: %q", data)
	}
	if _, err := os.Stat(Dir(root)); !os.IsNotExist(err) {
		t.Error("backup dir should be removed after revert")
	}
}

func TestRevertNoBackupsIsNoop(t *testing.T) {
	restored, err := Revert(t.TempDir())
	if err != nil {
		t.Fatalf("revert with no backups should not error: %v", err)
	}
	if len(restored) != 0 {
		t.Errorf("expected nothing restored, got %v", restored)
	}
}

func TestSaveRefusesOutsideRoot(t *testing.T) {
	root := t.TempDir()
	s, err := NewSet(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "x.tf")
	if err := os.WriteFile(outside, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(outside); err == nil {
		t.Error("expected refusal to back up a file outside root")
	}
}

func TestNewSetClearsPreviousRun(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "a.tf")
	if err := os.WriteFile(f, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s1, _ := NewSet(root)
	_ = s1.Save(f)
	// A new run must discard the prior snapshot.
	if _, err := NewSet(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(Dir(root), "a.tf")); !os.IsNotExist(err) {
		t.Error("NewSet should clear a previous run's backups")
	}
}
