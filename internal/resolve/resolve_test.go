package resolve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/backup"
	"driftguard/internal/drift"
)

func tempUnit(t *testing.T, mainTF string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(mainTF), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCodifyLiteralUpdate(t *testing.T) {
	dir := tempUnit(t, `resource "aws_instance" "web" {
  instance_type = "t3.micro"
}
`)
	f := drift.Finding{
		Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web",
		Kind: drift.KindUpdate, IsDrift: true,
		Before: map[string]any{"instance_type": "t3.micro"},
		After:  map[string]any{"instance_type": "t3.large"},
	}
	rs := ResolveUnit("terraform", dir, []drift.Finding{f})
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("got %+v, want one codified", rs)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(data), `instance_type = "t3.large"`) {
		t.Errorf("file not codified:\n%s", data)
	}
}

func TestPreviewProducesDiffWithoutWriting(t *testing.T) {
	original := `resource "aws_instance" "web" {
  instance_type = "t3.micro"
}
`
	dir := tempUnit(t, original)
	f := drift.Finding{
		Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web",
		Kind: drift.KindUpdate, IsDrift: true,
		Before: map[string]any{"instance_type": "t3.micro"},
		After:  map[string]any{"instance_type": "t3.large"},
	}
	rs := PreviewUnit("terraform", dir, []drift.Finding{f})
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("got %+v, want one codified preview", rs)
	}
	if rs[0].Diff == "" {
		t.Fatal("preview must include a unified diff")
	}
	if !strings.Contains(rs[0].Diff, `-  instance_type = "t3.micro"`) ||
		!strings.Contains(rs[0].Diff, `+  instance_type = "t3.large"`) {
		t.Errorf("diff missing the change:\n%s", rs[0].Diff)
	}
	// GUARDRAIL: preview must NOT touch the file on disk.
	data, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if string(data) != original {
		t.Errorf("preview wrote to disk:\n%s", data)
	}
}

