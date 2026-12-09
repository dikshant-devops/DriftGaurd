package hclsrc

import (
	"strings"
	"testing"
)

const sampleTF = `
resource "aws_instance" "web" {
  # keep this comment
  instance_type = "t3.micro"
  ami           = data.aws_ami.ubuntu.id
  monitoring    = true
  name          = "${var.env}-web"
  tags = {
    Team = "platform"
  }
}

resource "aws_autoscaling_group" "fleet" {
  count         = 3
  instance_type = "t3.micro"
}
`

func TestProvenance(t *testing.T) {
	cases := []struct {
		attr string
		want Provenance
	}{
		{"instance_type", ProvLiteral},
		{"ami", ProvReference},
		{"monitoring", ProvLiteral}, // bool
		{"name", ProvExpression},    // interpolation
		{"tags", ProvLiteral},       // object of literals
		{"missing", ProvAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.attr, func(t *testing.T) {
			got, info, err := Inspect([]byte(sampleTF), "main.tf", "aws_instance", "web", tc.attr)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Found {
				t.Fatal("resource block not found")
			}
			if got != tc.want {
				t.Errorf("provenance(%s) = %s, want %s", tc.attr, got, tc.want)
			}
		})
	}
}

func TestIndexedResourceDetected(t *testing.T) {
	_, info, err := Inspect([]byte(sampleTF), "main.tf", "aws_autoscaling_group", "fleet", "instance_type")
	if err != nil {
		t.Fatal(err)
	}
	if !info.Indexed {
		t.Error("expected Indexed=true for a resource with count")
	}
}

func TestSetResourceAttrRoundTrip(t *testing.T) {
	out, changed, err := SetResourceAttr([]byte(sampleTF), "main.tf", "aws_instance", "web", "instance_type", "t3.large")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected an edit")
	}
	s := string(out)
	if !strings.Contains(s, `instance_type = "t3.large"`) {
		t.Errorf("edit not applied:\n%s", s)
	}
	// Formatting & comments preserved; other attributes untouched.
	if !strings.Contains(s, "# keep this comment") {
		t.Error("comment lost")
	}
	if !strings.Contains(s, "ami           = data.aws_ami.ubuntu.id") {
		t.Error("unrelated attribute altered")
	}
	// Re-inspect: value is still a literal and now equals what we set.
	prov, _, err := Inspect(out, "main.tf", "aws_instance", "web", "instance_type")
	if err != nil || prov != ProvLiteral {
		t.Errorf("re-inspect prov=%s err=%v", prov, err)
	}
}

func TestSetResourceAttrScalarTypes(t *testing.T) {
	base := "resource \"x\" \"y\" {\n  a = 1\n}\n"
	// bool
	out, _, _ := SetResourceAttr([]byte(base), "main.tf", "x", "y", "a", true)
	if !strings.Contains(string(out), "a = true") {
		t.Errorf("bool: %s", out)
	}
	// number
	out, _, _ = SetResourceAttr([]byte(base), "main.tf", "x", "y", "a", float64(42))
	if !strings.Contains(string(out), "a = 42") {
		t.Errorf("number: %s", out)
	}
	// map of literal scalars => now codified as an HCL object
	out, changed, _ := SetResourceAttr([]byte(base), "main.tf", "x", "y", "a", map[string]any{"k": "v"})
	if !changed || !strings.Contains(string(out), `"k"`) || !strings.Contains(string(out), `"v"`) {
		t.Errorf("literal map should be codified: changed=%v\n%s", changed, out)
	}
	// a non-emittable value (nil) => no edit
	if _, changed, _ := SetResourceAttr([]byte(base), "main.tf", "x", "y", "a", nil); changed {
		t.Error("nil value should not be auto-edited")
	}
}

func TestStringEscaping(t *testing.T) {
	base := "resource \"x\" \"y\" {\n  a = \"old\"\n}\n"
	// A value containing a template sequence must be escaped so it stays literal.
	out, changed, err := SetResourceAttr([]byte(base), "main.tf", "x", "y", "a", "pre${danger}post")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	// Re-parse must succeed and keep it a literal (not an interpolation).
	prov, _, err := Inspect(out, "main.tf", "x", "y", "a")
	if err != nil {
		t.Fatalf("re-parse failed, escaping broke syntax: %v\n%s", err, out)
	}
	if prov != ProvLiteral {
		t.Errorf("escaped value should remain literal, got %s:\n%s", prov, out)
	}
}

