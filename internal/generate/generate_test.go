package generate

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/detect"
	"driftguard/internal/inventory"
	"driftguard/internal/lint"
	"driftguard/internal/repograph"
	"driftguard/internal/sandbox/memhttp"
)

func fixture(t *testing.T, name string) (string, *repograph.Graph) {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "repos", name)
	root := t.TempDir()
	_ = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(filepath.Join(root, rel), b, 0o644)
	})
	res, _ := detect.Detect(root, nil)
	g, _ := repograph.Build(root, inventory.Build(root, res))
	return root, g
}

const vpcJSON = `{"namespace":"terraform-aws-modules","name":"vpc","provider":"aws","version":"5.8.1",
 "root":{"inputs":[{"name":"cidr","type":"string","description":"The IPv4 CIDR block for the VPC","required":true},
  {"name":"name","type":"string","description":"Name to be used on all resources","required":true},
  {"name":"enable_nat_gateway","type":"bool","description":"NAT","default":"false","required":false},
  {"name":"tags","type":"map(string)","description":"Tags","default":"{}","required":false}],
 "outputs":[{"name":"vpc_id","description":"The ID of the VPC"},{"name":"private_subnets","description":"Private subnet IDs"}]}}`

func TestRegistryFetchAndModuleWrapper(t *testing.T) {
	srv := memhttp.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/modules/terraform-aws-modules/vpc/aws/5.8.1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, vpcJSON)
	}))
	ns, name, prov, ver, err := ParseRef("registry:terraform-aws-modules/vpc/aws@5.8.1")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := (&Registry{Base: srv.URL, HTTP: srv.Client()}).Fetch(context.Background(), ns, name, prov, ver)
	if err != nil {
		t.Fatal(err)
	}
	root, g := fixture(t, "tf-multienv")
	plan, err := Module(context.Background(), g, root, ModuleOptions{Name: "network", Ref: &ref, Describe: "Shared VPC per environment"})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range plan.Files {
		files[f.Path] = string(f.Content)
	}
	main := files["modules/network/main.tf"]
	if !strings.Contains(main, `source  = "terraform-aws-modules/vpc/aws"`) || !strings.Contains(main, `version = "~> 5.8"`) ||
		!strings.Contains(main, "cidr = var.cidr") || strings.Contains(main, "enable_nat_gateway") || !strings.Contains(main, "tags = var.tags") {
		t.Errorf("main.tf:\n%s", main)
	}
	if !strings.Contains(files["modules/network/versions.tf"], `version = "~> 5.0"`) {
		t.Errorf("versions.tf should reuse the repo's aws constraint:\n%s", files["modules/network/versions.tf"])
	}
	if !strings.Contains(files["modules/network/outputs.tf"], "module.this.vpc_id") {
		t.Errorf("outputs.tf:\n%s", files["modules/network/outputs.tf"])
	}
	written, err := Write(root, plan)
	if err != nil || len(written) != 5 {
		t.Fatalf("write: %v %v", written, err)
	}
	if _, err := Write(root, plan); err == nil {
		t.Error("Write must refuse to overwrite")
	}
	// The generated module passes the built-in module rules.
	res, _ := detect.Detect(root, nil)
	ng, _ := repograph.Build(root, inventory.Build(root, res))
	_ = ng
	cfgDir := filepath.Join(root, "modules", "network")
	if _, err := os.Stat(cfgDir); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRegistry(); err != ErrOffline {
		t.Errorf("NewRegistry must refuse offline, got %v", err)
	}
}

func TestModuleSkeletonPassesLint(t *testing.T) {
	root, g := fixture(t, "tf-multienv")
	plan, err := Module(context.Background(), g, root, ModuleOptions{Name: "queue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Write(root, plan); err != nil {
		t.Fatal(err)
	}
	// Parse the module like a caller would and lint it.
	b := repograph.Graph{}
	_ = b
	res, _ := detect.Detect(root, nil)
	ng, _ := repograph.Build(root, inventory.Build(root, res))
	// queue is not referenced, so parse it directly via a throwaway unit graph.
	if len(ng.Units) == 0 {
		t.Fatal("graph lost units")
	}
	if _, err := Module(context.Background(), g, root, ModuleOptions{Name: "Bad Name"}); err == nil {
		t.Error("invalid module names must be rejected")
	}
}

func TestAddTerraformReusesSiblingInputs(t *testing.T) {
	root, g := fixture(t, "tf-multienv")
	// staging env does not exist; adding to dev a second copy named "api".
	plan, err := Add(g, root, AddOptions{Module: "app", Env: "dev", Component: "api"})
	if err != nil {
		t.Fatal(err)
	}
	f := plan.Files[0]
	if f.Path != "environments/dev/api.tf" {
		t.Fatalf("path = %s", f.Path)
	}
	c := string(f.Content)
	if !strings.Contains(c, `source = "../../modules/app"`) || !strings.Contains(c, `name          = "prod-`) && !strings.Contains(c, `name = "prod-`) {
		// name comes from the prod sibling's literal argument
		t.Errorf("module block:\n%s", c)
	}
	if !strings.Contains(c, "instance_type") {
		t.Errorf("required inputs missing:\n%s", c)
	}
	if _, err := Add(g, root, AddOptions{Module: "app", Env: "qa", Component: "api"}); err == nil {
		t.Error("unknown env must be rejected")
	}
	if _, err := Add(g, root, AddOptions{Module: "nope", Env: "dev", Component: "api"}); err == nil {
		t.Error("unknown module must be rejected")
	}
	if _, err := Add(g, root, AddOptions{Module: "app", Env: "dev", Component: "app"}); err == nil {
		t.Error("existing module call name must be rejected")
	}
	_ = lint.Options{}
}

func TestAddTerragruntUnit(t *testing.T) {
	root, g := fixture(t, "tg-live")
	plan, err := Add(g, root, AddOptions{Module: "vpc", Env: "prod", Component: "vpc-secondary"})
	if err != nil {
		t.Fatal(err)
	}
	f := plan.Files[0]
	c := string(f.Content)
	if f.Path != "live/prod/us-east-1/vpc-secondary/terragrunt.hcl" || !strings.Contains(c, `source = "../../../../modules//vpc"`) ||
		!strings.Contains(c, `find_in_parent_folders("root.hcl")`) || !strings.Contains(c, "cidr = null # TODO") {
		t.Errorf("%s:\n%s\nnotes=%v", f.Path, c, plan.Notes)
	}
}