func TestGenerateImportBlocks(t *testing.T) {
	dir := t.TempDir()
	create := drift.Finding{Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web", Kind: drift.KindCreate}
	indexed := drift.Finding{Unit: ".", Address: `aws_instance.web["a"]`, Type: "aws_instance", Name: "web", Kind: drift.KindCreate}

	rs := GenerateImports(dir, []drift.Finding{create, indexed}, nil)
	var imported, suggested int
	for _, r := range rs {
		switch r.Action {
		case ActionImportBlock:
			imported++
		case ActionSuggestedPatch:
			suggested++
		}
	}
	if imported != 1 || suggested != 1 {
		t.Fatalf("imported=%d suggested=%d, want 1/1 (indexed → suggestion): %+v", imported, suggested, rs)
	}

	data, err := os.ReadFile(filepath.Join(dir, "dg-imports.tf"))
	if err != nil {
		t.Fatalf("dg-imports.tf not written: %v", err)
	}
	s := string(data)
	if !strings.Contains(s, "import {") ||
		!strings.Contains(s, "to = aws_instance.web") ||
		!strings.Contains(s, `id = "REPLACE_WITH_ID"`) {
		t.Errorf("unexpected import block:\n%s", s)
	}
	// The indexed address must NOT have been written as a block.
	if strings.Contains(s, `web["a"]`) {
		t.Errorf("indexed resource should not be written to dg-imports.tf:\n%s", s)
	}
}

func TestPulumiCodifyBacksUpAndReverts(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "index.ts")
	original := "const web = new aws.ec2.Instance(\"web\", { instanceType: \"t3.micro\" });\n"
	if err := os.WriteFile(prog, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	bk, err := backup.NewSet(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := drift.Finding{
		Unit: ".", Address: "web", Type: "aws:ec2/instance:Instance", Name: "web",
		Kind:   drift.KindUpdate,
		Before: map[string]any{"instanceType": "t3.large"}, // live (refreshed)
		After:  map[string]any{"instanceType": "t3.micro"}, // program
	}
	rs := ResolveUnitOpts("pulumi", dir, []drift.Finding{f}, bk)
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("expected one codified resolution, got %+v", rs)
	}
	if data, _ := os.ReadFile(prog); !strings.Contains(string(data), "t3.large") {
		t.Fatalf("pulumi program not codified:\n%s", data)
	}
	// The edit is backed up and reverts byte-for-byte.
	restored, err := backup.Revert(dir)
	if err != nil || len(restored) != 1 {
		t.Fatalf("revert: restored=%v err=%v", restored, err)
	}
	if data, _ := os.ReadFile(prog); string(data) != original {
		t.Errorf("revert did not restore the original:\n%s", data)
	}
}

func TestCodifyWithBackupIsRevertible(t *testing.T) {
	original := "resource \"aws_instance\" \"web\" {\n  instance_type = \"t3.micro\"\n}\n"
	dir := tempUnit(t, original)
	bk, err := backup.NewSet(dir) // use the unit dir as the backup root
	if err != nil {
		t.Fatal(err)
	}
	f := drift.Finding{
		Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web",
		Kind: drift.KindUpdate, IsDrift: true,
		Before: map[string]any{"instance_type": "t3.micro"},
		After:  map[string]any{"instance_type": "t3.large"},
	}
	rs := ResolveUnitOpts("terraform", dir, []drift.Finding{f}, bk)
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("got %+v, want one codified", rs)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(data), `instance_type = "t3.large"`) {
		t.Fatalf("file not codified:\n%s", data)
	}

	restored, err := backup.Revert(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 {
		t.Fatalf("expected 1 restored file, got %v", restored)
	}
	data, _ = os.ReadFile(filepath.Join(dir, "main.tf"))
	if string(data) != original {
		t.Errorf("revert did not restore the original:\n%s", data)
	}
}

func TestReferenceBecomesSuggestion(t *testing.T) {
	dir := tempUnit(t, `resource "aws_instance" "web" {
  instance_type = var.size
}
`)
	f := drift.Finding{
		Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web",
		Kind: drift.KindUpdate, IsDrift: true,
		Before: map[string]any{"instance_type": "t3.micro"},
		After:  map[string]any{"instance_type": "t3.large"},
	}
	rs := ResolveUnit("terraform", dir, []drift.Finding{f})
	if rs[0].Action != ActionSuggestedPatch {
		t.Fatalf("reference should not be codified, got %s", rs[0].Action)
	}
	// File must be UNCHANGED (no silent rewrite of an abstraction).
	data, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(data), "instance_type = var.size") {
		t.Errorf("abstraction was overwritten:\n%s", data)
	}
}

func TestReplaceNeedsHuman(t *testing.T) {
	dir := tempUnit(t, `resource "aws_db_instance" "main" {}`)
	f := drift.Finding{Unit: ".", Address: "aws_db_instance.main", Type: "aws_db_instance", Name: "main", Kind: drift.KindReplace}
	rs := ResolveUnit("terraform", dir, []drift.Finding{f})
	if rs[0].Action != ActionNeedsHuman {
		t.Errorf("replace should be needs-human, got %s", rs[0].Action)
	}
}

func TestTerragruntConservative(t *testing.T) {
	dir := t.TempDir()
	f := drift.Finding{Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web", Kind: drift.KindUpdate,
		Before: map[string]any{"instance_type": "t3.micro"}, After: map[string]any{"instance_type": "t3.large"}}
	rs := ResolveUnit("terragrunt", dir, []drift.Finding{f})
	if rs[0].Action != ActionSuggestedPatch {
		t.Errorf("terragrunt update should be a suggestion in v1, got %s", rs[0].Action)
	}
	if AnyCodified(rs) {
		t.Error("terragrunt path must not auto-codify in v1")
	}
}

