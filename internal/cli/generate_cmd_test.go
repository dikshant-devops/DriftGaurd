package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateModuleAndAddEndToEnd(t *testing.T) {
	root := copyFixture(t, "tg-live")
	out, errOut := captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runGenerate(context.Background(), []string{"module", "queue", "--path", root, "--describe", "SQS queue for jobs"}); err != nil {
		t.Fatalf("generate module: %v\n%s\n%s", err, out.String(), errOut.String())
	}
	if _, err := os.Stat(filepath.Join(root, "modules", "queue", "variables.tf")); err != nil {
		t.Fatalf("module not created: %v", err)
	}
	if !strings.Contains(out.String(), "Passed the lint gate") {
		t.Errorf("output:\n%s", out.String())
	}
	out.Reset()
	if err := runGenerate(context.Background(), []string{"add", "vpc", "--env", "prod", "--component", "edge-vpc", "--path", root, "--dry-run"}); err != nil {
		t.Fatalf("generate add --dry-run: %v", err)
	}
	if !strings.Contains(out.String(), "live/prod/us-east-1/edge-vpc/terragrunt.hcl") {
		t.Errorf("dry-run output:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "live", "prod", "us-east-1", "edge-vpc")); err == nil {
		t.Error("dry-run must not write")
	}
	if err := runGenerate(context.Background(), []string{"module", "queue", "--path", root}); err == nil {
		t.Error("existing module must not be overwritten")
	}
	if err := runGenerate(context.Background(), []string{"module", "x", "--path", root, "--from", "registry:terraform-aws-modules/vpc/aws"}); err == nil {
		t.Error("registry access must be refused offline")
	}
}
