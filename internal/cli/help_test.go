package cli

import (
	"context"
	"strings"
	"testing"
)

// TestEveryCommandHasHelpAndGroup: every registered command is listed in the
// grouped top-level help, and `<cmd> -h` / `<cmd> --help` prints usage and
// exits 0 (scriptable, and proves each command has discoverable help).
func TestEveryCommandHasHelpAndGroup(t *testing.T) {
	grouped := map[string]bool{}
	for _, g := range commandGroups {
		for _, n := range g.names {
			grouped[n] = true
		}
	}
	_, errOut := captureOutput(t)
	defaultApp.usage()
	top := errOut.String()
	for name := range defaultApp.commands {
		if !grouped[name] {
			t.Errorf("command %q is not placed in commandGroups (top-level help)", name)
		}
		if !strings.Contains(top, "  "+name+" ") {
			t.Errorf("command %q missing from top-level help:\n%s", name, top)
		}
		for _, flag := range []string{"-h", "--help"} {
			errOut.Reset()
			if code := defaultApp.Run(context.Background(), []string{name, flag}); code != ExitOK {
				t.Errorf("`driftguard %s %s` exit = %d, want 0", name, flag, code)
			}
			if !strings.Contains(strings.ToLower(errOut.String()), "usage") {
				t.Errorf("`driftguard %s %s` printed no usage:\n%s", name, flag, errOut.String())
			}
		}
	}
	for n := range grouped {
		if _, ok := defaultApp.commands[n]; !ok {
			t.Errorf("commandGroups lists %q but no such command is registered", n)
		}
	}
	for _, want := range []string{"Harness (Terraform / OpenTofu / Terragrunt):", "Typical flow:"} {
		if !strings.Contains(top, want) {
			t.Errorf("top-level help missing %q", want)
		}
	}
}
