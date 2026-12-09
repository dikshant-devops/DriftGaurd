package scaffold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"driftguard/internal/detect"
)

func assertValidHCL(t *testing.T, dir, rel string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	_, diags := hclsyntax.ParseConfig(data, rel, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		t.Errorf("generated %s is not valid HCL: %s\n%s", rel, diags.Error(), data)
	}
}

func TestGenerateTerraform(t *testing.T) {
	dir := t.TempDir()
	written, err := Generate(Options{Tool: "terraform", Name: "acme", Dir: dir, Envs: []string{"dev", "prod"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(written) == 0 {
		t.Fatal("no files written")
	}
	for _, f := range []string{"versions.tf", "variables.tf", "main.tf", "environments/dev/backend.tf", "environments/prod/terraform.tfvars"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f))); err != nil {
			t.Errorf("expected %s: %v", f, err)
		}
	}
	assertValidHCL(t, dir, "versions.tf")
	assertValidHCL(t, dir, "variables.tf")
	assertValidHCL(t, dir, "environments/dev/backend.tf")

	res, err := detect.Detect(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != detect.Terraform {
		t.Errorf("detect = %s, want terraform", res.Tool)
	}
}

func TestGenerateTerragrunt(t *testing.T) {
	dir := t.TempDir()
	_, err := Generate(Options{Tool: "terragrunt", Name: "acme", Dir: dir, Envs: []string{"dev", "prod"}, Regions: []string{"us-east-1", "eu-west-1"}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidHCL(t, dir, "root.hcl")
	assertValidHCL(t, dir, "_envcommon/app.hcl")
	assertValidHCL(t, dir, "dev/us-east-1/app/terragrunt.hcl")

	res, err := detect.Detect(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tool != detect.Terragrunt {
		t.Fatalf("detect = %s, want terragrunt", res.Tool)
	}
	// 2 envs * 2 regions = 4 component units.
	if len(res.Units) != 4 {
		t.Errorf("units = %d (%v), want 4", len(res.Units), res.Units)
	}
}

func TestGenerateCloudAware(t *testing.T) {
	cases := []struct {
		cloud, backend, provider string
	}{
		{"aws", `backend "s3"`, `provider "aws"`},
		{"gcp", `backend "gcs"`, `provider "google"`},
		{"azure", `backend "azurerm"`, `provider "azurerm"`},
	}
	for _, tc := range cases {
		t.Run(tc.cloud, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := Generate(Options{
				Tool: "terraform", Name: "acme", Cloud: tc.cloud, Dir: dir,
				Envs: []string{"dev"}, Regions: []string{"us-east-1"},
			}); err != nil {
				t.Fatal(err)
			}
			// Every generated HCL file must parse — including the bootstrap module.
			for _, f := range []string{"versions.tf", "providers.tf", "variables.tf", "locals.tf", ".tflint.hcl", "environments/dev/backend.tf", "bootstrap/main.tf"} {
				assertValidHCL(t, dir, f)
			}
			readContains := func(rel, want string) {
				data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatalf("read %s: %v", rel, err)
				}
				if !strings.Contains(string(data), want) {
					t.Errorf("%s missing %q:\n%s", rel, want, data)
				}
			}
			readContains("providers.tf", tc.provider)
			readContains("environments/dev/backend.tf", tc.backend)
			readContains("versions.tf", "required_providers")
			if _, err := os.Stat(filepath.Join(dir, ".gitignore")); err != nil {
				t.Errorf(".gitignore not generated: %v", err)
			}
		})
	}
}

func TestGenerateTerragruntCloudAware(t *testing.T) {
	cases := []struct{ cloud, backend, provider string }{
		{"aws", `backend = "s3"`, `provider "aws"`},
		{"gcp", `backend = "gcs"`, `provider "google"`},
		{"azure", `backend = "azurerm"`, `provider "azurerm"`},
	}
	for _, tc := range cases {
		t.Run(tc.cloud, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := Generate(Options{
				Tool: "terragrunt", Name: "acme", Cloud: tc.cloud, Dir: dir,
				Envs: []string{"dev"}, Regions: []string{"us-east-1"},
			}); err != nil {
				t.Fatal(err)
			}
			assertValidHCL(t, dir, "root.hcl")
			assertValidHCL(t, dir, "dev/us-east-1/app/terragrunt.hcl")
			data, err := os.ReadFile(filepath.Join(dir, "root.hcl"))
			if err != nil {
				t.Fatal(err)
			}
			s := string(data)
			if !strings.Contains(s, tc.backend) {
				t.Errorf("root.hcl missing %q:\n%s", tc.backend, s)
			}
			if !strings.Contains(s, tc.provider) {
				t.Errorf("root.hcl provider generate missing %q:\n%s", tc.provider, s)
			}
		})
	}
}

func TestGenerateDryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	paths, err := Generate(Options{
		Tool: "terraform", Name: "acme", Cloud: "aws", Dir: dir,
		Envs: []string{"dev"}, Regions: []string{"us-east-1"}, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("dry-run should return the would-write paths")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("dry-run must not write anything, got %v", entries)
	}
}

func TestGenerateSkipExistingAdds(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(Options{
		Tool: "terraform", Name: "acme", Cloud: "aws", Dir: dir,
		Envs: []string{"dev"}, Regions: []string{"us-east-1"},
	}); err != nil {
		t.Fatal(err)
	}
	// Add a new env with skip-existing: existing files skipped, new env written.
	written, err := Generate(Options{
		Tool: "terraform", Name: "acme", Cloud: "aws", Dir: dir,
		Envs: []string{"dev", "prod"}, Regions: []string{"us-east-1"}, SkipExisting: true,
	})
	if err != nil {
		t.Fatalf("skip-existing add should not error: %v", err)
	}
	for _, w := range written {
		if strings.HasPrefix(w, "environments/dev/") || w == "versions.tf" {
			t.Errorf("existing file should have been skipped, got %s", w)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "environments", "prod", "backend.tf")); err != nil {
		t.Errorf("new env not written: %v", err)
	}
}

func TestNoneHasNoBootstrap(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(Options{Tool: "terraform", Name: "acme", Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bootstrap", "main.tf")); !os.IsNotExist(err) {
		t.Error("cloud=none should not generate a bootstrap module")
	}
}

func TestGenerateNetworkModule(t *testing.T) {
	cases := map[string]string{
		"aws":   "terraform-aws-modules/vpc/aws",
		"gcp":   "terraform-google-modules/network/google",
		"azure": "Azure/vnet/azurerm",
	}
	for cloud, source := range cases {
		t.Run(cloud, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := Generate(Options{
				Tool: "terraform", Name: "acme", Cloud: cloud, Modules: []string{"network"},
				Dir: dir, Envs: []string{"dev"}, Regions: []string{"us-east-1"},
			}); err != nil {
				t.Fatal(err)
			}
			assertValidHCL(t, dir, "modules/network/main.tf")
			data, err := os.ReadFile(filepath.Join(dir, "modules", "network", "main.tf"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), source) {
				t.Errorf("network module missing upstream source %q:\n%s", source, data)
			}
		})
	}
}

func TestGenerateRejectsUnknownModule(t *testing.T) {
	if _, err := Generate(Options{
		Tool: "terraform", Name: "x", Cloud: "aws", Modules: []string{"bogus"}, Dir: t.TempDir(),
	}); err == nil {
		t.Error("expected rejection of an unknown --modules value")
	}
}

func TestGenerateRejectsBadCloud(t *testing.T) {
	if _, err := Generate(Options{Tool: "terraform", Name: "x", Cloud: "digitalocean", Dir: t.TempDir()}); err == nil {
		t.Error("expected rejection of an unknown --cloud value")
	}
}

func TestGenerateRejectsUnsafeInputs(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{"name with space/bang", Options{Tool: "terraform", Name: "bad name!"}},
		{"name with hcl injection", Options{Tool: "terraform", Name: `x"; evil = "`}},
		{"env path traversal", Options{Tool: "terraform", Name: "ok", Envs: []string{"../../etc"}}},
		{"env with separator", Options{Tool: "terraform", Name: "ok", Envs: []string{"a/b"}}},
		{"region with separator", Options{Tool: "terragrunt", Name: "ok", Envs: []string{"dev"}, Regions: []string{"x/../y"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.opts.Dir = dir
			if _, err := Generate(tc.opts); err == nil {
				t.Fatalf("expected rejection for %+v", tc.opts)
			}
			// A rejected generation must not write anything.
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Errorf("rejected generation left files behind: %v", entries)
			}
		})
	}
}

func TestGenerateNoPartialWriteOnBadTool(t *testing.T) {
	// An unsupported tool is rejected during dispatch; nothing must be written.
	dir := t.TempDir()
	if _, err := Generate(Options{Tool: "pulumi", Name: "ok", Dir: dir}); err == nil {
		t.Fatal("expected error for unsupported tool")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("unsupported tool wrote files: %v", entries)
	}
}

func TestRefuseOverwrite(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(Options{Tool: "terraform", Name: "x", Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(Options{Tool: "terraform", Name: "x", Dir: dir}); err == nil {
		t.Fatal("expected refusal to overwrite without --force")
	}
	if _, err := Generate(Options{Tool: "terraform", Name: "x", Dir: dir, Force: true}); err != nil {
		t.Fatalf("--force should allow overwrite: %v", err)
	}
}