// TestNormalPlanCodifiesLiveValue is the core harness contract: a NORMAL plan
// (refresh on) reports Before = live infrastructure and After = what the code
// says. Codify must write the live value into code so the next plan is a no-op.
func TestNormalPlanCodifiesLiveValue(t *testing.T) {
	dir := tempUnit(t, "resource \"aws_instance\" \"web\" {\n  instance_type = \"t3.micro\"\n}\n")
	f := drift.Finding{
		Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web",
		Kind: drift.KindUpdate, IsDrift: false,
		Before: map[string]any{"instance_type": "t3.large"}, // live
		After:  map[string]any{"instance_type": "t3.micro"}, // code
	}
	rs := ResolveUnit("terraform", dir, []drift.Finding{f})
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("got %+v, want one codified", rs)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(data), `instance_type = "t3.large"`) {
		t.Errorf("normal-plan drift must codify the LIVE value (Before):\n%s", data)
	}
}

// TestModuleFindingNeverEditsRootBlock guards against address confusion: drift
// on module.app.aws_s3_bucket.this must not rewrite a same-named root resource.
func TestModuleFindingNeverEditsRootBlock(t *testing.T) {
	original := "resource \"aws_s3_bucket\" \"this\" {\n  bucket = \"root-bucket\"\n}\n"
	dir := tempUnit(t, original)
	f := drift.Finding{
		Unit: ".", Address: "module.app.aws_s3_bucket.this", Module: "module.app",
		Type: "aws_s3_bucket", Name: "this", Kind: drift.KindUpdate,
		Before: map[string]any{"bucket": "app-bucket-live"},
		After:  map[string]any{"bucket": "app-bucket"},
	}
	rs := ResolveUnit("terraform", dir, []drift.Finding{f})
	if rs[0].Action != ActionSuggestedPatch {
		t.Fatalf("module-scoped finding should be a suggestion, got %s (%s)", rs[0].Action, rs[0].Reason)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "main.tf")); string(data) != original {
		t.Errorf("root block was edited for a module finding:\n%s", data)
	}
}

// TestSuggestionStatesDirectionAndMasksNestedSecrets: patches say "code -> live"
// and never print a value Terraform marked sensitive, even nested/before-only.
func TestSuggestionStatesDirectionAndMasksNestedSecrets(t *testing.T) {
	f := drift.Finding{
		Address: "aws_db_instance.db", Kind: drift.KindUpdate,
		Before:          map[string]any{"engine_version": "15.4", "master": map[string]any{"password": "hunter2"}},
		After:           map[string]any{"engine_version": "15.2", "master": map[string]any{"password": "old"}},
		SensitiveBefore: map[string]any{"master": map[string]any{"password": true}},
	}
	p := buildPatch(f)
	if !strings.Contains(p, "engine_version: code 15.2 -> live 15.4") {
		t.Errorf("patch should state code -> live direction:\n%s", p)
	}
	if strings.Contains(p, "hunter2") || strings.Contains(p, "old") {
		t.Errorf("patch leaked a nested sensitive value:\n%s", p)
	}
}

func TestImportBlocksUseKnownIDsAndAreIdempotent(t *testing.T) {
	dir := t.TempDir()
	create := drift.Finding{Unit: ".", Address: "aws_s3_bucket.logs", Type: "aws_s3_bucket", Name: "logs", Kind: drift.KindCreate}
	ids := map[string]string{"aws_s3_bucket.logs": "acme-logs"}
	rs := GenerateImportsWithIDs(dir, []drift.Finding{create}, ids, nil)
	if len(rs) != 1 || rs[0].Action != ActionImportBlock {
		t.Fatalf("got %+v", rs)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "dg-imports.tf"))
	if !strings.Contains(string(data), `id = "acme-logs"`) {
		t.Fatalf("known id not written:\n%s", data)
	}
	rs = GenerateImportsWithIDs(dir, []drift.Finding{create}, ids, nil)
	if rs[0].Action != ActionSkipped {
		t.Fatalf("second run must skip the existing import block: %+v", rs)
	}
	data2, _ := os.ReadFile(filepath.Join(dir, "dg-imports.tf"))
	if strings.Count(string(data2), "import {") != 1 {
		t.Errorf("duplicate import block written:\n%s", data2)
	}
}
