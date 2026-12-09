// Package sandbox enforces that DriftGuard's tests only ever run inside the
// hermetic sandbox created by scripts/sandbox-test.sh.
//
// Every test package calls sandbox.Main from its TestMain. If the process is
// not inside the sandbox — or anything that could reach real cloud
// credentials, a real cloud CLI, or an LLM/API key is visible — the test binary
// exits before a single test runs. This is a guardrail against accidentally
// using a developer's local AWS/GCP credentials (~/.aws, ~/.config/gcloud,
// AWS_PROFILE, GOOGLE_APPLICATION_CREDENTIALS, ...) during testing.
//
// It is imported only by _test.go files and never linked into the CLI binary.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// MarkerFile is created by scripts/sandbox-test.sh inside the sandbox HOME.
const MarkerFile = ".driftguard-sandbox"

// blockedTools must never resolve to a real binary inside the sandbox.
var blockedTools = []string{"aws", "gcloud", "gsutil", "az", "terraform", "terragrunt", "tofu", "pulumi", "tflint", "checkov", "trivy", "gh", "glab", "kubectl"}

// allowedPrefixed are sandbox-owned variables that share a credential-ish
// prefix but are safe (they point at /dev/null or empty sandbox dirs).
var allowedPrefixed = map[string]bool{
	"AWS_CONFIG_FILE":               true,
	"AWS_SHARED_CREDENTIALS_FILE":   true,
	"AWS_EC2_METADATA_DISABLED":     true,
	"CLOUDSDK_CONFIG":               true,
	"CLOUDSDK_CORE_DISABLE_PROMPTS": true,
	"GCE_METADATA_HOST":             true,
	"GCE_METADATA_IP":               true,
}

var credentialPrefixes = []string{"AWS_", "GOOGLE_", "GCLOUD_", "CLOUDSDK_", "GCE_", "ARM_", "AZURE_", "TF_TOKEN_", "TF_VAR_"}

var secretMarkers = []string{"TOKEN", "SECRET", "API_KEY", "APIKEY", "PASSWORD", "CREDENTIAL", "PRIVATE_KEY", "WEBHOOK"}

// Verify returns an error describing every way the current process is NOT
// inside the hermetic sandbox. A nil error means it is safe to run tests.
func Verify() error { return verify(os.Environ(), os.Getenv, exec.LookPath, fileExists) }

func verify(environ []string, getenv func(string) string, lookPath func(string) (string, error), exists func(string) bool) error {
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	if getenv("DRIFTGUARD_SANDBOX") != "1" {
		add("DRIFTGUARD_SANDBOX is not 1 (tests were not started by scripts/sandbox-test.sh)")
	}
	if getenv("DRIFTGUARD_OFFLINE") == "" {
		add("DRIFTGUARD_OFFLINE is not set")
	}
	dir := getenv("DRIFTGUARD_SANDBOX_DIR")
	if dir == "" {
		add("DRIFTGUARD_SANDBOX_DIR is not set")
	}
	home := getenv("HOME")
	if dir != "" && !within(dir, home) {
		add("HOME=%q is outside the sandbox (real ~/.aws or ~/.config/gcloud could be read)", home)
	}
	if !exists(filepath.Join(home, MarkerFile)) {
		add("HOME has no %s marker", MarkerFile)
	}
	for _, k := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if getenv(k) != os.DevNull {
			add("%s must be %s, got %q", k, os.DevNull, getenv(k))
		}
	}
	if g := getenv("CLOUDSDK_CONFIG"); dir == "" || !within(dir, g) {
		add("CLOUDSDK_CONFIG=%q is outside the sandbox (real gcloud credentials could be read)", g)
	}
	if x := getenv("XDG_CONFIG_HOME"); dir != "" && !within(dir, x) {
		add("XDG_CONFIG_HOME=%q is outside the sandbox", x)
	}

	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if allowedPrefixed[k] || v == "" {
			continue
		}
		if credentialLike(k) {
			add("credential-like variable %s is set", k)
		}
	}

	for _, tool := range blockedTools {
		p, err := lookPath(tool)
		if err != nil {
			continue // not on PATH at all: fine
		}
		if dir == "" || !within(dir, p) {
			add("real %q binary is reachable on PATH at %s", tool, p)
		}
	}

	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return errors.New("refusing to run tests outside the DriftGuard sandbox:\n  - " +
		strings.Join(problems, "\n  - ") +
		"\nRun tests with `make test` or `scripts/sandbox-test.sh <packages> [go test flags]`.")
}

func credentialLike(k string) bool {
	for _, p := range credentialPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	for _, m := range secretMarkers {
		if strings.Contains(k, m) {
			return true
		}
	}
	return false
}

// within reports whether path is dir or inside it.
func within(dir, path string) bool {
	if path == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Main is the TestMain body for every DriftGuard test package:
//
//	func TestMain(m *testing.M) { sandbox.Main(m) }
func Main(m *testing.M) {
	if err := Verify(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	os.Exit(m.Run())
}
