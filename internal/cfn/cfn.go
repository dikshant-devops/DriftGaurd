// Package cfn adds AWS CloudFormation support to DriftGuard. Unlike the
// plan-based tools, CloudFormation drift is discovered through the AWS API, not
// a local plan: DriftGuard shells out to the `aws` CLI (no new Go dependency,
// governance-safe) and uses the read-only drift-detection APIs.
//
// Notify-only by construction: the Runner only ever calls detect-stack-drift /
// describe-* — there is NO create/update/delete/deploy/execute-change-set path.
// Enforced by notifyonly_test.go. CloudFormation templates are not auto-edited
// in v1 (like Terragrunt): resolution emits suggestions (see package resolve).
package cfn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"driftguard/internal/drift"
)

// Runner invokes the aws CLI for one CloudFormation stack.
type Runner struct {
	execPath string
	stack    string
	region   string
}

// NewRunner locates the aws binary and returns a Runner for a stack. In offline
// mode it refuses, so builds/tests can never reach AWS.
func NewRunner(stack, region string) (*Runner, error) {
	if os.Getenv("DRIFTGUARD_OFFLINE") != "" {
		return nil, fmt.Errorf("DRIFTGUARD_OFFLINE is set: refusing to construct a CloudFormation runner")
	}
	if stack == "" {
		return nil, fmt.Errorf("no CloudFormation stack name resolved for this unit")
	}
	p, err := exec.LookPath("aws")
	if err != nil {
		return nil, fmt.Errorf("aws CLI not found on PATH: %w", err)
	}
	return &Runner{execPath: p, stack: stack, region: region}, nil
}

func (r *Runner) args(extra ...string) []string {
	a := []string{"cloudformation"}
	a = append(a, extra...)
	a = append(a, "--output", "json")
	if r.region != "" {
		a = append(a, "--region", r.region)
	}
	return a
}

func (r *Runner) run(ctx context.Context, extra ...string) (string, error) {
	cmd := exec.CommandContext(ctx, r.execPath, r.args(extra...)...)
	cmd.Env = os.Environ() // aws needs the user's cloud credentials
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return stdout.String(), fmt.Errorf("aws cloudformation %s: %s",
				strings.Join(extra, " "), strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("aws cloudformation %s: %w", strings.Join(extra, " "), err)
	}
	return stdout.String(), nil
}

// StartDriftDetection begins a read-only drift analysis and returns its id.
func (r *Runner) StartDriftDetection(ctx context.Context) (string, error) {
	out, err := r.run(ctx, "detect-stack-drift", "--stack-name", r.stack)
	if err != nil {
		return "", err
	}
	var resp struct {
		StackDriftDetectionID string `json:"StackDriftDetectionId"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return "", fmt.Errorf("parsing detect-stack-drift: %w", err)
	}
	return resp.StackDriftDetectionID, nil
}

// DetectionStatus returns the async detection status (e.g. DETECTION_IN_PROGRESS,
// DETECTION_COMPLETE, DETECTION_FAILED).
func (r *Runner) DetectionStatus(ctx context.Context, id string) (string, error) {
	out, err := r.run(ctx, "describe-stack-drift-detection-status", "--stack-drift-detection-id", id)
	if err != nil {
		return "", err
	}
	var resp struct {
		DetectionStatus string `json:"DetectionStatus"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return "", fmt.Errorf("parsing drift-detection-status: %w", err)
	}
	return resp.DetectionStatus, nil
}

