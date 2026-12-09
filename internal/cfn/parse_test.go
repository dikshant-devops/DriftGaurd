package cfn

import (
	"os"
	"path/filepath"
	"testing"

	"driftguard/internal/drift"
)

const driftsFixture = `{
  "StackResourceDrifts": [
    {
      "LogicalResourceId": "WebServer",
      "ResourceType": "AWS::EC2::Instance",
      "StackResourceDriftStatus": "MODIFIED",
      "PropertyDifferences": [
        {"PropertyPath": "/InstanceType", "ExpectedValue": "t3.micro", "ActualValue": "t3.large", "DifferenceType": "NOT_EQUAL"}
      ]
    },
    {
      "LogicalResourceId": "Bucket",
      "ResourceType": "AWS::S3::Bucket",
      "StackResourceDriftStatus": "DELETED",
      "PropertyDifferences": []
    },
    {
      "LogicalResourceId": "Role",
      "ResourceType": "AWS::IAM::Role",
      "StackResourceDriftStatus": "IN_SYNC",
      "PropertyDifferences": []
    }
  ]
}`

func TestParseDrifts(t *testing.T) {
	fs, err := ParseDrifts("stack", []byte(driftsFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 2 {
		t.Fatalf("got %d findings, want 2 (IN_SYNC dropped): %+v", len(fs), fs)
	}

	var web, bucket *drift.Finding
	for i := range fs {
		switch fs[i].Name {
		case "WebServer":
			web = &fs[i]
		case "Bucket":
			bucket = &fs[i]
		}
	}
	if web == nil || bucket == nil {
		t.Fatalf("expected WebServer and Bucket findings, got %+v", fs)
	}
	if web.Kind != drift.KindUpdate || web.Severity != drift.SevMedium {
		t.Errorf("WebServer kind/sev = %s/%s", web.Kind, web.Severity)
	}
	if !web.IsDrift {
		t.Error("CloudFormation drift should be marked out-of-band (IsDrift=true)")
	}
	if web.After["/InstanceType"] != "t3.large" || web.Before["/InstanceType"] != "t3.micro" {
		t.Errorf("WebServer before/after not captured: before=%v after=%v", web.Before, web.After)
	}
	if bucket.Kind != drift.KindDeletedInCloud || bucket.Severity != drift.SevHigh {
		t.Errorf("Bucket kind/sev = %s/%s, want deleted-in-cloud/high", bucket.Kind, bucket.Severity)
	}
}

func TestParseDriftsBadJSON(t *testing.T) {
	if _, err := ParseDrifts("s", []byte("{bad")); err == nil {
		t.Error("expected error on malformed JSON")
	}
}

func TestResolveStackMarkerAndFallback(t *testing.T) {
	// Marker wins.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "template.yaml"),
		[]byte("# driftguard:stack=prod-network\nAWSTemplateFormatVersion: '2010-09-09'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveStack(dir); got != "prod-network" {
		t.Errorf("ResolveStack marker = %q, want prod-network", got)
	}

	// Fallback to directory base name.
	base := filepath.Join(t.TempDir(), "my-stack")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "template.yaml"),
		[]byte("AWSTemplateFormatVersion: '2010-09-09'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveStack(base); got != "my-stack" {
		t.Errorf("ResolveStack fallback = %q, want my-stack", got)
	}
}
