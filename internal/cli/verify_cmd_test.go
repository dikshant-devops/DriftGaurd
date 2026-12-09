package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestVerifyRecordsPerUnitErrorsAndContinues: a failing unit must not abort the
// run. Every unit gets a row and the exit code is ExitError (error > drift > ok).
// Under the sandbox (DRIFTGUARD_OFFLINE) every real runner refuses to construct,
// which gives a deterministic per-unit failure without any IaC binary.
func TestVerifyRecordsPerUnitErrorsAndContinues(t *testing.T) {
	root := t.TempDir()
	for _, u := range []string{"envs/dev/app", "envs/prod/app"} {
		dir := filepath.Join(root, filepath.FromSlash(u))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("terraform {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var out, errOut bytes.Buffer
	prevOut, prevErr := defaultApp.out, defaultApp.errOut
	defaultApp.out, defaultApp.errOut = &out, &errOut
	t.Cleanup(func() { defaultApp.out, defaultApp.errOut = prevOut, prevErr })

	err := runVerify(context.Background(), []string{"--path", root, "--output", "json"})
	var ee *exitErr
	if !errors.As(err, &ee) || ee.code != ExitError {
		t.Fatalf("err = %v, want ExitError", err)
	}

	var got struct {
		Units []verifyRow `json:"units"`
	}
	if jerr := json.Unmarshal(out.Bytes(), &got); jerr != nil {
		t.Fatalf("decoding output: %v\n%s", jerr, out.String())
	}
	if len(got.Units) != 2 {
		t.Fatalf("want a row for each of 2 units (run must not abort), got %+v", got.Units)
	}
	for _, r := range got.Units {
		if r.Error == "" {
			t.Errorf("unit %s: expected a recorded error", r.Unit)
		}
	}
}
