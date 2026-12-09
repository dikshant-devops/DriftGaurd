package detect

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// UnitPlacement is where a unit sits in a repo's environment layout, derived
// from its path: live/prod/us-east-1/network/vpc -> env "prod", region
// "us-east-1", component "network/vpc".
type UnitPlacement struct {
	Env       string `json:"env,omitempty"`
	Region    string `json:"region,omitempty"`
	Component string `json:"component"`
}

// envContainers are directory names whose child is an environment name.
var envContainers = map[string]bool{
	"environments": true, "environment": true, "envs": true, "env": true,
	"live": true, "stages": true, "stacks": true, "deployments": true, "accounts": true,
}

// knownEnvs are common environment names recognized anywhere in a path.
var knownEnvs = map[string]bool{
	"dev": true, "develop": true, "development": true, "sandbox": true, "sbx": true,
	"test": true, "testing": true, "qa": true, "uat": true, "int": true, "integration": true,
	"stage": true, "stg": true, "staging": true, "preprod": true, "pre-prod": true,
	"prod": true, "prd": true, "production": true, "dr": true, "shared": true, "global": true, "mgmt": true,
}

// Cloud region shapes: AWS us-east-1 / eu-central-2 / us-gov-west-1,
// GCP us-central1 / europe-west4, Azure eastus / westeurope (only when
// directly under an env, to avoid false positives).
var (
	reAWSRegion = regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-\d$`)
	reGCPRegion = regexp.MustCompile(`^[a-z]+-[a-z]+\d$`)
)

func isRegion(seg string) bool { return reAWSRegion.MatchString(seg) || reGCPRegion.MatchString(seg) }

// ClassifyUnitPath derives env/region/component from a unit's root-relative,
// slash-separated directory. envOverride (e.g. from a Terragrunt env.hcl) wins
// over path heuristics when non-empty. A unit with no recognizable env keeps
// its whole path as the component.
func ClassifyUnitPath(rel, envOverride string) UnitPlacement {
	rel = strings.Trim(path.Clean(strings.ReplaceAll(rel, "\\", "/")), "/")
	if rel == "." || rel == "" {
		return UnitPlacement{Env: envOverride, Component: "."}
	}
	segs := strings.Split(rel, "/")

	envIdx := -1
	for i, s := range segs {
		ls := strings.ToLower(s)
		if envContainers[ls] && i+1 < len(segs) {
			envIdx = i + 1
			break
		}
	}
	if envIdx < 0 {
		for i, s := range segs {
			if knownEnvs[strings.ToLower(s)] {
				envIdx = i
				break
			}
		}
	}

	p := UnitPlacement{}
	rest := segs
	if envIdx >= 0 {
		p.Env = segs[envIdx]
		rest = segs[envIdx+1:]
	}
	if len(rest) > 0 && isRegion(rest[0]) {
		p.Region = rest[0]
		rest = rest[1:]
	}
	if envOverride != "" {
		p.Env = envOverride
	}
	p.Component = strings.Join(rest, "/")
	if p.Component == "" {
		// The unit IS the env (or region) directory, e.g. environments/prod.
		p.Component = "."
	}
	if envIdx < 0 && envOverride == "" {
		p.Component = rel
	}
	return p
}

// reEnvLocal matches `environment = "prod"` / `env = "prod"` / `env_name = "prod"`
// (the conventional Terragrunt env.hcl locals).
var reEnvLocal = regexp.MustCompile(`(?m)^\s*(?:environment|env|env_name|stage)\s*=\s*"([A-Za-z0-9_.-]+)"`)

// EnvOverride looks for the nearest env.hcl (or environment.hcl) from unitDir
// up to root and returns the environment name it declares, or "". Both paths
// are absolute; the search never leaves root.
func EnvOverride(root, unitDir string) string {
	root = filepath.Clean(root)
	dir := filepath.Clean(unitDir)
	for {
		for _, name := range []string{"env.hcl", "environment.hcl"} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				if m := reEnvLocal.FindSubmatch(b); m != nil {
					return string(m[1])
				}
			}
		}
		if dir == root {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir || !strings.HasPrefix(parent, root) {
			return ""
		}
		dir = parent
	}
}
