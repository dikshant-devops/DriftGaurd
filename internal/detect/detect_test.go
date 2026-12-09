package detect

import (
	"os"
	"path/filepath"
	"testing"
)

// buildTree creates files (with empty content) at the given relative paths
// under a fresh temp dir and returns the root.
func buildTree(t *testing.T, paths ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, p := range paths {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("# fixture\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDetectTerraformOnly(t *testing.T) {
	root := buildTree(t,
		"main.tf", "variables.tf",
		"modules/vpc/main.tf", // module, should not be a unit
	)
	res, err := Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != Terraform {
		t.Fatalf("Tool = %q, want terraform", res.Tool)
	}
	// Only the root "." should be a unit; the module is filtered out.
	if len(res.Units) != 1 || res.Units[0] != "." {
		t.Errorf("Units = %v, want [\".\"]", res.Units)
	}
}

func TestDetectTerragrunt(t *testing.T) {
	root := buildTree(t,
		"root.hcl",
		"non-prod/us-east-1/qa/mysql/terragrunt.hcl",
		"non-prod/us-east-1/qa/web/terragrunt.hcl",
		"_envcommon/mysql.hcl",
	)
	res, err := Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != Terragrunt {
		t.Fatalf("Tool = %q, want terragrunt", res.Tool)
	}
	if len(res.Units) != 2 {
		t.Errorf("Units = %v, want 2 units", res.Units)
	}
}

func TestDetectMixed(t *testing.T) {
	root := buildTree(t,
		"stack/terragrunt.hcl",
		"stack/main.tf", // same dir => mixed
	)
	res, err := Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != Mixed {
		t.Fatalf("Tool = %q, want mixed", res.Tool)
	}
	if len(res.Notes) == 0 {
		t.Error("expected a note explaining the mixed directory")
	}
}

func TestDetectUnknown(t *testing.T) {
	root := buildTree(t, "README.md", "docs/guide.md")
	res, err := Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != Unknown {
		t.Fatalf("Tool = %q, want unknown", res.Tool)
	}
}

func TestDetectExcludesDirs(t *testing.T) {
	root := buildTree(t,
		"main.tf",
		".terraform/modules/x/main.tf", // must be ignored
		"vendor/thing/main.tf",         // excluded by caller
	)
	res, err := Detect(root, []string{"vendor"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != Terraform {
		t.Fatalf("Tool = %q, want terraform", res.Tool)
	}
	for _, u := range res.Units {
		if u == "vendor/thing" || u == ".terraform/modules/x" {
			t.Errorf("excluded dir leaked into units: %q", u)
		}
	}
}

func TestIsIaCDir(t *testing.T) {
	root := buildTree(t, "main.tf")
	if !IsIaCDir(root) {
		t.Error("expected IsIaCDir true for dir with .tf")
	}
	empty := t.TempDir()
	if IsIaCDir(empty) {
		t.Error("expected IsIaCDir false for empty dir")
	}
}

func TestDetectOpenTofu(t *testing.T) {
	// A .tofu override file signals OpenTofu even though .tf files are present.
	root := buildTree(t, "main.tf", "override.tofu")
	res, err := Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != OpenTofu {
		t.Fatalf("Tool = %q, want opentofu", res.Tool)
	}
	if len(res.Units) != 1 || res.Units[0] != "." {
		t.Errorf("Units = %v, want [\".\"]", res.Units)
	}
}

func TestDetectPlainTFStaysTerraform(t *testing.T) {
	// No .tofu files => defaults to Terraform (overridable via --tool).
	root := buildTree(t, "main.tf")
	res, err := Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != Terraform {
		t.Fatalf("Tool = %q, want terraform", res.Tool)
	}
}
