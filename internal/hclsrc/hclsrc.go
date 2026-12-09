// Package hclsrc locates and safely edits resource attributes in Terraform
// source. It is the foundation of codify (Phase 3a de-risk gate).
//
// Two capabilities:
//
//   - Provenance analysis (read-only, via hclsyntax): is an attribute written
//     as a literal, or does it reference a variable/local/module/expression?
//     Only literals are safe to overwrite with an observed value — replacing
//     `instance_type = var.size` with a literal would silently break the
//     variable abstraction.
//
//   - Formatting-preserving edits (via hclwrite): set an attribute to a scalar
//     literal. We build tokens by hand (string/number/bool) rather than
//     importing zclconf/go-cty directly, which keeps the dependency allow-list
//     to hashicorp/* only AND naturally limits auto-codify to simple scalars.
//
// Everything else is reported as a suggested patch, never a silent rewrite.
package hclsrc

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

// Provenance describes how an attribute's value is expressed in source.
type Provenance string

const (
	ProvLiteral    Provenance = "literal"    // "x", 20, true, [..literals..]
	ProvReference  Provenance = "reference"  // var.*, local.*, module.*, each.*, count.*, data.*, resource ref
	ProvExpression Provenance = "expression" // function call, arithmetic, interpolation
	ProvAbsent     Provenance = "absent"     // attribute not present in the block
)

// ResourceInfo reports facts about a located resource block.
type ResourceInfo struct {
	Found   bool
	Indexed bool // uses count or for_each => one source block spans many instances
}

// Inspect parses src and returns the provenance of attr in resource
// rType.rName, plus block info.
func Inspect(src []byte, filename, rType, rName, attr string) (Provenance, ResourceInfo, error) {
	f, diags := hclsyntax.ParseConfig(src, filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return ProvAbsent, ResourceInfo{}, fmt.Errorf("parse %s: %s", filename, diags.Error())
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return ProvAbsent, ResourceInfo{}, fmt.Errorf("unexpected body type for %s", filename)
	}
	for _, blk := range body.Blocks {
		if blk.Type != "resource" || len(blk.Labels) != 2 || blk.Labels[0] != rType || blk.Labels[1] != rName {
			continue
		}
		info := ResourceInfo{Found: true}
		if _, hasCount := blk.Body.Attributes["count"]; hasCount {
			info.Indexed = true
		}
		if _, hasFor := blk.Body.Attributes["for_each"]; hasFor {
			info.Indexed = true
		}
		at, ok := blk.Body.Attributes[attr]
		if !ok {
			return ProvAbsent, info, nil
		}
		return classifyExpr(at.Expr), info, nil
	}
	return ProvAbsent, ResourceInfo{Found: false}, nil
}

// ClassifyExpr reports how an expression is written in source and, for a
// simple reference, the referenced name: `var.size` -> (reference, "var.size"),
// `local.tags.env` -> (reference, "local.tags"), `module.vpc.id` ->
// (reference, "module.vpc"). The repo graph uses this to trace where a value
// is really defined (a literal in a resource, a tfvars entry, a module call
// argument, a Terragrunt input).
func ClassifyExpr(e hclsyntax.Expression) (Provenance, string) {
	p := classifyExpr(e)
	if p != ProvReference {
		return p, ""
	}
	st, ok := e.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(st.Traversal) == 0 {
		return p, ""
	}
	root := st.Traversal.RootName()
	switch root {
	case "var", "local", "module", "each", "count", "path", "terraform", "dependency", "include":
		if len(st.Traversal) >= 2 {
			if a, ok := st.Traversal[1].(hcl.TraverseAttr); ok {
				return p, root + "." + a.Name
			}
		}
		return p, root
	case "data":
		if len(st.Traversal) >= 3 {
			t, ok1 := st.Traversal[1].(hcl.TraverseAttr)
			n, ok2 := st.Traversal[2].(hcl.TraverseAttr)
			if ok1 && ok2 {
				return p, "data." + t.Name + "." + n.Name
			}
		}
		return p, "data"
	default:
		// A resource reference: aws_vpc.main.id -> aws_vpc.main
		if len(st.Traversal) >= 2 {
			if a, ok := st.Traversal[1].(hcl.TraverseAttr); ok {
				return p, root + "." + a.Name
			}
		}
		return p, root
	}
}

