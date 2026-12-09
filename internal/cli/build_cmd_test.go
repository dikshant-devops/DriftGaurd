package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildSpecDryRun(t *testing.T) {
	specDir := t.TempDir()
	specPath := filepath.Join(specDir, "spec.json")
	if err := os.WriteFile(specPath, []byte(`{"tool":"terraform","name":"acme","cloud":"aws","envs":["dev"],"regions":["us-east-1"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	if err := runBuild(context.Background(), []string{"--spec", specPath, "--dir", outDir, "--dry-run"}); err != nil {
		t.Fatalf("build --spec --dry-run: %v", err)
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Errorf("dry-run wrote files: %v", entries)
	}
}

func TestLoadBuildSpec(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.json")
	if err := os.WriteFile(p, []byte(`{"tool":"terragrunt","name":"x","cloud":"gcp","modules":["network"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sp, err := loadBuildSpec(p)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Tool != "terragrunt" || sp.Cloud != "gcp" || len(sp.Modules) != 1 {
		t.Errorf("spec not parsed: %+v", sp)
	}
}

func TestScaffoldInventoryTerraform(t *testing.T) {
	inv := scaffoldInventory("terraform", "aws", "/repo", []string{"dev", "prod"}, []string{"us-east-1"})
	if inv.Tool != "terraform" || inv.Version == 0 {
		t.Fatalf("unexpected inventory header: %+v", inv)
	}
	if len(inv.Units) != 2 {
		t.Fatalf("units = %v, want 2", inv.Units)
	}
	got := map[string]string{}
	for _, u := range inv.Units {
		got[u.Dir] = u.Backend
	}
	if got["environments/dev"] != "s3" || got["environments/prod"] != "s3" {
		t.Errorf("terraform units/backends wrong: %+v", inv.Units)
	}
}

func TestScaffoldInventoryTerragrunt(t *testing.T) {
	inv := scaffoldInventory("terragrunt", "", "/repo", []string{"dev"}, []string{"us-east-1", "eu-west-1"})
	// dev × 2 regions = 2 component units.
	if len(inv.Units) != 2 {
		t.Fatalf("units = %v, want 2", inv.Units)
	}
	want := map[string]bool{"dev/us-east-1/app": true, "dev/eu-west-1/app": true}
	for _, u := range inv.Units {
		if !want[u.Dir] {
			t.Errorf("unexpected unit %q", u.Dir)
		}
	}
}

func TestBackendType(t *testing.T) {
	for cloud, want := range map[string]string{"aws": "s3", "gcp": "gcs", "azure": "azurerm", "none": "local", "": "local"} {
		if got := backendType(cloud); got != want {
			t.Errorf("backendType(%q) = %q, want %q", cloud, got, want)
		}
	}
}
