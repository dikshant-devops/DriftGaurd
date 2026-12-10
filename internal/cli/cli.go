// Package cli implements DriftGuard's command router on top of the standard
// library flag package. A general-purpose CLI framework (e.g. cobra) is
// intentionally NOT used: per the project's dependency-governance policy we
// only depend on the stdlib and vendor-official SDKs, so the small amount of
// dispatch/help logic we need is implemented here directly.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"

	"driftguard/internal/inventory"
	"driftguard/internal/repograph"
	"driftguard/internal/vcs"
)

// Build information, injected via -ldflags at build time.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// Process exit codes. These mirror `terraform plan -detailed-exitcode`
// semantics so DriftGuard composes cleanly in CI pipelines.
const (
	ExitOK    = 0 // success, no drift
	ExitError = 1 // an error occurred
	ExitDrift = 2 // success, drift detected
)

// exitErr lets a command dictate the process exit code (e.g. ExitDrift)
// without printing a spurious error line.
type exitErr struct {
	code int
	err  error
}

func (e *exitErr) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit code %d", e.code)
	}
	return e.err.Error()
}

// Exit wraps an error with an explicit process exit code. A nil err with a
// non-zero code (e.g. Exit(ExitDrift, nil)) sets the code without an error
// message.
func Exit(code int, err error) error { return &exitErr{code: code, err: err} }

// Command is a single top-level subcommand.
type Command struct {
	Name    string
	Summary string
	Run     func(ctx context.Context, args []string) error
}

// App is the command registry and dispatcher.
type App struct {
	out    io.Writer
	errOut io.Writer

	commands map[string]*Command
}

var defaultApp = &App{
	out:      os.Stdout,
	errOut:   os.Stderr,
	commands: map[string]*Command{},
}

// Default returns the process-wide application. Commands register themselves
// with it via register() in their package init functions, so adding a command
// file automatically wires it in.
func Default() *App { return defaultApp }

func register(c *Command) {
	if _, dup := defaultApp.commands[c.Name]; dup {
		panic("cli: duplicate command " + c.Name)
	}
	defaultApp.commands[c.Name] = c
}

// Run dispatches args (os.Args[1:]) to a command and returns the process exit
// code. It never panics on bad input.
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		a.usage()
		return ExitError
	}
	switch args[0] {
	case "-h", "--help", "help":
		a.usage()
		return ExitOK
	case "-V", "--version":
		a.printVersion()
		return ExitOK
	}

	cmd, ok := a.commands[args[0]]
	if !ok {
		fmt.Fprintf(a.errOut, "driftguard: unknown command %q\n\n", args[0])
		a.usage()
		return ExitError
	}

	err := cmd.Run(ctx, args[1:])
	switch e := err.(type) {
	case nil:
		return ExitOK
	case *exitErr:
		if e.err != nil {
			fmt.Fprintf(a.errOut, "driftguard: %v\n", e.err)
		}
		return e.code
	default:
		fmt.Fprintf(a.errOut, "driftguard: %v\n", err)
		return ExitError
	}
}

// commandGroups orders the top-level help by workflow. Every registered
// command must appear here (TestEveryCommandHasHelpAndGroup enforces it).
var commandGroups = []struct {
	title string
	names []string
}{
	{"Get started", []string{"init", "context", "doctor"}},
	{"Harness (Terraform / OpenTofu / Terragrunt)", []string{"lint", "drift", "ci", "review", "generate"}},
	{"Identity & models", []string{"auth", "models"}},
	{"Detect & monitor", []string{"detect", "guard", "baseline", "status", "ack", "ignore"}},
	{"Codify & verify", []string{"resolve", "verify", "revert"}},
	{"Scaffold & config", []string{"build", "config", "version"}},
}

func (a *App) usage() {
	fmt.Fprint(a.errOut, "DriftGuard — IaC drift harness for Terraform, OpenTofu and Terragrunt (never applies)\n\n")
	fmt.Fprint(a.errOut, "Usage:\n  driftguard <command> [flags]\n")

	listed := map[string]bool{}
	tw := tabwriter.NewWriter(a.errOut, 0, 2, 2, ' ', 0)
	for _, grp := range commandGroups {
		fmt.Fprintf(tw, "\n%s:\n", grp.title)
		for _, n := range grp.names {
			if c, ok := a.commands[n]; ok {
				fmt.Fprintf(tw, "  %s\t%s\n", n, c.Summary)
				listed[n] = true
			}
		}
	}
	var other []string
	for n := range a.commands {
		if !listed[n] {
			other = append(other, n)
		}
	}
	sort.Strings(other)
	if len(other) > 0 {
		fmt.Fprint(tw, "\nOther:\n")
		for _, n := range other {
			fmt.Fprintf(tw, "  %s\t%s\n", n, a.commands[n].Summary)
		}
	}
	tw.Flush()

	fmt.Fprint(a.errOut, "\nTypical flow: init -> lint -> auth aws|gcp -> drift --preview -> drift -> ci --pr\n")
	fmt.Fprint(a.errOut, "Run 'driftguard <command> -h' for command-specific help.\n")
	fmt.Fprint(a.errOut, "Safety: notify-only — DriftGuard never applies changes to your cloud.\n")
}

