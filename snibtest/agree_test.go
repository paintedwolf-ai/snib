package snibtest

import (
	"go/ast"
	"go/token"
	"strings"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

var enums = snib.Family{Name: "agreement", Invariants: []snib.Invariant{{
	Name:    "enum",
	Claim:   "Go and TypeScript expose the same values so each side can read the other.",
	Anchors: []snib.Anchor{snib.GoPath("values.go"), snib.File("values.ts")},
	Check: func(r *snib.Run) {
		f := r.GoFile("values.go")
		left := snib.Side{Name: "Go", Items: []snib.Item{snib.GoItem("alpha", f.Syntax().Decls[0].Pos())}}
		right := snib.Side{Name: "TypeScript", Items: []snib.Item{snib.InputItem(snib.InputSite{
			File: "values.ts", Line: 2, Key: strings.TrimSpace(r.Text("values.ts")),
		})}}
		r.ExactCoverage("enum_cov", left, right)
	},
}}}

func TestEnumAgreement(t *testing.T) {
	for _, tc := range []struct {
		member string
		want   Outcome
	}{{"alpha", Passes}, {"beta", Violates}} {
		c := Fixture(t, snib.Layout{}, "", map[string]string{
			"values.go": "package values\nconst Alpha = \"alpha\"",
			"values.ts": "\n" + tc.member,
		})
		rule := Rule(t, enums, "enum")
		res := snib.Evaluate(c, rule)
		Expect(t, res, tc.want, 2)
		if tc.want == Violates {
			ExpectSites(t, res.Violations, []snib.Finding{
				{Call: "enum_cov", Name: "only_in_declared", File: "values.go", Line: 2, Column: 1, Key: "alpha"},
				{Call: "enum_cov", Name: "only_in_registered", File: "values.ts", Line: 2, Column: 0, Key: "beta"},
			})
			rule.Exempt = []snib.Exemption{{Call: "enum_cov", Finding: "only_in_declared", Key: "alpha", Reason: "migration"}}
			res = snib.Evaluate(c, rule)
			Expect(t, res, Violates, 1)
			ExpectSite(t, res.Violations, "values.ts", 2, 0, snib.ID{Call: "enum_cov", Finding: "only_in_registered", Key: "beta"})
		}
	}
}

func TestStrategyAgreement(t *testing.T) {
	for _, tc := range []struct {
		documented bool
		want       Outcome
	}{{true, Passes}, {false, Violates}} {
		entries := "Native: \"built in\","
		if tc.documented {
			entries += "Manual: \"user selected\","
		}
		c := Fixture(t, snib.Layout{}, "", map[string]string{
			"strategies.go": "package choices\nconst Native = \"native\"\nconst Manual = \"manual\"\nvar rationale = map[string]string{" + entries + "}",
		})
		rule := snib.Invariant{
			Name: "strategies", Claim: "Documentation lists each supported strategy so users can discover every option.", Anchors: []snib.Anchor{snib.GoPath("strategies.go")},
			Check: func(r *snib.Run) {
				decls := r.GoFile("strategies.go").Syntax().Decls
				native := snib.GoItem("native", decls[0].Pos())
				manual := snib.GoItem("manual", decls[1].Pos())
				var documented []snib.Item
				value := decls[2].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0]
				for _, pair := range value.(*ast.CompositeLit).Elts {
					key := pair.(*ast.KeyValueExpr).Key
					name, _ := r.StringValue(r.GoFile("strategies.go"), key, snib.ReportUse("strategy must be constant"))
					documented = append(documented, snib.GoItem(name, key.Pos()))
				}
				r.ExactCoverage("strat_cov", snib.Side{Name: "declared", Items: []snib.Item{native, manual}},
					snib.Side{Name: "documented", Items: documented})
			},
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, tc.want, 1)
		if tc.want == Violates {
			ExpectSite(t, res.Violations, "strategies.go", 3, 1, snib.ID{Call: "strat_cov", Finding: "only_in_declared", Key: "manual"})
		}
	}
}

func TestAgreementInputs(t *testing.T) {
	c := Fixture(t, snib.Layout{}, "", map[string]string{"entries": "alpha"})
	item := snib.InputItem(snib.InputSite{File: "entries", Line: 1, Key: "alpha"})
	empty := snib.Side{Name: "declared"}
	allowed := snib.Side{Name: "declared", AllowEmptyReason: "optional feature"}
	got := snib.Side{Name: "registered", Items: []snib.Item{item}}
	for _, tc := range []struct {
		left, right snib.Side
		want        Outcome
		finding     string
	}{
		{empty, snib.Side{Name: "registered"}, Fails, ""},
		{allowed, snib.Side{Name: "registered", AllowEmptyReason: "optional feature"}, Passes, ""},
		{empty, got, Fails, ""},
		{got, empty, Fails, ""},
		{allowed, got, Violates, "only_in_registered"},
		{got, allowed, Violates, "only_in_declared"},
		{snib.Side{Name: "declared", AllowEmptyReason: " "}, got, Fails, ""},
		{got, got, Fails, ""},
		{snib.Side{Items: got.Items}, got, Fails, ""},
		{snib.Side{Name: "declared", Items: []snib.Item{item, item}}, got, Violates, "duplicate_in_declared"},
		{snib.Side{Name: "declared", Items: []snib.Item{{}}}, got, Fails, ""},
		{snib.Side{Name: "declared", Items: []snib.Item{snib.GoItem("alpha", token.NoPos)}}, got, Fails, ""},
		{snib.Side{Name: "declared", Items: []snib.Item{snib.InputItem(snib.InputSite{File: "../x", Key: "alpha"})}}, got, Fails, ""},
	} {
		res := snib.Evaluate(c, snib.Invariant{
			Name: "agreement", Claim: "Registration matches declarations so no entry goes unused.", Anchors: []snib.Anchor{snib.File("entries")},
			Check: func(r *snib.Run) { r.ExactCoverage("cov", tc.left, tc.right) },
		})
		Expect(t, res, tc.want, 1)
		if tc.want == Violates {
			ExpectSite(t, res.Violations, "entries", 1, 0, snib.ID{Call: "cov", Finding: tc.finding, Key: "alpha"})
		}
	}
}
