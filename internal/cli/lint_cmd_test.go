package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLintBuiltinRulesExitCodes(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	out, errOut := captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	// Clean fixture (warnings/info only) passes; the sandbox disables external tools.
	if err := runLint(context.Background(), []string{"--path", root}); err != nil {
		t.Fatalf("lint on fixture: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "DG002") || !strings.Contains(errOut.String(), "external linters disabled") {
		t.Errorf("lint output:\n%s\nstderr:\n%s", out.String(), errOut.String())
	}

	// Introduce an error-level issue: an unpinned remote module.
	bad := "module \"vpc\" {\n  source = \"terraform-aws-modules/vpc/aws\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "environments", "dev", "vpc.tf"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err := runLint(context.Background(), []string{"--path", root, "--env", "dev", "--output", "json"})
	var ee *exitErr
	if !errors.As(err, &ee) || ee.code != ExitError {
		t.Fatalf("lint with an error finding should exit 1, got %v", err)
	}
	if !strings.Contains(out.String(), `"rule": "DG003"`) {
		t.Errorf("json output missing DG003:\n%s", out.String())
	}
}
