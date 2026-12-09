package review

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/detect"
	"driftguard/internal/inventory"
	"driftguard/internal/llm"
	"driftguard/internal/repograph"
)

type stub struct{ reply, prompt string }

func (s *stub) Name() string { return "stub" }
func (s *stub) Suggest(context.Context, llm.Request) (llm.Suggestion, error) {
	return llm.Suggestion{}, errors.New("unused")
}
func (s *stub) Complete(_ context.Context, r llm.Request) (string, error) {
	s.prompt = r.Prompt
	return s.reply, nil
}

func repo(t *testing.T, files map[string]string) (string, *repograph.Graph) {
	t.Helper()
	root := t.TempDir()
	for p, b := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, _ := detect.Detect(root, nil)
	g, _ := repograph.Build(root, inventory.Build(root, res))
	return root, g
}

const unit = `terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 5.0" }
  }
  backend "s3" {}
}
`

func TestDeterministicReview(t *testing.T) {
	root, g := repo(t, map[string]string{
		"envs/dev/app/main.tf":             unit + `module "vpc" {` + "\n" + `  source  = "terraform-aws-modules/vpc/aws"` + "\n" + `  version = "5.1.0"` + "\n}\n" + `resource "aws_s3_bucket" "logs" {` + "\n  bucket = \"a\"\n  acl = \"private\"\n}\n",
		"envs/stage/app/main.tf":           unit + `module "vpc" {` + "\n" + `  source  = "terraform-aws-modules/vpc/aws"` + "\n" + `  version = "5.8.0"` + "\n}\n" + `resource "aws_s3_bucket" "logs" {` + "\n  bucket = \"b\"\n  acl = \"private\"\n}\n",
		"envs/prod/app/main.tf":            unit + `resource "aws_s3_bucket" "logs" {` + "\n  bucket = \"c\"\n  acl = \"private\"\n}\n",
		"envs/dev/extra/main.tf":           unit,
		"envs/dev/app/.terraform.lock.hcl": "# lock\n",
	})
	rep := Run(context.Background(), g, root, g.Units, Options{})
	rules := map[string]int{}
	for _, it := range rep.Items {
		rules[it.Rule]++
	}
	for id, want := range map[string]int{"RV001": 1, "RV002": 1, "RV003": 1, "RV005": 1} {
		if rules[id] != want {
			t.Errorf("%s: got %d want %d (%v)", id, rules[id], want, rules)
		}
	}
	if rules["RV004"] != 2 {
		t.Errorf("RV004 (missing lock file) should fire for stage and prod app units only: %v", rules)
	}
	if rep.Score <= 0 || rep.Score >= 100 {
		t.Errorf("score = %d", rep.Score)
	}
	var b bytes.Buffer
	RenderText(&b, rep)
	out := b.String()
	if !strings.Contains(out, "Should fix") || !strings.Contains(out, "why:") || !strings.Contains(out, "fix:") || !strings.Contains(out, "score") {
		t.Errorf("text report:\n%s", out)
	}
}

func TestModelAdviceIsSummaryOnly(t *testing.T) {
	root, g := repo(t, map[string]string{"envs/dev/app/main.tf": unit + "variable \"db_password\" {\n  type = string\n  default = \"hunter2\"\n}\n"})
	m := &stub{reply: `{"advice":["Split state per environment.","Add a drift schedule in CI."]}`}
	rep := Run(context.Background(), g, root, g.Units, Options{Client: &llm.Client{P: m, Budget: &llm.Budget{Limit: 8000}}})
	if len(rep.ModelAdvice) != 2 {
		t.Fatalf("advice = %v notes=%v", rep.ModelAdvice, rep.Notes)
	}
	if strings.Contains(m.prompt, "hunter2") || strings.Contains(m.prompt, "resource \"") || len(m.prompt) > 4000 {
		t.Errorf("model must get a compact summary, never source/values:\n%s", m.prompt)
	}
}
