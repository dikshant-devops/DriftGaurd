package detect

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyUnitPath(t *testing.T) {
	cases := []struct {
		rel, override string
		want          UnitPlacement
	}{
		{"live/prod/us-east-1/network/vpc", "", UnitPlacement{Env: "prod", Region: "us-east-1", Component: "network/vpc"}},
		{"environments/dev", "", UnitPlacement{Env: "dev", Component: "."}},
		{"envs/staging/app", "", UnitPlacement{Env: "staging", Component: "app"}},
		{"infra/prod/europe-west4/gke", "", UnitPlacement{Env: "prod", Region: "europe-west4", Component: "gke"}},
		{"stacks/team-a/db", "", UnitPlacement{Env: "team-a", Component: "db"}},
		{"terraform/network", "", UnitPlacement{Component: "terraform/network"}},
		{".", "", UnitPlacement{Component: "."}},
		{"live/acct/app", "prod", UnitPlacement{Env: "prod", Component: "app"}},
		{"services/api", "qa", UnitPlacement{Env: "qa", Component: "services/api"}},
	}
	for _, c := range cases {
		if got := ClassifyUnitPath(c.rel, c.override); got != c.want {
			t.Errorf("ClassifyUnitPath(%q, %q) = %+v, want %+v", c.rel, c.override, got, c.want)
		}
	}
}

func TestEnvOverrideFromEnvHCL(t *testing.T) {
	root := t.TempDir()
	unit := filepath.Join(root, "live", "acct-1", "app")
	if err := os.MkdirAll(unit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "live", "acct-1", "env.hcl"), []byte("locals {\n  environment = \"prod\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := EnvOverride(root, unit); got != "prod" {
		t.Errorf("EnvOverride = %q, want prod", got)
	}
	if got := EnvOverride(root, root); got != "" {
		t.Errorf("EnvOverride(root) = %q, want empty", got)
	}
}
