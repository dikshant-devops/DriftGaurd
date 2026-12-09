package hclsrc

import (
	"strings"
	"testing"
)

func TestReplaceLiteralTargets(t *testing.T) {
	cases := []struct {
		name, src string
		path      ExprPath
		value     any
		want      string
	}{
		{"tfvars", "size = \"t3.micro\"\nregion = \"us-east-1\"\n", ExprPath{Attr: "size"}, "t3.large",
			"size = \"t3.large\"\nregion = \"us-east-1\"\n"},
		{"local", "locals {\n  bucket = \"a\"\n  other  = \"b\"\n}\n", ExprPath{Block: "locals", Attr: "bucket"}, "prod-logs",
			"locals {\n  bucket = \"prod-logs\"\n  other  = \"b\"\n}\n"},
		{"module arg", "module \"app\" {\n  source = \"../m\"\n  size   = \"t3.micro\"\n}\n", ExprPath{Block: "module", Labels: []string{"app"}, Attr: "size"}, "m5.large",
			"module \"app\" {\n  source = \"../m\"\n  size   = \"m5.large\"\n}\n"},
		{"variable default", "variable \"n\" {\n  type    = number\n  default = 2\n}\n", ExprPath{Block: "variable", Labels: []string{"n"}, Attr: "default"}, float64(3),
			"variable \"n\" {\n  type    = number\n  default = 3\n}\n"},
		{"terragrunt input", "inputs = {\n  cidr = \"10.0.0.0/16\"\n  name = \"x\"\n}\n", ExprPath{Attr: "inputs", ObjectKey: "cidr"}, "10.1.0.0/16",
			"inputs = {\n  cidr = \"10.1.0.0/16\"\n  name = \"x\"\n}\n"},
		{"bool", "resource \"aws_vpc\" \"v\" {\n  enable_dns = true\n}\n", ExprPath{Block: "resource", Labels: []string{"aws_vpc", "v"}, Attr: "enable_dns"}, false,
			"resource \"aws_vpc\" \"v\" {\n  enable_dns = false\n}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := ReplaceLiteral([]byte(c.src), "f.tf", c.path, c.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", out, c.want)
			}
		})
	}
}

func TestReplaceLiteralRefusals(t *testing.T) {
	if _, err := ReplaceLiteral([]byte("x = var.y\n"), "f.tfvars", ExprPath{Attr: "x"}, "z"); err == nil || !strings.Contains(err.Error(), "abstraction") {
		t.Errorf("must refuse to overwrite a reference: %v", err)
	}
	if _, err := ReplaceLiteral([]byte("x = \"a\"\n"), "f.tfvars", ExprPath{Attr: "missing"}, "z"); err == nil {
		t.Error("missing path must error")
	}
	two := "locals {\n  a = 1\n}\nlocals {\n  a = 2\n}\n"
	if _, err := ReplaceLiteral([]byte(two), "f.tf", ExprPath{Block: "locals", Attr: "a"}, float64(3)); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("duplicate definitions must be ambiguous: %v", err)
	}
	if _, err := ReplaceLiteral([]byte("x = \"a\"\n"), "f.tfvars", ExprPath{Attr: "x"}, func() {}); err == nil {
		t.Error("non-literal value must error")
	}
}