func TestCodifyMapLiteral(t *testing.T) {
	src := []byte("resource \"aws_s3_bucket\" \"b\" {\n  tags = {\n    Name = \"old\"\n  }\n}\n")
	value := map[string]any{"Name": "new", "Env": "prod"}

	dec, err := Evaluate(src, "main.tf", "aws_s3_bucket", "b", "tags", false, false, value)
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Codifiable {
		t.Fatalf("a literal map should be codifiable: %s", dec.Reason)
	}
	out, changed, err := SetResourceAttr(src, "main.tf", "aws_s3_bucket", "b", "tags", value)
	if err != nil || !changed {
		t.Fatalf("set failed: changed=%v err=%v", changed, err)
	}
	// Round-trip: still parses and remains a literal object.
	prov, info, err := Inspect(out, "main.tf", "aws_s3_bucket", "b", "tags")
	if err != nil || !info.Found || prov != ProvLiteral {
		t.Fatalf("codified map didn't round-trip: prov=%s found=%v err=%v\n%s", prov, info.Found, err, out)
	}
	for _, want := range []string{`"Name"`, `"new"`, `"Env"`, `"prod"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("codified map missing %s:\n%s", want, out)
		}
	}
}

func TestCodifyListLiteral(t *testing.T) {
	src := []byte("resource \"aws_x\" \"y\" {\n  zones = [\"a\"]\n}\n")
	out, changed, err := SetResourceAttr(src, "main.tf", "aws_x", "y", "zones", []any{"a", "b", "c"})
	if err != nil || !changed {
		t.Fatalf("set list failed: changed=%v err=%v", changed, err)
	}
	if _, info, err := Inspect(out, "main.tf", "aws_x", "y", "zones"); err != nil || !info.Found {
		t.Fatalf("codified list didn't parse: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"b"`) || !strings.Contains(string(out), `"c"`) {
		t.Errorf("list not codified:\n%s", out)
	}
}

func TestReferencedMapNotCodifiable(t *testing.T) {
	src := []byte("resource \"aws_s3_bucket\" \"b\" {\n  tags = var.tags\n}\n")
	dec, err := Evaluate(src, "main.tf", "aws_s3_bucket", "b", "tags", false, false, map[string]any{"Name": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if dec.Codifiable {
		t.Error("a `var.tags` reference must not be codifiable")
	}
}

func TestCollectionWithNonScalarLeafRejected(t *testing.T) {
	if _, ok := literalTokens(map[string]any{"a": "1", "b": nil}); ok {
		t.Error("a map with a nil leaf should be rejected")
	}
	if _, ok := literalTokens([]any{"ok", nil}); ok {
		t.Error("a list with a nil element should be rejected")
	}
}

func TestEvaluatePredicate(t *testing.T) {
	src := []byte(sampleTF)
	cases := []struct {
		name               string
		rType, rName, atr  string
		sensitive, unknown bool
		value              any
		want               bool
	}{
		{"literal scalar", "aws_instance", "web", "instance_type", false, false, "t3.large", true},
		{"sensitive", "aws_instance", "web", "instance_type", true, false, "t3.large", false},
		{"unknown", "aws_instance", "web", "instance_type", false, true, "t3.large", false},
		{"reference", "aws_instance", "web", "ami", false, false, "ami-123", false},
		{"expression", "aws_instance", "web", "name", false, false, "prod-web", false},
		{"indexed", "aws_autoscaling_group", "fleet", "instance_type", false, false, "t3.large", false},
		{"missing block", "aws_instance", "nope", "instance_type", false, false, "t3.large", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := Evaluate(src, "main.tf", tc.rType, tc.rName, tc.atr, tc.sensitive, tc.unknown, tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if d.Codifiable != tc.want {
				t.Errorf("Codifiable = %v (%s), want %v", d.Codifiable, d.Reason, tc.want)
			}
		})
	}
}
