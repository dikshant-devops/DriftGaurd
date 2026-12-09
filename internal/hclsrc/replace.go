package hclsrc

import (
	"bytes"
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

// ExprPath addresses one value expression in an HCL file.
//
//	resource attr:     {Block: "resource", Labels: [type, name], Attr: "instance_type"}
//	variable default:  {Block: "variable", Labels: [name], Attr: "default"}
//	module argument:   {Block: "module", Labels: [name], Attr: "size"}
//	local:             {Block: "locals", Attr: "bucket"}            (any locals block)
//	tfvars entry:      {Attr: "size"}                               (top-level attribute)
//	terragrunt input:  {Attr: "inputs", ObjectKey: "cidr"}          (item of an object)
type ExprPath struct {
	Block     string
	Labels    []string
	Attr      string
	ObjectKey string
}

func (p ExprPath) String() string {
	s := p.Attr
	if p.Block != "" {
		s = p.Block
		for _, l := range p.Labels {
			s += fmt.Sprintf(" %q", l)
		}
		s += "." + p.Attr
	}
	if p.ObjectKey != "" {
		s += "[" + p.ObjectKey + "]"
	}
	return s
}

// ReplaceLiteral rewrites the single expression at path to the literal value
// (scalar or collection of scalars), leaving every other byte of the file
// untouched. The existing expression must itself be a literal — this never
// overwrites a reference or expression (an abstraction). If the original file
// was already canonically formatted, the result is re-formatted so it stays
// canonical (fmt -check keeps passing).
func ReplaceLiteral(src []byte, filename string, path ExprPath, value any) ([]byte, error) {
	f, diags := hclsyntax.ParseConfig(src, filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return nil, fmt.Errorf("parse %s: %s", filename, diags.Error())
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("unexpected body type for %s", filename)
	}
	expr, err := locate(body, path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	if p := classifyExpr(expr); p != ProvLiteral {
		return nil, fmt.Errorf("%s: %s is a %s, not a literal; refusing to overwrite an abstraction", filename, path, p)
	}
	toks, ok := literalTokens(value)
	if !ok {
		return nil, fmt.Errorf("value for %s is not a literal scalar or a collection of literal scalars", path)
	}
	r := expr.Range()
	if r.Start.Byte < 0 || r.End.Byte > len(src) || r.Start.Byte >= r.End.Byte {
		return nil, fmt.Errorf("%s: invalid source range for %s", filename, path)
	}
	newText := bytes.TrimSpace(toks.Bytes())
	out := make([]byte, 0, len(src)+len(newText))
	out = append(out, src[:r.Start.Byte]...)
	out = append(out, newText...)
	out = append(out, src[r.End.Byte:]...)

	if _, d := hclsyntax.ParseConfig(out, filename, hcl.Pos{Line: 1, Column: 1}); d.HasErrors() {
		return nil, fmt.Errorf("%s: edit produced invalid HCL: %s", filename, d.Error())
	}
	if bytes.Equal(hclwrite.Format(src), src) {
		out = hclwrite.Format(out)
	}
	return out, nil
}

func locate(body *hclsyntax.Body, p ExprPath) (hclsyntax.Expression, error) {
	if p.Block == "" {
		return attrExpr(body, p)
	}
	var found hclsyntax.Expression
	matches := 0
	for _, blk := range body.Blocks {
		if blk.Type != p.Block || !labelsMatch(blk.Labels, p.Labels) {
			continue
		}
		if e, err := attrExpr(blk.Body, p); err == nil {
			found = e
			matches++
		}
	}
	switch matches {
	case 0:
		return nil, fmt.Errorf("%s not found", p)
	case 1:
		return found, nil
	default:
		return nil, fmt.Errorf("%s is defined %d times; ambiguous", p, matches)
	}
}

func attrExpr(body *hclsyntax.Body, p ExprPath) (hclsyntax.Expression, error) {
	a, ok := body.Attributes[p.Attr]
	if !ok {
		return nil, fmt.Errorf("%s not found", p)
	}
	if p.ObjectKey == "" {
		return a.Expr, nil
	}
	obj, ok := a.Expr.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return nil, fmt.Errorf("%s: %s is not an object literal", p, p.Attr)
	}
	for _, it := range obj.Items {
		key := hcl.ExprAsKeyword(it.KeyExpr)
		if key == "" {
			if v, d := it.KeyExpr.Value(nil); !d.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type().FriendlyName() == "string" {
				key = v.AsString()
			}
		}
		if key == p.ObjectKey {
			return it.ValueExpr, nil
		}
	}
	return nil, fmt.Errorf("%s not found", p)
}

func labelsMatch(have, want []string) bool {
	if len(want) == 0 {
		return true
	}
	if len(have) != len(want) {
		return false
	}
	for i := range want {
		if have[i] != want[i] {
			return false
		}
	}
	return true
}