func classifyExpr(e hclsyntax.Expression) Provenance {
	switch ex := e.(type) {
	case *hclsyntax.LiteralValueExpr:
		return ProvLiteral
	case *hclsyntax.TemplateExpr:
		if ex.IsStringLiteral() {
			return ProvLiteral
		}
		return ProvExpression
	case *hclsyntax.TemplateWrapExpr:
		return classifyExpr(ex.Wrapped)
	case *hclsyntax.TupleConsExpr:
		for _, it := range ex.Exprs {
			if classifyExpr(it) != ProvLiteral {
				return ProvExpression
			}
		}
		return ProvLiteral
	case *hclsyntax.ObjectConsExpr:
		for _, it := range ex.Items {
			if classifyExpr(it.ValueExpr) != ProvLiteral {
				return ProvExpression
			}
		}
		return ProvLiteral
	case *hclsyntax.ScopeTraversalExpr:
		// true / false / null parse as single-name traversals but are literals.
		if len(ex.Traversal) == 1 {
			if root, ok := ex.Traversal[0].(hcl.TraverseRoot); ok {
				switch root.Name {
				case "true", "false", "null":
					return ProvLiteral
				}
			}
		}
		return ProvReference
	case *hclsyntax.RelativeTraversalExpr:
		return ProvReference
	default:
		return ProvExpression
	}
}

// Decision is the outcome of the auto-codifiable predicate.
type Decision struct {
	Codifiable bool
	Reason     string
}

// Evaluate applies the definitive auto-codifiable rule for one attribute:
// codifiable IFF the source expression is a literal AND not sensitive AND not
// unknown/computed AND the resource is not indexed AND the observed value is a
// simple scalar. Anything else is a suggested patch.
func Evaluate(src []byte, filename, rType, rName, attr string, sensitive, unknown bool, value any) (Decision, error) {
	if sensitive {
		return Decision{false, "attribute is sensitive"}, nil
	}
	if unknown {
		return Decision{false, "attribute value is unknown/computed"}, nil
	}
	prov, info, err := Inspect(src, filename, rType, rName, attr)
	if err != nil {
		return Decision{}, err
	}
	if !info.Found {
		return Decision{false, "resource block not found in this file"}, nil
	}
	if info.Indexed {
		return Decision{false, "resource uses count/for_each; per-instance drift is not representable in a single source block"}, nil
	}
	if prov != ProvLiteral {
		return Decision{false, fmt.Sprintf("attribute is a %s, not a literal (refuses to overwrite an abstraction)", prov)}, nil
	}
	if _, ok := literalTokens(value); !ok {
		return Decision{false, "observed value is not a literal scalar or a collection of literal scalars"}, nil
	}
	return Decision{true, "literal, non-sensitive, non-computed value in a non-indexed resource"}, nil
}

// SetResourceAttr sets attr on resource rType.rName to a scalar literal,
// preserving formatting/comments. Returns the new source and whether an edit
// was made (false when the block is missing or the value is not a scalar).
func SetResourceAttr(src []byte, filename, rType, rName, attr string, value any) ([]byte, bool, error) {
	toks, ok := literalTokens(value)
	if !ok {
		return src, false, nil
	}
	f, diags := hclwrite.ParseConfig(src, filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return src, false, fmt.Errorf("parse %s: %s", filename, diags.Error())
	}
	for _, blk := range f.Body().Blocks() {
		labels := blk.Labels()
		if blk.Type() == "resource" && len(labels) == 2 && labels[0] == rType && labels[1] == rName {
			blk.Body().SetAttributeRaw(attr, toks)
			return f.Bytes(), true, nil
		}
	}
	return src, false, nil
}

