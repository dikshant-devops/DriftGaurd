package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/hashicorp/go-version"
	tfjson "github.com/hashicorp/terraform-json"
)

// cliRedesignVersion is the (approximate) Terragrunt version at which the CLI
// redesign renamed commands/flags: `run-all`->`run --all`,
// `graph-dependencies`->`dag graph`, `render-json`->`render --format json`,
// `--terragrunt-non-interactive`->`--non-interactive`. Units at or above this
// use the new dialect.
var cliRedesignVersion = version.Must(version.NewVersion("0.73.0"))

// Terragrunt is a Runner backed by os/exec. Terragrunt has no official Go SDK,
// so we invoke the binary directly with an explicit argument slice (never a
// shell string) to avoid any injection surface.
type Terragrunt struct {
	dir      string
	execPath string
	newCLI   bool // true => post-redesign flag/command dialect
	opts     RunnerOpts
}

var reTGVersion = regexp.MustCompile(`v?(\d+\.\d+\.\d+)`)

// NewTerragrunt constructs a Terragrunt runner for dir and detects the CLI
// dialect from `terragrunt --version`. opts carries per-unit -var-file /
// -backend-config inputs.
func NewTerragrunt(ctx context.Context, dir string, opts RunnerOpts) (*Terragrunt, error) {
	execPath, err := LookPath("terragrunt")
	if err != nil {
		return nil, err
	}
	t := &Terragrunt{dir: dir, execPath: execPath, newCLI: true, opts: opts}
	out, _, err := t.run(ctx, "--version")
	if err == nil {
		if m := reTGVersion.FindStringSubmatch(out); m != nil {
			if v, verr := version.NewVersion(m[1]); verr == nil {
				t.newCLI = v.GreaterThanOrEqual(cliRedesignVersion)
			}
		}
	}
	return t, nil
}

func (t *Terragrunt) WorkingDir() string { return t.dir }

// nonInteractive returns the version-appropriate non-interactive flag.
func (t *Terragrunt) nonInteractive() string {
	if t.newCLI {
		return "--non-interactive"
	}
	return "--terragrunt-non-interactive"
}

// initArgs builds the `terragrunt init` argument slice, including any
// per-unit -backend-config values. Kept pure so it can be unit-tested offline.
func (t *Terragrunt) initArgs() []string {
	args := []string{"init", "-input=false", t.nonInteractive()}
	for _, bc := range t.opts.BackendConfig {
		args = append(args, "-backend-config="+bc)
	}
	return args
}

// planArgs builds the `terragrunt plan` argument slice for the given options,
// including any per-unit -var-file values. Kept pure for offline unit tests.
func (t *Terragrunt) planArgs(opts PlanOpts) []string {
	args := []string{"plan", "-input=false", "-detailed-exitcode", t.nonInteractive()}
	if !opts.Lock {
		args = append(args, "-lock=false")
	}
	if opts.Out != "" {
		args = append(args, "-out="+opts.Out)
	}
	if opts.RefreshOnly {
		args = append(args, "-refresh-only")
	}
	for _, vf := range t.opts.VarFiles {
		args = append(args, "-var-file="+vf)
	}
	return args
}

func (t *Terragrunt) Init(ctx context.Context) error {
	_, _, err := t.run(ctx, t.initArgs()...)
	return err
}

func (t *Terragrunt) Plan(ctx context.Context, opts PlanOpts) (PlanResult, error) {
	_, code, err := t.run(ctx, t.planArgs(opts)...)
	switch code {
	case 0:
		return PlanResult{HasChanges: false, PlanPath: opts.Out}, nil
	case 2:
		return PlanResult{HasChanges: true, PlanPath: opts.Out}, nil
	default:
		if err == nil {
			err = fmt.Errorf("terragrunt plan exited %d", code)
		}
		return PlanResult{}, err
	}
}

func (t *Terragrunt) Show(ctx context.Context, planPath string) (*tfjson.Plan, error) {
	out, _, err := t.run(ctx, "show", "-json", planPath, t.nonInteractive())
	if err != nil {
		return nil, err
	}
	var p tfjson.Plan
	if jErr := json.Unmarshal([]byte(out), &p); jErr != nil {
		return nil, fmt.Errorf("parsing terragrunt show -json: %w", jErr)
	}
	return &p, nil
}

func (t *Terragrunt) Validate(ctx context.Context) (*tfjson.ValidateOutput, error) {
	out, _, err := t.run(ctx, "validate", "-json", t.nonInteractive())
	// validate returns non-zero on invalid config, but still emits JSON.
	var v tfjson.ValidateOutput
	if jErr := json.Unmarshal([]byte(out), &v); jErr != nil {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("parsing terragrunt validate -json: %w", jErr)
	}
	return &v, nil
}

func (t *Terragrunt) Fmt(ctx context.Context, check bool) ([]string, error) {
	args := []string{"hclfmt"}
	if check {
		if t.newCLI {
			args = append(args, "--check")
		} else {
			args = append(args, "--terragrunt-check")
		}
	}
	_, code, err := t.run(ctx, args...)
	if check && code != 0 {
		// Non-zero in check mode means some files need formatting. We don't get
		// the exact list from hclfmt, so signal via a sentinel entry.
		return []string{"<terragrunt hclfmt: files need formatting>"}, nil
	}
	return nil, err
}

// run executes terragrunt with an explicit arg slice. It returns combined
// stdout, the process exit code, and an error for non-exit failures.
func (t *Terragrunt) run(ctx context.Context, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, t.execPath, args...)
	cmd.Dir = t.dir
	cmd.Env = os.Environ() // terragrunt needs the user's cloud credentials
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.String(), 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return stdout.String(), ee.ExitCode(), nil
	}
	return stdout.String(), -1, fmt.Errorf("terragrunt %s: %w: %s",
		strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
}
