package snibtest

import (
	"testing"

	"github.com/paintedwolf-ai/snib"
)

func TestInputSites(t *testing.T) {
	const path = "config/list"
	c := Fixture(t, snib.Layout{}, "", map[string]string{path: "alpha\nbeta\n", "p.go": "package p"})
	for _, tc := range []struct {
		key   string
		keyed bool
		want  Outcome
	}{
		{"beta", true, Violates},
		{"", true, Fails},
		{"", false, Violates},
	} {
		res := snib.Evaluate(c, snib.Invariant{
			Name:    "package",
			Claim:   "Packages must be registered to be included in the build.",
			Anchors: []snib.Anchor{snib.GoPath("p.go")},
			Check: func(r *snib.Run) {
				pos := r.GoFile("p.go").Syntax().Name.Pos()
				if tc.keyed {
					r.ReportKey(tc.key, pos, "invalid package")
				} else {
					r.ReportAt(pos, "invalid package")
				}
			},
		})
		Expect(t, res, tc.want, 1)
		if tc.want == Violates {
			ExpectSite(t, res.Violations, "p.go", 1, tc.key)
		}
	}
	for _, tc := range []struct {
		site snib.InputSite
		want Outcome
	}{
		{snib.InputSite{File: path, Line: 2, Key: "beta"}, Violates},
		{snib.InputSite{File: path, Line: 2, Key: "allowed"}, Passes},
		{snib.InputSite{File: "missing", Key: "whole"}, Violates},
		{snib.InputSite{File: "/list", Line: 3, Key: "beta"}, Fails},
		{snib.InputSite{File: path, Line: -1, Key: "beta"}, Fails},
		{snib.InputSite{File: path, Line: 2}, Fails},
		{snib.InputSite{File: "../list", Key: "beta"}, Fails},
		{snib.InputSite{File: "./list", Key: "beta"}, Fails},
		{snib.InputSite{Key: "beta"}, Fails},
	} {
		rule := snib.Invariant{
			Name:    "list",
			Claim:   "Every list entry needs a registration so readers can resolve it.",
			Anchors: []snib.Anchor{snib.File(path)},
			Check: func(r *snib.Run) {
				r.ReportInput(tc.site, "invalid list")
			},
		}
		if tc.want == Passes {
			rule.Exempt = []snib.Exemption{{Key: "allowed", Reason: "registered"}}
		}
		res := snib.Evaluate(c, rule)
		Expect(t, res, tc.want, 1)
		if tc.want == Violates {
			ExpectSite(t, res.Violations, tc.site.File, tc.site.Line, tc.site.Key)
		}
	}
}

func TestSummaryCoverage(t *testing.T) {
	c := Fixture(t, snib.Layout{}, "", map[string]string{"marker": "present"})
	f := snib.Family{Name: "inputs", Invariants: []snib.Invariant{{
		Name: "required", Anchors: []snib.Anchor{snib.File("marker")},
		Claim: "Required inputs must be present for the build.",
		Check: func(r *snib.Run) {
			r.Report("missing inputs")
			r.ReportInput(snib.InputSite{File: "missing", Key: "required"}, "missing input")
		},
	}}}
	rules, err := index([]snib.Family{f})
	if err != nil {
		t.Fatal(err)
	}
	res := snib.Evaluate(c, Rule(t, f, "required"))
	Expect(t, res, Violates, 2)
	rules.expectSite(t, res.Violations, "", 0, "")
	if len(rules.missing()) != 1 {
		t.Fatal("summary counted")
	}
	rules.expectSite(t, res.Violations, "missing", 0, "required")
	if len(rules.missing()) != 0 {
		t.Fatal("missing input did not count")
	}
}
