package lint

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/detect"
	"driftguard/internal/engine"
	"driftguard/internal/findings"
	"driftguard/internal/inventory"
	"driftguard/internal/repograph"
)

func graphFor(t *testing.T, root string) *repograph.Graph {
	t.Helper()
	res, err := detect.Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err := repograph.Build(root, inventory.Build(root, res))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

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

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func rules(r findings.Report) map[string]int {
	m := map[string]int{}
	for _, f := range r.Findings {
		m[f.Rule]++
	}
	return m
}

func TestBuiltinRulesOnFixtures(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	g := graphFor(t, root)
	rep := Check(g, g.Units, Options{})
	got := rules(rep)
	if got["DG002"] != 1 {
		t.Errorf("expected 1 DG002 (prod aws provider unpinned), got %v", rep.Findings)
	}
	if got["DG005"] != 1 {
		t.Errorf("expected 1 DG005 (prod var.size has no description), got %v", rep.Findings)
	}
	for _, id := range []string{"DG001", "DG003", "DG006", "DG007", "DG008", "DG009"} {
		if got[id] != 0 {
			t.Errorf("unexpected %s on clean fixture: %v", id, rep.Findings)
		}
	}
	if !rep.Passed() {
		t.Errorf("fixture has no error-level issues: %+v", rep.Findings)
	}

	tg := copyFixture(t, "tg-live")
	tgRep := Check(graphFor(t, tg), graphFor(t, tg).Units, Options{})
	if rules(tgRep)["DG010"] != 1 {
		t.Errorf("expected DG010 for dependency without mock_outputs: %+v", tgRep.Findings)
	}
}

func TestBuiltinRulesCatchBadPractices(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"envs/prod/main.tf": `
variable "db_password" {
  type = string
}

module "net" {
  source = "terraform-aws-modules/vpc/aws"
}

module "git" {
  source = "git::https://example.com/m.git//x"
}

module "local" {
  source = "../../modules/thing"
}

resource "aws_instance" "x" {
  ami = "ami-1"
  lifecycle {
    ignore_changes = all
  }
}
`,
		"modules/thing/main.tf": `
provider "aws" {
  region = "us-east-1"
}

output "api_token" {
  value = "x"
}
`,
	})
	g := graphFor(t, root)
	rep := Check(g, g.Units, Options{})
	got := rules(rep)
	want := map[string]int{"DG001": 1, "DG002": 1, "DG003": 2, "DG005": 1, "DG006": 2, "DG007": 1, "DG008": 1, "DG009": 1, "DG011": 1}
	for id, n := range want {
		if got[id] != n {
			t.Errorf("%s: got %d, want %d", id, got[id], n)
		}
	}
	if rep.Passed() {
		t.Error("unpinned modules and unmarked secrets must fail the gate")
	}
	for _, f := range rep.Findings {
		if f.Rule == "DG006" && f.File == "" {
			t.Errorf("findings must carry a location: %+v", f)
		}
	}

	// Options: disable + severity override.
	rep = Check(g, g.Units, Options{Disabled: map[string]bool{"DG003": true}, Severity: map[string]findings.Severity{"DG006": findings.Warning}})
	if rules(rep)["DG003"] != 0 || !rep.Passed() {
		t.Errorf("disable/override not applied: %+v", rep.Findings)
	}
}

func TestPinned(t *testing.T) {
	cases := map[[2]string]bool{
		{"terraform-aws-modules/vpc/aws", "~> 5.0"}:                true,
		{"terraform-aws-modules/vpc/aws", ""}:                      false,
		{"git::https://example.com/m.git//x?ref=v1.2.3", ""}:       true,
		{"git::https://example.com/m.git//x", ""}:                  false,
		{"github.com/acme/mods//vpc?ref=0a1b2c3", ""}:              true,
		{"tfr:///terraform-aws-modules/vpc/aws?version=5.0.0", ""}: false,
		{"git@github.com:acme/mods.git//vpc?ref=v2", ""}:           true,
	}
	for in, want := range cases {
		if got := pinned(in[0], in[1]); got != want {
			t.Errorf("pinned(%q, %q) = %v, want %v", in[0], in[1], got, want)
		}
	}
}

