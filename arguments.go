package snib

import (
	"go/ast"
	"go/token"
	"strings"
)

// UsePolicy states how to handle a value use or a non-constant argument.
// Construct it with ReportUse or AcceptUse.
type UsePolicy struct {
	report bool
	text   string
}

// ReportUse reports a violation at the use with the enclosing site's key.
func ReportUse(message string) UsePolicy { return UsePolicy{report: true, text: message} }

// AcceptUse permits the use for the stated reason.
func AcceptUse(reason string) UsePolicy { return UsePolicy{text: reason} }

func (p UsePolicy) validate(r *Run) {
	if strings.TrimSpace(p.text) == "" {
		r.Fatalf("specify ReportUse with a message or AcceptUse with a reason")
	}
}

func (p UsePolicy) apply(r *Run, f *GoFile, pos token.Pos, call, finding string) {
	if p.report {
		r.ReportAt(pos, ID{Call: call, Finding: finding, Key: f.Site(pos)}, "%s", p.text)
	}
}

// CallsTo visits direct calls to targets. It applies values to every other
// reference, including a function taken as a value. Resolution and target
// validation are those of RefsTo. As with RefCall, in tests and untyped
// files a call through another module's function variable or a conversion
// to its type may reach visit even when values is AcceptUse.
func (r *Run) CallsTo(f *GoFile, node ast.Node, values UsePolicy, visit func(*ast.CallExpr, Identity), targets ...Identity) {
	values.validate(r)
	if visit == nil {
		r.Fatalf("CallsTo requires a call visitor")
	}
	r.RefsTo(f, node, func(ref Reference) {
		if ref.Use == RefCall {
			visit(ref.Node.(*ast.CallExpr), ref.Object)
			return
		}
		values.apply(r, f, ref.Pos, "calls_to", "value_use")
	}, targets...)
}

// StringStatus is the outcome of evaluating a string expression.
type StringStatus uint8

const (
	// StringConstant means the returned string is known, including an empty string.
	StringConstant StringStatus = iota + 1
	// NotConstant means the expression is not a constant string.
	NotConstant
	// StringUnresolved means the run recorded an unresolved site.
	StringUnresolved
)

// Argument returns the expression at a zero-based call argument index.
// An invalid index ends the rule with an error.
func (r *Run) Argument(call *ast.CallExpr, index int) ast.Expr {
	if call == nil {
		r.Fatalf("Argument requires a call")
	}
	if index < 0 || index >= len(call.Args) {
		r.Fatalf("argument index %d out of range for call with %d arguments", index, len(call.Args))
	}
	return call.Args[index]
}

// StringValue resolves a string constant expression. In a file typed up front,
// the type checker's answer is final. In a file typed on demand, syntax is used
// where it proves the value and the type checker answers otherwise. In an
// untyped file, literals, parentheses, string concatenation, and names whose
// declarations all agree on one string value are folded. An expression that
// cannot be a constant string uses the dynamic policy and returns NotConstant.
// An unsettled expression records an unresolved site and returns StringUnresolved.
func (r *Run) StringValue(f *GoFile, expr ast.Expr, dynamic UsePolicy) (string, StringStatus) {
	dynamic.validate(r)
	if f == nil || expr == nil {
		r.Fatalf("StringValue requires a file and expression")
	}
	value, status := r.constantString(f, expr)
	if status == NotConstant {
		dynamic.apply(r, f, expr.Pos(), "string_value", "not_constant")
	}
	return value, status
}
