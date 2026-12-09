package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorReportsSetup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out, _ := captureOutput(t)
	root := copyFixture(t, "tf-multienv")
	err := runDoctor(context.Background(), []string{"--path", root})
	var ee *exitErr
	if !errors.As(err, &ee) || ee.code != ExitError {
		t.Fatalf("doctor without init/auth should report problems, got %v", err)
	}
	for _, want := range []string{"TOOL", "terraform", "graph:", "driftguard init", "auth:", "models:"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor output missing %q:\n%s", want, out.String())
		}
	}
}

func TestLintChangedSinceSelectsAffectedUnits(t *testing.T) {
	root, _ := ciRepo(t)
	out, _ := captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	// Change only the dev tfvars: only environments/dev is affected.
	if err := os.WriteFile(filepath.Join(root, "environments", "dev", "terraform.tfvars"), []byte("size = \"t3.small\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runLint(context.Background(), []string{"--path", root, "--changed-since", "HEAD", "--builtin-only", "--output", "json"}); err != nil {
		t.Fatalf("lint: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "environments/prod") {
		t.Errorf("prod is unaffected and must not be linted:\n%s", out.String())
	}
	out.Reset()
	// No changes relative to the working tree after committing → nothing to lint.
	gitT(t, root, "add", "-A")
	gitT(t, root, "commit", "-m", "tfvars")
	if err := runLint(context.Background(), []string{"--path", root, "--changed-since", "HEAD", "--builtin-only"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No units affected") {
		t.Errorf("expected nothing affected:\n%s", out.String())
	}
}
