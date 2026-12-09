package pulumi

import (
	"testing"

	"driftguard/internal/drift"
)

// A representative `pulumi preview --json` digest: one update, one replacement
// (emitted as multiple steps), one no-op, and a resource with a secret input.
const previewFixture = `{
  "steps": [
    {
      "op": "same",
      "urn": "urn:pulumi:dev::proj::pulumi:pulumi:Stack::proj-dev"
    },
    {
      "op": "update",
      "urn": "urn:pulumi:dev::proj::aws:ec2/instance:Instance::web",
      "provider": "urn:pulumi:dev::proj::pulumi:providers:aws::default::abc-123",
      "oldState": {
        "urn": "urn:pulumi:dev::proj::aws:ec2/instance:Instance::web",
        "type": "aws:ec2/instance:Instance",
        "inputs": {"instanceType": "t3.micro", "dbPassword": {"4dabf18193072939515e22adb298388d": "1b47061264138c4ac30d75fd1eb44270", "ciphertext": "xxx"}}
      },
      "newState": {
        "urn": "urn:pulumi:dev::proj::aws:ec2/instance:Instance::web",
        "type": "aws:ec2/instance:Instance",
        "inputs": {"instanceType": "t3.large", "dbPassword": {"4dabf18193072939515e22adb298388d": "1b47061264138c4ac30d75fd1eb44270", "ciphertext": "xxx"}}
      }
    },
    {
      "op": "delete-replaced",
      "urn": "urn:pulumi:dev::proj::aws:ec2/eip:Eip::ip",
      "oldState": {"urn": "urn:pulumi:dev::proj::aws:ec2/eip:Eip::ip", "type": "aws:ec2/eip:Eip", "inputs": {"vpc": true}}
    },
    {
      "op": "create-replacement",
      "urn": "urn:pulumi:dev::proj::aws:ec2/eip:Eip::ip",
      "newState": {"urn": "urn:pulumi:dev::proj::aws:ec2/eip:Eip::ip", "type": "aws:ec2/eip:Eip", "inputs": {"vpc": false}}
    },
    {
      "op": "replace",
      "urn": "urn:pulumi:dev::proj::aws:ec2/eip:Eip::ip"
    }
  ]
}`

func findByName(fs []drift.Finding, name string) (drift.Finding, bool) {
	for _, f := range fs {
		if f.Name == name {
			return f, true
		}
	}
	return drift.Finding{}, false
}

func TestParsePreview(t *testing.T) {
	fs, err := ParsePreview("app", []byte(previewFixture))
	if err != nil {
		t.Fatal(err)
	}
	// same is dropped; web (update) + ip (replace, collapsed) => 2 findings.
	if len(fs) != 2 {
		t.Fatalf("got %d findings, want 2: %+v", len(fs), fs)
	}

	web, ok := findByName(fs, "web")
	if !ok {
		t.Fatal("missing 'web' finding")
	}
	if web.Kind != drift.KindUpdate || web.Severity != drift.SevMedium {
		t.Errorf("web kind/sev = %s/%s", web.Kind, web.Severity)
	}
	if web.Type != "aws:ec2/instance:Instance" {
		t.Errorf("web type = %q", web.Type)
	}
	if web.After["instanceType"] != "t3.large" {
		t.Errorf("web After not captured: %v", web.After)
	}
	// Secret must be masked, not leaked.
	if !web.Sensitive["dbPassword"] {
		t.Error("dbPassword should be marked sensitive")
	}
	if web.After["dbPassword"] == nil || web.After["dbPassword"] == "" {
		t.Error("dbPassword should be masked to a placeholder")
	}
	if s, _ := web.After["dbPassword"].(string); s != "«secret»" {
		t.Errorf("dbPassword not masked: %v", web.After["dbPassword"])
	}

	ip, ok := findByName(fs, "ip")
	if !ok {
		t.Fatal("missing 'ip' finding")
	}
	// The three replace steps must collapse into a single KindReplace finding.
	if ip.Kind != drift.KindReplace || ip.Severity != drift.SevHigh {
		t.Errorf("ip kind/sev = %s/%s, want replaced/high", ip.Kind, ip.Severity)
	}
}

func TestParsePreviewEmpty(t *testing.T) {
	fs, err := ParsePreview("app", []byte(`{"steps":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 0 {
		t.Errorf("expected no findings, got %v", fs)
	}
}

func TestParsePreviewBadJSON(t *testing.T) {
	if _, err := ParsePreview("app", []byte(`{not json`)); err == nil {
		t.Error("expected error on malformed JSON")
	}
}
