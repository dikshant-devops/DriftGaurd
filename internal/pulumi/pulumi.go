// Package pulumi adds Pulumi support to DriftGuard. Pulumi is not HCL: programs
// are written in TypeScript/Python/Go/C#/YAML, so the HCL codify engine does not
// apply. This package therefore provides:
//
//   - read-only drift DETECTION via `pulumi preview --refresh --json` (the
//     --refresh is ephemeral; state is never mutated), parsed into the shared
//     drift.Finding model, and
//   - a Detector that satisfies drift.Detector so the CLI treats Pulumi like any
//     other tool.
//
// Notify-only by construction: the Runner only ever runs preview/stack/about —
// there is NO up/destroy/import/persisting-refresh path. Enforced by
// notifyonly_test.go. Resolution (accepting drift back into the program) is
// handled conservatively in package resolve.
package pulumi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"driftguard/internal/drift"
)

// secretSig is the Pulumi state marker for an encrypted/secret value.
const secretSig = "4dabf18193072939515e22adb298388d"

// Runner invokes the pulumi CLI for one project directory. It shells out with an
// explicit argument slice (never a shell string) and only ever performs
// read-only operations.
type Runner struct {
	dir      string
	execPath string
}

// NewRunner locates the pulumi binary and returns a Runner for dir. In offline
// mode it refuses, so builds/tests can never reach Pulumi Cloud or a provider.
func NewRunner(dir string) (*Runner, error) {
	if os.Getenv("DRIFTGUARD_OFFLINE") != "" {
		return nil, fmt.Errorf("DRIFTGUARD_OFFLINE is set: refusing to construct a Pulumi runner")
	}
	p, err := exec.LookPath("pulumi")
	if err != nil {
		return nil, fmt.Errorf("pulumi not found on PATH: %w", err)
	}
	return &Runner{dir: dir, execPath: p}, nil
}

// WorkingDir returns the project directory.
func (r *Runner) WorkingDir() string { return r.dir }

// Preflight confirms a stack is selected (read-only). Detection is meaningless
// without a selected stack.
func (r *Runner) Preflight(ctx context.Context) error {
	if _, _, err := r.run(ctx, "stack", "--show-name", "--non-interactive"); err != nil {
		return fmt.Errorf("no Pulumi stack selected (run 'pulumi stack select <name>') or CLI unavailable: %w", err)
	}
	return nil
}

// Preview runs a read-only, ephemeral-refresh preview and returns the JSON
// digest. It never persists state or mutates infrastructure.
func (r *Runner) Preview(ctx context.Context) ([]byte, error) {
	out, _, err := r.run(ctx, "preview", "--json", "--refresh", "--non-interactive")
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

func (r *Runner) run(ctx context.Context, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, r.execPath, args...)
	cmd.Dir = r.dir
	cmd.Env = os.Environ() // pulumi needs the user's cloud + backend credentials
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.String(), 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return stdout.String(), ee.ExitCode(), fmt.Errorf("pulumi %s exited %d: %s",
			strings.Join(args, " "), ee.ExitCode(), strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), -1, fmt.Errorf("pulumi %s: %w: %s",
		strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
}

// Detector adapts a Runner to drift.Detector.
type Detector struct {
	r    *Runner
	unit string
}

// NewDetector wraps a Runner for the given unit.
func NewDetector(r *Runner, unit string) *Detector { return &Detector{r: r, unit: unit} }

// Preflight implements drift.Detector.
func (d *Detector) Preflight(ctx context.Context) error { return d.r.Preflight(ctx) }

// Detect implements drift.Detector.
func (d *Detector) Detect(ctx context.Context) (drift.Result, error) {
	data, err := d.r.Preview(ctx)
	if err != nil {
		return drift.Result{Unit: d.unit}, fmt.Errorf("pulumi preview %s: %w", d.unit, err)
	}
	findings, err := ParsePreview(d.unit, data)
	if err != nil {
		return drift.Result{Unit: d.unit}, err
	}
	return drift.Result{Unit: d.unit, Findings: findings, HasDrift: len(findings) > 0}, nil
}

// --- preview JSON parsing (the pure, unit-tested core) ---

type previewDigest struct {
	Steps []previewStep `json:"steps"`
}

type previewStep struct {
	Op       string         `json:"op"`
	URN      string         `json:"urn"`
	Provider string         `json:"provider"`
	OldState *resourceState `json:"oldState"`
	NewState *resourceState `json:"newState"`
}

type resourceState struct {
	URN    string                 `json:"urn"`
	Type   string                 `json:"type"`
	Inputs map[string]interface{} `json:"inputs"`
}

// ParsePreview converts a `pulumi preview --json` digest into normalized
// findings, collapsing the multiple steps a replacement emits into one finding
// per resource (URN). No-op steps (same/read/import/refresh) are dropped.
func ParsePreview(unit string, data []byte) ([]drift.Finding, error) {
	var d previewDigest
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("parsing pulumi preview --json: %w", err)
	}

	byURN := map[string]*drift.Finding{}
	var order []string
	for _, s := range d.Steps {
		kind, sev, ok := classifyOp(s.Op)
		if !ok {
			continue
		}
		urn := firstNonEmpty(s.URN, stateURN(s.NewState), stateURN(s.OldState))
		if urn == "" {
			continue
		}
		typ, name := parseURN(urn)
		before, beforeSec := inputs(s.OldState)
		after, afterSec := inputs(s.NewState)

		if f, exists := byURN[urn]; exists {
			f.Actions = append(f.Actions, s.Op)
			if rank(kind) > rank(f.Kind) {
				f.Kind, f.Severity = kind, sev
			}
			if f.Before == nil {
				f.Before, f.Sensitive = before, mergeSec(f.Sensitive, beforeSec)
			}
			if f.After == nil {
				f.After, f.Sensitive = after, mergeSec(f.Sensitive, afterSec)
			}
			continue
		}
		nf := drift.Finding{
			Unit: unit, Address: urn, Type: typ, Name: name,
			Provider:  providerName(s.Provider),
			Kind:      kind,
			Severity:  sev,
			Actions:   []string{s.Op},
			Before:    before,
			After:     after,
			Sensitive: mergeSec(beforeSec, afterSec),
		}
		byURN[urn] = &nf
		order = append(order, urn)
	}

	out := make([]drift.Finding, 0, len(order))
	for _, urn := range order {
		out = append(out, *byURN[urn])
	}
	return out, nil
}

