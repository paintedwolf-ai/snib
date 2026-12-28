package snibtest

import (
	"testing"

	"github.com/paintedwolf-ai/snib"
)

func TestInputSites(t *testing.T) {
	const path = "config/list"
	c := Fixture(t, snib.Layout{}, "", map[string]string{path: "alpha\nbeta\n", "p.go": "package p"})
	for _, tc := range []struct {
		key     string
		outside bool
		want    Outcome
	}{
		{"beta", false, Violates},
		{" ", false, Fails},
		{"beta", true, Fails},
	} {
		res := snib.Evaluate(c, snib.Invariant{
			Name:    "package",
			Claim:   "Packages must be registered to be included in the build.",
			Anchors: []snib.Anchor{snib.GoPath("p.go")},
			Check: func(r *snib.Run) {
				pos := r.GoFile("p.go").Syntax().Name.Pos()
				if tc.outside {
					pos += 1000000
				}
				r.ReportAt(pos, snib.ID{Call: "pkg_name", Finding: "invalid", Key: tc.key}, "invalid package")
			},
		})
		Expect(t, res, tc.want, 1)
		if tc.want == Violates {
			ExpectSite(t, res.Violations, "p.go", 1, 9, snib.ID{Call: "pkg_name", Finding: "invalid", Key: tc.key})
		}
	}
	for _, tc := range []struct {
		site snib.InputSite
		key  string
		want Outcome
	}{
		{snib.InputSite{File: path, Line: 2, Column: 1}, "beta", Violates},
		{snib.InputSite{File: path, Line: 2, Column: 1}, "allowed", Passes},
		{snib.InputSite{File: "missing"}, "whole", Violates},
		{snib.InputSite{File: "/list", Line: 3}, "beta", Fails},
		{snib.InputSite{File: path, Line: -1}, "beta", Fails},
		{snib.InputSite{File: path, Line: 2, Column: -1}, "beta", Fails},
		{snib.InputSite{File: path, Line: 2}, "", Fails},
		{snib.InputSite{File: "../list"}, "beta", Fails},
		{snib.InputSite{File: "./list"}, "beta", Fails},
		{snib.InputSite{}, "beta", Fails},
	} {
		rule := snib.Invariant{
			Name:    "list",
			Claim:   "Every list entry needs a registration so readers can resolve it.",
			Anchors: []snib.Anchor{snib.File(path)},
			Check: func(r *snib.Run) {
				r.ReportInput(tc.site, snib.ID{Call: "list_check", Finding: "invalid", Key: tc.key}, "invalid list")
			},
		}
		if tc.want == Passes {
			rule.Exempt = []snib.Exemption{{Call: "list_check", Finding: "invalid", Key: "allowed", Reason: "registered"}}
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, tc.want, 1)
		if tc.want == Violates {
			ExpectSite(t, res.Violations, tc.site.File, tc.site.Line, tc.site.Column, snib.ID{Call: "list_check", Finding: "invalid", Key: tc.key})
		}
	}
}

func TestSummaryCoverage(t *testing.T) {
	c := Fixture(t, snib.Layout{}, "", map[string]string{"marker": "present"})
	f := snib.Family{Name: "inputs", Invariants: []snib.Invariant{{
		Name: "required", Anchors: []snib.Anchor{snib.File("marker")},
		Claim: "Required inputs must be present for the build.",
		Check: func(r *snib.Run) {
			r.Report(snib.ID{Call: "inputs", Finding: "missing"}, "missing inputs")
			r.ReportInput(snib.InputSite{File: "missing"}, snib.ID{Call: "inputs", Finding: "missing", Key: "required"}, "missing input")
		},
	}}}
	rules, err := index([]snib.Family{f})
	if err != nil {
		t.Fatal(err)
	}
	res := snib.Evaluate(c, Rule(t, f, "required"))
	Expect(t, res, Violates, 2)
	rules.expectSite(t, res.Violations, "", 0, 0, snib.ID{Call: "inputs", Finding: "missing"})
	if len(rules.missing()) != 1 {
		t.Fatal("summary counted")
	}
	rules.expectSite(t, res.Violations, "missing", 0, 0, snib.ID{Call: "inputs", Finding: "missing", Key: "required"})
	if len(rules.missing()) != 0 {
		t.Fatal("missing input did not count")
	}
}

func TestUnresolvedOutcome(t *testing.T) {
	t.Parallel()

	if got := Unresolved.String(); got != "has unresolved references" {
		t.Fatalf("Unresolved.String() = %q, want %q", got, "has unresolved references")
	}

	res := snib.Result{
		Violations: []snib.Finding{{File: "a.go", Line: 1, Key: "k", Message: "v"}},
		Unresolved: []snib.Finding{
			{File: "b.go", Line: 4},
			{File: "b.go", Line: 7},
		},
	}
	Expect(t, res, Unresolved, 2)
	ExpectSite(t, res.Unresolved, "b.go", 4, 0, snib.ID{})
	ExpectSites(t, res.Unresolved, []snib.Finding{
		{File: "b.go", Line: 4},
		{File: "b.go", Line: 7},
	})
}