// literalTokens builds hclwrite tokens for a literal value: a scalar
// (string/bool/number), or a map/slice whose leaves are all literal scalars
// (recursively). Any non-literal leaf (nil, or a type we don't emit) makes the
// WHOLE value return ok=false, so a partially-non-literal collection is never
// half-written. hclwrite normalizes spacing/indentation on output.
func literalTokens(v any) (hclwrite.Tokens, bool) {
	switch t := v.(type) {
	case string:
		return hclwrite.Tokens{
			{Type: hclsyntax.TokenOQuote, Bytes: []byte(`"`)},
			{Type: hclsyntax.TokenQuotedLit, Bytes: []byte(escapeHCLString(t))},
			{Type: hclsyntax.TokenCQuote, Bytes: []byte(`"`)},
		}, true
	case bool:
		return identTokens(strconv.FormatBool(t)), true
	case float64:
		return numberTokens(strconv.FormatFloat(t, 'f', -1, 64)), true
	case int:
		return numberTokens(strconv.Itoa(t)), true
	case int64:
		return numberTokens(strconv.FormatInt(t, 10)), true
	case json.Number:
		return numberTokens(t.String()), true
	case map[string]any:
		return objectTokens(t)
	case []any:
		return tupleTokens(t)
	default:
		return nil, false
	}
}

func tok(t hclsyntax.TokenType, s string) *hclwrite.Token {
	return &hclwrite.Token{Type: t, Bytes: []byte(s)}
}

// objectTokens builds an HCL object literal `{ "k" = v ... }` with keys sorted
// for deterministic output. All values must themselves be literal (else ok=false).
func objectTokens(m map[string]any) (hclwrite.Tokens, bool) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	toks := hclwrite.Tokens{tok(hclsyntax.TokenOBrace, "{"), tok(hclsyntax.TokenNewline, "\n")}
	for _, k := range keys {
		vt, ok := literalTokens(m[k])
		if !ok {
			return nil, false
		}
		toks = append(toks,
			tok(hclsyntax.TokenOQuote, `"`),
			tok(hclsyntax.TokenQuotedLit, escapeHCLString(k)),
			tok(hclsyntax.TokenCQuote, `"`),
			tok(hclsyntax.TokenEqual, "="),
		)
		toks = append(toks, vt...)
		toks = append(toks, tok(hclsyntax.TokenNewline, "\n"))
	}
	toks = append(toks, tok(hclsyntax.TokenCBrace, "}"))
	return toks, true
}

// tupleTokens builds an HCL tuple literal `[v, v, ...]`. All elements must be
// literal (else ok=false).
func tupleTokens(list []any) (hclwrite.Tokens, bool) {
	toks := hclwrite.Tokens{tok(hclsyntax.TokenOBrack, "[")}
	for i, e := range list {
		vt, ok := literalTokens(e)
		if !ok {
			return nil, false
		}
		if i > 0 {
			toks = append(toks, tok(hclsyntax.TokenComma, ","))
		}
		toks = append(toks, vt...)
	}
	toks = append(toks, tok(hclsyntax.TokenCBrack, "]"))
	return toks, true
}

func numberTokens(s string) hclwrite.Tokens {
	return hclwrite.Tokens{{Type: hclsyntax.TokenNumberLit, Bytes: []byte(s)}}
}

func identTokens(s string) hclwrite.Tokens {
	return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: []byte(s)}}
}

// escapeHCLString escapes a Go string for inclusion in an HCL quoted literal,
// including the ${ and %{ template sequences so values are treated literally.
func escapeHCLString(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
		`${`, `$${`,
		`%{`, `%%{`,
	)
	return r.Replace(s)
}
