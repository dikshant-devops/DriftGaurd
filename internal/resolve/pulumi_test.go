package resolve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/drift"
)

func pulumiUnit(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func pulumiUpdate() drift.Finding {
	return drift.Finding{
		Unit: ".", Address: "urn:...::web", Type: "aws:ec2/instance:Instance", Name: "web",
		Kind:   drift.KindUpdate,
		Before: map[string]any{"instanceType": "t3.large"}, // live (preview --refresh OldState)
		After:  map[string]any{"instanceType": "t3.micro"}, // program (NewState)
	}
}

func TestPulumiCodifyUnambiguousLiteral(t *testing.T) {
	dir := pulumiUnit(t, map[string]string{
		"Pulumi.yaml": "name: proj\nruntime: nodejs\n",
		"index.ts":    "const web = new aws.ec2.Instance(\"web\", { instanceType: \"t3.micro\" });\n",
	})
	rs := ResolveUnit("pulumi", dir, []drift.Finding{pulumiUpdate()})
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("expected codified, got %+v", rs)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "index.ts"))
	if !strings.Contains(string(data), `instanceType: "t3.large"`) {
		t.Errorf("literal not updated:\n%s", data)
	}
	// Pulumi.yaml must never be edited as program logic.
	pcfg, _ := os.ReadFile(filepath.Join(dir, "Pulumi.yaml"))
	if strings.Contains(string(pcfg), "t3.large") {
		t.Error("Pulumi.yaml should not be edited")
	}
}

func TestPulumiAmbiguousBecomesSuggestion(t *testing.T) {
	// The literal appears on two lines mentioning the property -> refuse to guess.
	dir := pulumiUnit(t, map[string]string{
		"Pulumi.yaml": "name: proj\nruntime: nodejs\n",
		"index.ts": "const a = new aws.ec2.Instance(\"a\", { instanceType: \"t3.micro\" });\n" +
			"const b = new aws.ec2.Instance(\"b\", { instanceType: \"t3.micro\" });\n",
	})
	rs := ResolveUnit("pulumi", dir, []drift.Finding{pulumiUpdate()})
	if rs[0].Action != ActionSuggestedPatch {
		t.Fatalf("ambiguous literal should be a suggestion, got %s", rs[0].Action)
	}
	// Nothing should have been rewritten.
	data, _ := os.ReadFile(filepath.Join(dir, "index.ts"))
	if strings.Contains(string(data), "t3.large") {
		t.Errorf("ambiguous case must not edit:\n%s", data)
	}
}

func TestPulumiNonScalarBecomesSuggestion(t *testing.T) {
	dir := pulumiUnit(t, map[string]string{
		"Pulumi.yaml": "name: proj\nruntime: nodejs\n",
		"index.ts":    "const web = new aws.ec2.Instance(\"web\", { tags: {} });\n",
	})
	f := drift.Finding{
		Unit: ".", Address: "urn:...::web", Type: "aws:ec2/instance:Instance", Name: "web",
		Kind:   drift.KindUpdate,
		Before: map[string]any{"tags": map[string]any{"env": "prod"}},
		After:  map[string]any{"tags": map[string]any{}},
	}
	rs := ResolveUnit("pulumi", dir, []drift.Finding{f})
	if rs[0].Action != ActionSuggestedPatch {
		t.Errorf("non-scalar should be a suggestion, got %s", rs[0].Action)
	}
}

func TestPulumiReplaceNeedsHuman(t *testing.T) {
	dir := pulumiUnit(t, map[string]string{"Pulumi.yaml": "name: proj\nruntime: nodejs\n"})
	f := drift.Finding{Unit: ".", Address: "urn:...::db", Type: "aws:rds/instance:Instance", Name: "db", Kind: drift.KindReplace}
	rs := ResolveUnit("pulumi", dir, []drift.Finding{f})
	if rs[0].Action != ActionNeedsHuman {
		t.Errorf("replace should be needs-human, got %s", rs[0].Action)
	}
}