func classifyOp(op string) (drift.Kind, drift.Severity, bool) {
	switch op {
	case "create":
		return drift.KindCreate, drift.SevLow, true
	case "update":
		return drift.KindUpdate, drift.SevMedium, true
	case "delete", "delete-replaced":
		return drift.KindDelete, drift.SevHigh, true
	case "replace", "create-replacement":
		return drift.KindReplace, drift.SevHigh, true
	default:
		// same, read, import, refresh, read-replacement, etc. — not drift.
		return "", "", false
	}
}

func rank(k drift.Kind) int {
	switch k {
	case drift.KindReplace, drift.KindDeletedInCloud:
		return 3
	case drift.KindDelete:
		return 2
	case drift.KindUpdate:
		return 1
	default:
		return 0
	}
}

// inputs returns a resource's input map with Pulumi secret values masked, plus
// the set of keys that were secret.
func inputs(s *resourceState) (map[string]interface{}, map[string]bool) {
	if s == nil || s.Inputs == nil {
		return nil, nil
	}
	out := make(map[string]interface{}, len(s.Inputs))
	var sec map[string]bool
	for k, v := range s.Inputs {
		if isSecret(v) {
			out[k] = "«secret»"
			if sec == nil {
				sec = map[string]bool{}
			}
			sec[k] = true
			continue
		}
		out[k] = v
	}
	return out, sec
}

// isSecret reports whether a decoded JSON value is a Pulumi secret envelope.
func isSecret(v any) bool {
	m, ok := v.(map[string]interface{})
	if !ok {
		return false
	}
	_, has := m[secretSig]
	return has
}

func mergeSec(a, b map[string]bool) map[string]bool {
	if a == nil && b == nil {
		return nil
	}
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// parseURN extracts the resource type token and name from a Pulumi URN of the
// form urn:pulumi:<stack>::<project>::<type>::<name>, where <type> may carry a
// parent chain separated by '$'.
func parseURN(urn string) (typ, name string) {
	parts := strings.Split(urn, "::")
	if len(parts) == 0 {
		return "", urn
	}
	name = parts[len(parts)-1]
	if len(parts) >= 2 {
		t := parts[len(parts)-2]
		if i := strings.LastIndex(t, "$"); i >= 0 {
			t = t[i+1:]
		}
		typ = t
	}
	return typ, name
}

func providerName(p string) string {
	// The provider ref is a URN with a trailing "::id"; keep the type token.
	if p == "" {
		return ""
	}
	typ, _ := parseURN(p)
	return typ
}

func stateURN(s *resourceState) string {
	if s == nil {
		return ""
	}
	return s.URN
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
