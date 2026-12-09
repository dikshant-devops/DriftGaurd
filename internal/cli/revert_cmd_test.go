package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"driftguard/internal/backup"
)

func TestRevertRestoresBackedUpFiles(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "main.tf")
	if err := os.WriteFile(f, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate a resolve run that backed up the original then edited the file.
	bk, err := backup.NewSet(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := bk.Save(f); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("codified\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runRevert(context.Background(), []string{"--path", dir}); err != nil {
		t.Fatalf("revert: %v", err)
	}
	data, _ := os.ReadFile(f)
	if string(data) != "original\n" {
		t.Errorf("revert did not restore the original: %q", data)
	}
}

func TestRevertNoBackupsIsNotAnError(t *testing.T) {
	if err := runRevert(context.Background(), []string{"--path", t.TempDir()}); err != nil {
		t.Fatalf("revert with no backups should not error: %v", err)
	}
}
