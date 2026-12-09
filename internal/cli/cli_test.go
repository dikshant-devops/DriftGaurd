package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"driftguard/internal/inventory"
)

// newTestApp builds an App wired to in-memory buffers with no registered
// commands, so router behavior can be tested without touching os streams or
// invoking real IaC tooling.
func newTestApp() (*App, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	a := &App{out: &out, errOut: &errOut, commands: map[string]*Command{}}
	return a, &out, &errOut
}

type errString string

func (e errString) Error() string { return string(e) }

func TestRunNoArgsIsError(t *testing.T) {
	a, _, errOut := newTestApp()
	if code := a.Run(context.Background(), nil); code != ExitError {
		t.Fatalf("exit = %d, want %d", code, ExitError)
	}
	if errOut.Len() == 0 {
		t.Error("expected usage output on stderr for no args")
	}
}

func TestRunUnknownCommand(t *testing.T) {
	a, _, errOut := newTestApp()
	if code := a.Run(context.Background(), []string{"bogus"}); code != ExitError {
		t.Fatalf("exit = %d, want %d", code, ExitError)
	}
	if !strings.Contains(errOut.String(), "unknown command") {
		t.Errorf("stderr = %q, want unknown-command message", errOut.String())
	}
}

func TestRunTopLevelHelpExitsZero(t *testing.T) {
	for _, h := range []string{"-h", "--help", "help"} {
		a, _, _ := newTestApp()
		if code := a.Run(context.Background(), []string{h}); code != ExitOK {
			t.Errorf("%q exit = %d, want %d", h, code, ExitOK)
		}
	}
}

func TestRunTopLevelVersion(t *testing.T) {
	for _, v := range []string{"-V", "--version"} {
		a, out, _ := newTestApp()
		if code := a.Run(context.Background(), []string{v}); code != ExitOK {
			t.Errorf("%q exit = %d, want %d", v, code, ExitOK)
		}
		if !strings.Contains(out.String(), "driftguard ") {
			t.Errorf("%q output = %q, want version banner", v, out.String())
		}
	}
}

func TestRunExitCodePropagation(t *testing.T) {
	a, _, errOut := newTestApp()
	a.commands["ok"] = &Command{Name: "ok", Run: func(context.Context, []string) error { return nil }}
	a.commands["drift"] = &Command{Name: "drift", Run: func(context.Context, []string) error { return Exit(ExitDrift, nil) }}
	a.commands["boom"] = &Command{Name: "boom", Run: func(context.Context, []string) error { return errString("kaboom") }}

	if code := a.Run(context.Background(), []string{"ok"}); code != ExitOK {
		t.Errorf("ok exit = %d, want %d", code, ExitOK)
	}
	if code := a.Run(context.Background(), []string{"drift"}); code != ExitDrift {
		t.Errorf("drift exit = %d, want %d", code, ExitDrift)
	}
	if code := a.Run(context.Background(), []string{"boom"}); code != ExitError {
		t.Errorf("boom exit = %d, want %d", code, ExitError)
	}
	if !strings.Contains(errOut.String(), "kaboom") {
		t.Errorf("expected error message on stderr, got %q", errOut.String())
	}
}

func TestRunExitWithoutErrPrintsNothing(t *testing.T) {
	// Exit(ExitDrift, nil) must set the code without printing a spurious error.
	a, _, errOut := newTestApp()
	a.commands["drift"] = &Command{Name: "drift", Run: func(context.Context, []string) error { return Exit(ExitDrift, nil) }}
	a.Run(context.Background(), []string{"drift"})
	if strings.Contains(errOut.String(), "driftguard:") {
		t.Errorf("expected no error line for Exit(ExitDrift, nil), got %q", errOut.String())
	}
}

func TestParseFlagsHelpIsCleanExit(t *testing.T) {
	a, _, _ := newTestApp()
	fs := a.flagSet("x")
	fs.Usage = func() {}
	err := parseFlags(fs, []string{"-h"})
	ee, ok := err.(*exitErr)
	if !ok || ee.code != ExitOK {
		t.Fatalf("help parse = %#v, want *exitErr{code:ExitOK}", err)
	}
}

func TestParseFlagsBadFlagIsError(t *testing.T) {
	a, _, _ := newTestApp()
	fs := a.flagSet("x")
	fs.Usage = func() {}
	err := parseFlags(fs, []string{"--definitely-not-a-flag"})
	ee, ok := err.(*exitErr)
	if !ok || ee.code != ExitError {
		t.Fatalf("bad flag = %#v, want *exitErr{code:ExitError}", err)
	}
}

func TestParseFlagsOKReturnsNil(t *testing.T) {
	a, _, _ := newTestApp()
	fs := a.flagSet("x")
	var p string
	fs.StringVar(&p, "path", ".", "")
	if err := parseFlags(fs, []string{"-path", "foo"}); err != nil {
		t.Fatalf("good parse returned %v", err)
	}
	if p != "foo" {
		t.Errorf("path = %q, want foo", p)
	}
}

func TestValidateOutput(t *testing.T) {
	for _, f := range []string{"table", "json", "markdown"} {
		if err := validateOutput(f); err != nil {
			t.Errorf("%q should be valid: %v", f, err)
		}
	}
	for _, f := range []string{"yaml", "", "TABLE"} {
		if err := validateOutput(f); err == nil {
			t.Errorf("%q should be rejected", f)
		}
	}
}

func TestStringSliceFlag(t *testing.T) {
	var s stringSliceFlag
	if err := s.Set("a"); err != nil {
		t.Fatal(err)
	}
	_ = s.Set("b")
	if s.String() != "a,b" {
		t.Errorf("String() = %q, want a,b", s.String())
	}
	if len(s) != 2 {
		t.Errorf("len = %d, want 2", len(s))
	}
}

func TestRunnerFlagsForUnit(t *testing.T) {
	rf := runnerFlags{
		varFiles:      stringSliceFlag{"cli.tfvars"},
		backendConfig: stringSliceFlag{"key=cli"},
	}
	u := inventory.Unit{VarFiles: []string{"unit.tfvars"}, BackendConfig: []string{"key=unit"}}
	opts := rf.forUnit(u)
	// Per-unit values come first, then run-wide CLI values.
	if len(opts.VarFiles) != 2 || opts.VarFiles[0] != "unit.tfvars" || opts.VarFiles[1] != "cli.tfvars" {
		t.Errorf("VarFiles merge wrong: %v", opts.VarFiles)
	}
	if len(opts.BackendConfig) != 2 || opts.BackendConfig[0] != "key=unit" || opts.BackendConfig[1] != "key=cli" {
		t.Errorf("BackendConfig merge wrong: %v", opts.BackendConfig)
	}

	empty := runnerFlags{}.forUnit(inventory.Unit{})
	if empty.VarFiles != nil || empty.BackendConfig != nil {
		t.Errorf("empty forUnit should yield nil slices, got %+v", empty)
	}
}

func TestSplitCSV(t *testing.T) {
	got := splitCSV(" a, b ,,c ")
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if splitCSV("") != nil {
		t.Errorf("empty CSV should yield nil, got %v", splitCSV(""))
	}
}
