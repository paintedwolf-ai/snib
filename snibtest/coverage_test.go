package snibtest

import (
	"testing"

	"github.com/paintedwolf-ai/snib"
)

func forbid(name string) snib.Invariant {
	return snib.Invariant{
		Name:    name,
		Anchors: []snib.Anchor{snib.GoPath("p.go")},
		Check: func(r *snib.Run) {
			f, _ := r.Go().File("p.go")
			if f.Syntax().Name.Name == "bad" {
				r.ReportKey(name, f.Syntax().Name.Pos(), "forbidden package")
			}
		},
	}
}

var packages = snib.Family{Name: "packages", Invariants: []snib.Invariant{
	forbid("z"), forbid("m"), forbid("a"),
}}

func TestPackageNames(t *testing.T) {
	for _, rule := range packages.Invariants {
		t.Run(rule.Name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				want Outcome
			}{{"good", Passes}, {"bad", Violates}} {
				c := Fixture(t, snib.Layout{}, "", map[string]string{"p.go": "package " + tc.name})
				res := snib.Evaluate(c, Rule(t, packages, rule.Name))
				Expect(t, res, tc.want, 1)
				if tc.want == Violates {
					ExpectSite(t, res.Violations, "p.go", 1, rule.Name)
				}
			}
		})
	}
}