// ResourceDrifts returns the raw JSON of drifted resources for the stack.
func (r *Runner) ResourceDrifts(ctx context.Context) ([]byte, error) {
	out, err := r.run(ctx, "describe-stack-resource-drifts",
		"--stack-name", r.stack,
		"--stack-resource-drift-status", "MODIFIED", "DELETED")
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// Detector orchestrates read-only drift detection for one stack and satisfies
// drift.Detector.
type Detector struct {
	r    *Runner
	unit string
}

// NewDetector wraps a Runner for the given unit.
func NewDetector(r *Runner, unit string) *Detector { return &Detector{r: r, unit: unit} }

// Preflight verifies the stack drift API is reachable by starting a detection;
// the result is reused by Detect.
func (d *Detector) Preflight(ctx context.Context) error {
	// A cheap reachability check: describe the stack's drifts is read-only and
	// fails fast on bad creds / missing stack.
	if _, err := d.r.ResourceDrifts(ctx); err != nil {
		return fmt.Errorf("cloudformation preflight for stack %q: %w", d.r.stack, err)
	}
	return nil
}

// Detect starts drift detection, polls until complete, and parses the result.
func (d *Detector) Detect(ctx context.Context) (drift.Result, error) {
	id, err := d.r.StartDriftDetection(ctx)
	if err != nil {
		return drift.Result{Unit: d.unit}, err
	}
	for {
		st, err := d.r.DetectionStatus(ctx, id)
		if err != nil {
			return drift.Result{Unit: d.unit}, err
		}
		switch st {
		case "DETECTION_COMPLETE":
			data, derr := d.r.ResourceDrifts(ctx)
			if derr != nil {
				return drift.Result{Unit: d.unit}, derr
			}
			findings, perr := ParseDrifts(d.unit, data)
			if perr != nil {
				return drift.Result{Unit: d.unit}, perr
			}
			return drift.Result{Unit: d.unit, Findings: findings, HasDrift: len(findings) > 0}, nil
		case "DETECTION_FAILED":
			return drift.Result{Unit: d.unit}, fmt.Errorf("cloudformation drift detection failed for stack %q", d.r.stack)
		}
		select {
		case <-ctx.Done():
			return drift.Result{Unit: d.unit}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// --- drift JSON parsing (the pure, unit-tested core) ---

type driftsResponse struct {
	StackResourceDrifts []resourceDrift `json:"StackResourceDrifts"`
}

type resourceDrift struct {
	LogicalResourceID        string           `json:"LogicalResourceId"`
	ResourceType             string           `json:"ResourceType"`
	StackResourceDriftStatus string           `json:"StackResourceDriftStatus"`
	PropertyDifferences      []propDifference `json:"PropertyDifferences"`
}

type propDifference struct {
	PropertyPath   string `json:"PropertyPath"`
	ExpectedValue  string `json:"ExpectedValue"`
	ActualValue    string `json:"ActualValue"`
	DifferenceType string `json:"DifferenceType"`
}

// ParseDrifts converts `describe-stack-resource-drifts` JSON into normalized
// findings. CloudFormation drift is out-of-band by definition, so IsDrift=true.
func ParseDrifts(unit string, data []byte) ([]drift.Finding, error) {
	var resp driftsResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("parsing describe-stack-resource-drifts: %w", err)
	}
	var out []drift.Finding
	for _, d := range resp.StackResourceDrifts {
		var kind drift.Kind
		var sev drift.Severity
		switch d.StackResourceDriftStatus {
		case "MODIFIED":
			kind, sev = drift.KindUpdate, drift.SevMedium
		case "DELETED":
			kind, sev = drift.KindDeletedInCloud, drift.SevHigh
		default: // IN_SYNC, NOT_CHECKED
			continue
		}
		before := map[string]any{}
		after := map[string]any{}
		for _, pd := range d.PropertyDifferences {
			key := pd.PropertyPath
			if pd.ExpectedValue != "" {
				before[key] = pd.ExpectedValue
			}
			if pd.ActualValue != "" {
				after[key] = pd.ActualValue
			}
		}
		out = append(out, drift.Finding{
			Unit:     unit,
			Address:  d.LogicalResourceID,
			Type:     d.ResourceType,
			Name:     d.LogicalResourceID,
			Kind:     kind,
			Severity: sev,
			Actions:  []string{strings.ToLower(d.StackResourceDriftStatus)},
			IsDrift:  true,
			Before:   nonEmpty(before),
			After:    nonEmpty(after),
		})
	}
	return out, nil
}

func nonEmpty(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

// ResolveStack determines the CloudFormation stack name for a unit directory:
// an explicit `driftguard:stack=NAME` marker in a template wins, otherwise the
// directory base name is used.
func ResolveStack(unitDir string) string {
	entries, err := os.ReadDir(unitDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !cfnCandidateName(e.Name()) {
				continue
			}
			if name := stackMarker(filepath.Join(unitDir, e.Name())); name != "" {
				return name
			}
		}
	}
	base := filepath.Base(unitDir)
	if base == "." || base == string(filepath.Separator) {
		if abs, err := filepath.Abs(unitDir); err == nil {
			base = filepath.Base(abs)
		}
	}
	return base
}

func cfnCandidateName(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") ||
		strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".template") ||
		strings.Contains(name, ".template.")
}

func stackMarker(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	const marker = "driftguard:stack="
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, marker); i >= 0 {
			return strings.TrimSpace(line[i+len(marker):])
		}
	}
	return ""
}