func TestGateRunsExternalLintersViaFakes(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	g := graphFor(t, root)
	fx := &engine.FakeToolExec{
		Installed: map[string]bool{"terraform": true, "tflint": true, "trivy": true},
		Results: map[string]engine.ToolResult{
			"terraform fmt":        {ExitCode: 3, Stdout: []byte("main.tf\n")},
			"tflint --format=json": {ExitCode: 2, Stdout: []byte(`{"issues":[{"rule":{"name":"terraform_unused_declarations","severity":"warning","link":"https://lint/x"},"message":"variable \"x\" is declared but not used","range":{"filename":"main.tf","start":{"line":7}}}],"errors":[]}`)},
			"trivy config":         {Stdout: []byte(`{"Results":[{"Target":"main.tf","Misconfigurations":[{"ID":"AVD-AWS-0086","Title":"S3 bucket does not block public access","Severity":"HIGH","Resolution":"enable public access block","CauseMetadata":{"StartLine":23}}]}]}`)},
		},
	}
	rep := Gate(context.Background(), g, root, g.Select(inventory.Selector{Env: "dev"}), GateOptions{Exec: fx, Tool: "terraform"})
	got := rules(rep)
	if got["terraform:fmt"] == 0 || got["tflint:terraform_unused_declarations"] == 0 || got["trivy:AVD-AWS-0086"] == 0 {
		t.Fatalf("external findings missing: %+v", rep.Findings)
	}
	files := map[string]bool{}
	for _, f := range rep.Findings {
		if f.Rule == "trivy:AVD-AWS-0086" {
			if f.Severity != findings.Error || f.Line != 23 {
				t.Errorf("trivy finding mapped wrong: %+v", f)
			}
			files[f.File] = true
		}
	}
	// The dev unit AND the local module it uses are both scanned, with
	// repo-relative paths.
	if !files["environments/dev/main.tf"] || !files["modules/app/main.tf"] {
		t.Errorf("expected trivy findings for the unit and its module, got files %v", files)
	}
	// dev unit + modules/app were linted; no validate without --validate.
	for _, c := range fx.Calls {
		if strings.HasPrefix(c, "terraform validate") || strings.HasPrefix(c, "terraform init") {
			t.Errorf("validate must be opt-in, got call %q", c)
		}
	}
}

func TestGateValidateAndStrict(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	g := graphFor(t, root)
	fx := &engine.FakeToolExec{
		Installed: map[string]bool{"terraform": true},
		Results: map[string]engine.ToolResult{
			"terraform validate": {Stdout: []byte(`{"valid":false,"diagnostics":[{"severity":"error","summary":"Unsupported argument","detail":"An argument named \"amii\" is not expected here.","range":{"filename":"main.tf","start":{"line":12}}}]}`)},
		},
	}
	rep := Gate(context.Background(), g, root, g.Select(inventory.Selector{Env: "dev"}), GateOptions{Exec: fx, Tool: "terraform", Validate: true, Strict: true})
	got := rules(rep)
	if got["terraform:validate"] == 0 {
		t.Errorf("validate diagnostics not reported: %+v", rep.Findings)
	}
	if got["DG100"] == 0 {
		t.Errorf("--strict must flag missing tflint: %+v", rep.Findings)
	}
	sawInit := false
	for _, c := range fx.Calls {
		if strings.HasPrefix(c, "terraform init") {
			sawInit = strings.Contains(c, "-backend=false") && strings.Contains(c, "-lockfile=readonly")
		}
	}
	if !sawInit {
		t.Errorf("validate must init with -backend=false -lockfile=readonly: %v", fx.Calls)
	}
}

func TestGateBuiltinOnlyNotes(t *testing.T) {
	root := copyFixture(t, "tg-live")
	g := graphFor(t, root)
	rep := Gate(context.Background(), g, root, g.Units, GateOptions{})
	if len(rep.Notes) == 0 {
		t.Error("builtin-only run should note that external linters were skipped")
	}
}
