package cli

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/repograph"
)

// copyFixture copies testdata/repos/<name> into a fresh temp dir.
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "repos", name)
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func captureOutput(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errOut bytes.Buffer
	prevOut, prevErr := defaultApp.out, defaultApp.errOut
	defaultApp.out, defaultApp.errOut = &out, &errOut
	t.Cleanup(func() { defaultApp.out, defaultApp.errOut = prevOut, prevErr })
	return &out, &errOut
}

func TestInitSavesGraphAndContextTraces(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	out, _ := captureOutput(t)

	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatalf("init: %v", err)
	}
	if !strings.Contains(out.String(), "Environments:  dev, prod") {
		t.Errorf("init summary missing environments:\n%s", out.String())
	}
	if _, err := repograph.Require(root); err != nil {
		t.Fatalf("graph not saved: %v", err)
	}

	out.Reset()
	if err := runContext(context.Background(), []string{"--path", root, "--env", "prod"}); err != nil {
		t.Fatalf("context: %v", err)
	}
	if !strings.Contains(out.String(), "prod") || strings.Contains(out.String(), "environments/dev") {
		t.Errorf("context --env prod output:\n%s", out.String())
	}

	out.Reset()
	err := runContext(context.Background(), []string{"--path", root, "--unit", "environments/dev",
		"--trace", "module.app.aws_instance.this.instance_type"})
	if err != nil {
		t.Fatalf("context --trace: %v", err)
	}
	if !strings.Contains(out.String(), "=> codify target: tfvars \"size\" at environments/dev/terraform.tfvars:1") {
		t.Errorf("trace output:\n%s", out.String())
	}
}

func TestContextRequiresInit(t *testing.T) {
	captureOutput(t)
	err := runContext(context.Background(), []string{"--path", t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "driftguard init") {
		t.Fatalf("want 'run driftguard init' error, got %v", err)
	}
}
