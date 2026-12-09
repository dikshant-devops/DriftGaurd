package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ToolResult is the outcome of one read-only linter/validator invocation.
type ToolResult struct {
	Tool     string
	Args     []string
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// ToolExec runs allowlisted, read-only code-quality tools (fmt checks,
// validate, tflint, checkov, trivy, terragrunt hclfmt/hclvalidate) for the lint
// gate. It is the only path by which lint shells out, and it keeps the engine
// the single place external IaC tooling is executed.
type ToolExec interface {
	// Available reports whether tool is installed.
	Available(tool string) bool
	// Run executes tool with args in dir. A non-zero exit is NOT an error (linters
	// exit non-zero when they find issues); err is set only when the tool could
	// not be started or the invocation is not allowlisted.
	Run(ctx context.Context, dir, tool string, args ...string) (ToolResult, error)
	// Close removes any scratch data dirs created for terraform/tofu runs.
	Close()
}

// allowedTools maps each tool to the subcommands/first-args it may be run with.
// Anything that could mutate infrastructure or state is structurally absent.
var allowedTools = map[string][]string{
	"terraform":  {"fmt", "validate", "init", "version"},
	"tofu":       {"fmt", "validate", "init", "version"},
	"terragrunt": {"hclfmt", "hclvalidate", "hcl", "--version"},
	"tflint":     {"--format=json", "--init", "--version"},
	"checkov":    {"-d", "--version"},
	"trivy":      {"config", "--version"},
}

// CheckToolArgs validates an invocation against the allowlist. Exported so the
// notify-only tests can assert on it directly.
func CheckToolArgs(tool string, args []string) error {
	allowed, ok := allowedTools[tool]
	if !ok {
		return fmt.Errorf("tool %q is not allowlisted for lint", tool)
	}
	if len(args) == 0 {
		return fmt.Errorf("%s: no arguments", tool)
	}
	first := args[0]
	permitted := false
	for _, a := range allowed {
		if first == a {
			permitted = true
			break
		}
	}
	if !permitted {
		return fmt.Errorf("%s %s is not an allowlisted read-only invocation", tool, first)
	}
	if (tool == "terraform" || tool == "tofu") && first == "init" {
		// Only a backend-less init (provider/module download for validate) is
		// allowed; it never touches remote state, and -lockfile=readonly keeps
		// the dependency lock file in the working tree untouched.
		if !contains(args, "-backend=false") || !contains(args, "-lockfile=readonly") {
			return fmt.Errorf("%s init for lint must use -backend=false -lockfile=readonly", tool)
		}
	}
	if (tool == "terraform" || tool == "tofu") && first == "fmt" && !contains(args, "-check") {
		return fmt.Errorf("%s fmt for lint must use -check (never rewrite files)", tool)
	}
	if tool == "terragrunt" && first == "hclfmt" && !contains(args, "--check") && !contains(args, "--terragrunt-check") {
		return fmt.Errorf("terragrunt hclfmt for lint must use --check")
	}
	if tool == "terragrunt" && first == "hcl" && (len(args) < 2 || (args[1] != "validate" && args[1] != "format")) {
		return fmt.Errorf("terragrunt hcl %v is not allowlisted", args[1:])
	}
	if tool == "terragrunt" && first == "hcl" && args[1] == "format" && !contains(args, "--check") {
		return fmt.Errorf("terragrunt hcl format for lint must use --check")
	}
	return nil
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// osToolExec is the real implementation. terraform/tofu runs get a per-dir
// scratch TF_DATA_DIR so `init -backend=false` + `validate` never create
// .terraform/ in the user's working tree.
type osToolExec struct {
	env      []string
	dataDirs map[string]*Scratch
}

// NewToolExec returns the real tool runner. Like NewRunner it refuses to exist
// in offline mode, so tests can only ever use a fake.
func NewToolExec() (ToolExec, error) {
	if Offline() {
		return nil, errors.New("DRIFTGUARD_OFFLINE is set: refusing to run external lint tools")
	}
	return &osToolExec{env: lintEnv(os.Environ()), dataDirs: map[string]*Scratch{}}, nil
}

// lintEnv strips cloud credentials from the environment handed to linters:
// none of them needs cloud access, and checkov/trivy must not phone home with
// account context.
func lintEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(k, "AWS_"), strings.HasPrefix(k, "GOOGLE_"), strings.HasPrefix(k, "CLOUDSDK_"),
			strings.HasPrefix(k, "ARM_"), strings.HasPrefix(k, "AZURE_"), strings.HasPrefix(k, "TF_TOKEN_"):
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1")
}

func (o *osToolExec) Available(tool string) bool {
	_, err := exec.LookPath(tool)
	return err == nil
}

func (o *osToolExec) Run(ctx context.Context, dir, tool string, args ...string) (ToolResult, error) {
	if err := CheckToolArgs(tool, args); err != nil {
		return ToolResult{}, err
	}
	path, err := exec.LookPath(tool)
	if err != nil {
		return ToolResult{}, fmt.Errorf("%s not installed: %w", tool, err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = o.env
	if tool == "terraform" || tool == "tofu" {
		sc, ok := o.dataDirs[dir]
		if !ok {
			if sc, err = NewScratch(); err != nil {
				return ToolResult{}, err
			}
			o.dataDirs[dir] = sc
		}
		cmd.Env = append(append([]string{}, o.env...), "TF_DATA_DIR="+sc.Path("data"))
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	res := ToolResult{Tool: tool, Args: args}
	err = cmd.Run()
	res.Stdout, res.Stderr = stdout.Bytes(), stderr.Bytes()
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		return res, fmt.Errorf("running %s: %w", tool, err)
	}
	return res, nil
}

func (o *osToolExec) Close() {
	for _, sc := range o.dataDirs {
		sc.Cleanup()
	}
	o.dataDirs = map[string]*Scratch{}
}

// FakeToolExec is a scripted ToolExec for tests: Installed lists available
// tools and Results maps "tool firstArg" to the canned result.
type FakeToolExec struct {
	Installed map[string]bool
	Results   map[string]ToolResult
	Calls     []string
}

func (f *FakeToolExec) Available(tool string) bool { return f.Installed[tool] }

// Close is a no-op for the fake.
func (f *FakeToolExec) Close() {}

func (f *FakeToolExec) Run(_ context.Context, dir, tool string, args ...string) (ToolResult, error) {
	if err := CheckToolArgs(tool, args); err != nil {
		return ToolResult{}, err
	}
	f.Calls = append(f.Calls, tool+" "+strings.Join(args, " "))
	key := tool
	if len(args) > 0 {
		key += " " + args[0]
	}
	r := f.Results[key]
	r.Tool, r.Args = tool, args
	return r, nil
}