// CommonOpts holds flags shared by most commands.
type CommonOpts struct {
	Path   string
	Output string
}

// bindPath registers the --path flag. Used by commands that operate on a repo
// but do not emit a drift report (init, config, models).
func bindPath(fs *flag.FlagSet, o *CommonOpts) {
	fs.StringVar(&o.Path, "path", ".", "target IaC folder")
}

// bindCommon registers --path and --output for report-emitting commands
// (detect, resolve, verify). It deliberately does NOT bind a --verbose flag:
// one existed previously but was never read, so advertising it was misleading.
func bindCommon(fs *flag.FlagSet, o *CommonOpts) {
	bindPath(fs, o)
	fs.StringVar(&o.Output, "output", "table", "output format: table|json|markdown")
}

// stringSliceFlag is a repeatable string flag (e.g. --var-file a --var-file b).
type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }

func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// bindRunnerFlags registers the repeatable --var-file / --backend-config flags
// shared by detect/resolve/verify. Their values apply to every unit in the run,
// merged with any per-unit values recorded in the inventory.
func bindRunnerFlags(fs *flag.FlagSet, rf *runnerFlags) {
	fs.Var(&rf.varFiles, "var-file", "extra -var-file to pass to the tool, relative to each unit (repeatable)")
	fs.Var(&rf.backendConfig, "backend-config", "-backend-config file or key=value (repeatable)")
}

// newFlagSet returns a flag set that writes usage to the app's error stream
// and does not os.Exit on parse errors.
func (a *App) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.errOut)
	return fs
}

// parseFlags parses a subcommand's args. A -h/--help request surfaces as
// flag.ErrHelp after usage has already been printed, so it is a clean success
// (exit 0), not an error — this keeps `driftguard <cmd> -h` scriptable. Any
// other parse failure exits 1.
func parseFlags(fs *flag.FlagSet, args []string) error {
	switch err := fs.Parse(args); {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		return Exit(ExitOK, nil)
	default:
		return Exit(ExitError, nil)
	}
}

// validOutputFormats is the set of report formats the renderers support.
var validOutputFormats = map[string]bool{"table": true, "json": true, "markdown": true}

// validateOutput rejects an unknown --output value at parse time, so an invalid
// format fails immediately instead of after an expensive detect/plan run.
func validateOutput(format string) error {
	if !validOutputFormats[format] {
		return fmt.Errorf("invalid --output %q (want table|json|markdown)", format)
	}
	return nil
}

// printVersion writes build/version info to the app's output stream. Shared by
// the top-level --version flag and the `version` subcommand so both are
// consistent and testable.
func (a *App) printVersion() {
	fmt.Fprintf(a.out, "driftguard %s\n", Version)
	fmt.Fprintf(a.out, "  commit:  %s\n", Commit)
	fmt.Fprintf(a.out, "  built:   %s\n", Date)
	fmt.Fprintf(a.out, "  go:      %s\n", runtime.Version())
	fmt.Fprintf(a.out, "  os/arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
}

// bindSelector registers the unit-selection flags shared by every command that
// runs per unit: --unit (exact dir), --env and --component (globs resolved
// against the inventory's env/component placement).
func bindSelector(fs *flag.FlagSet, s *inventory.Selector) {
	fs.StringVar(&s.Unit, "unit", "", "limit to a single unit dir (relative to --path)")
	fs.StringVar(&s.Env, "env", "", "limit to an environment (glob, e.g. prod or 'prod*')")
	fs.StringVar(&s.Component, "component", "", "limit to a component (glob on component or unit dir, e.g. 'network/*')")
}

// parseInterleaved parses flags that may appear before, between, or after
// positional arguments (stdlib flag stops at the first positional), returning
// the positionals in order. `models add anthropic --name x` and
// `models add --name x anthropic` are equivalent.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := parseFlags(fs, args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// selectGraphUnits applies --env/--component/--unit and, when changedSince is
// set, keeps only units affected by the git diff since that ref (own files,
// local modules they use, shared Terragrunt config, and downstream
// dependents).
func selectGraphUnits(ctx context.Context, g *repograph.Graph, root string, sel inventory.Selector, changedSince string) ([]repograph.Unit, error) {
	units := g.Select(sel)
	if changedSince == "" {
		return units, nil
	}
	files, err := (&vcs.Git{Dir: root}).ChangedSince(ctx, changedSince)
	if err != nil {
		return nil, fmt.Errorf("--changed-since %s: %w", changedSince, err)
	}
	hit := map[string]bool{}
	for _, u := range g.Affected(files) {
		hit[u.Dir] = true
	}
	var out []repograph.Unit
	for _, u := range units {
		if hit[u.Dir] {
			out = append(out, u)
		}
	}
	return out, nil
}
