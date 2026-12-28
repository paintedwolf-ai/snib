package snibtest

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

func forbid(name string) snib.Invariant {
	return snib.Invariant{
		Name:    name,
		Claim:   "The named package is forbidden to keep imports within the boundary.",
		Anchors: []snib.Anchor{snib.GoPath("p.go")},
		Check: func(r *snib.Run) {
			f := r.GoFile("p.go")
			if f.Syntax().Name.Name == "bad" {
				r.ReportAt(f.Syntax().Name.Pos(), snib.ID{Call: "pkg_check", Finding: "forbidden", Key: name}, "forbidden package")
			}
		},
	}
}

var packages = snib.Family{Name: "packages", Invariants: []snib.Invariant{
	forbid("z"), forbid("m"), forbid("a"),
}}

func TestMain(m *testing.M) {
	os.Exit(Run(m, packages, enums, collections))
}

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
					ExpectSites(t, res.Violations, []snib.Finding{{Call: "pkg_check", Name: "forbidden", File: "p.go", Line: 1, Column: 9, Key: rule.Name}})
				}
			}
		})
	}
}

func TestCoverage(t *testing.T) {
	other := snib.Family{Name: "other", Invariants: []snib.Invariant{forbid("m")}}
	rules, err := index([]snib.Family{packages, other})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) {
		t.Helper()
		if got := rules.missing(); !slices.Equal(got, want) {
			t.Fatalf("missing %v, want %v", got, want)
		}
	}
	good := Fixture(t, snib.Layout{}, "", map[string]string{"p.go": "package good"})
	bad := Fixture(t, snib.Layout{}, "", map[string]string{"p.go": "package bad"})
	rule := Rule(t, packages, "m")
	Expect(t, snib.Evaluate(good, rule), Passes, 0)
	res := snib.Evaluate(bad, Bare(rule))
	Expect(t, res, Violates, 1)
	if res.Family != packages.Name || res.Rule != "m" {
		t.Fatalf("unexpected rule %s/%s", res.Family, res.Rule)
	}
	again := snib.Evaluate(bad, Bare(rule))
	if !reflect.DeepEqual(res.Violations, again.Violations) {
		t.Fatalf("repeated evaluation changed findings: %+v vs %+v", res.Violations, again.Violations)
	}
	changed := res.Violations[0]
	changed.Key = "z"
	rules.expectSite(t, []snib.Finding{changed}, "p.go", 1, 9, snib.ID{Call: "pkg_check", Finding: "forbidden", Key: "z"})
	unbound := snib.Evaluate(bad, forbid("m"))
	rules.expectSite(t, unbound.Violations, "p.go", 1, 9, snib.ID{Call: "pkg_check", Finding: "forbidden", Key: "m"})
	check("other/m", "packages/a", "packages/m", "packages/z")
	for _, tc := range []struct {
		family snib.Family
		name   string
	}{{other, "m"}, {packages, "z"}, {packages, "a"}} {
		r := snib.Evaluate(bad, Rule(t, tc.family, tc.name))
		rules.expectSite(t, r.Violations, "p.go", 1, 9, snib.ID{Call: "pkg_check", Finding: "forbidden", Key: tc.name})
	}
	check("packages/m")
	rules.expectSite(t, res.Violations, "p.go", 1, 9, snib.ID{Call: "pkg_check", Finding: "forbidden", Key: "m"})
	check()
}

func TestExternalTargetCoverage(t *testing.T) {
	c := Fixture(t, snib.Layout{}, "", map[string]string{
		"p.go": "package p\nimport \"os\"\nfunc f(){os.Exit(1)}",
	})
	for _, target := range []string{"Exitt", "Exit"} {
		family := snib.Family{Name: "calls", Invariants: []snib.Invariant{{
			Name: "no-exit", Anchors: []snib.Anchor{snib.GoPath("p.go")},
			Claim: "Libraries cannot exit the process because callers control shutdown.",
			Check: func(r *snib.Run) {
				f := r.GoFile("p.go")
				r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
					r.ReportAt(ref.Pos, snib.ID{Call: "no_exit", Finding: "exit", Key: "exit"}, "forbidden exit")
				}, snib.Identity{Pkg: "os", Name: target})
			},
		}}}
		rules, err := index([]snib.Family{family})
		if err != nil {
			t.Fatal(err)
		}
		res := snib.Evaluate(c, Rule(t, family, "no-exit"))
		if target == "Exitt" {
			Expect(t, res, Passes, 0)
			if !slices.Equal(rules.missing(), []string{"calls/no-exit"}) {
				t.Fatalf("missing %v", rules.missing())
			}
		} else {
			Expect(t, res, Violates, 1)
			rules.expectSite(t, res.Violations, "p.go", 3, 13, snib.ID{Call: "no_exit", Finding: "exit", Key: "exit"})
			if len(rules.missing()) != 0 {
				t.Fatalf("missing %v", rules.missing())
			}
		}
	}
}

func TestInvalidEnrollment(t *testing.T) {
	for _, families := range [][]snib.Family{
		nil,
		{{Name: "empty"}},
		{{Invariants: packages.Invariants}},
		{packages, packages},
		{{Name: "f", Invariants: []snib.Invariant{forbid("")}}},
		{{Name: "f", Invariants: []snib.Invariant{forbid("x"), forbid("x")}}},
	} {
		if _, err := index(families); err == nil {
			t.Errorf("accepted invalid enrollment %v", families)
		}
	}
}

func BenchmarkFamilyCoverage(b *testing.B) {
	var families []snib.Family
	for i := 0; i < 11; i++ {
		f := snib.Family{Name: fmt.Sprint(i)}
		for j := i; j < 323; j += 11 {
			f.Invariants = append(f.Invariants, forbid(fmt.Sprint(j)))
		}
		families = append(families, f)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rules, err := index(families)
		if err != nil {
			b.Fatal(err)
		}
		for _, f := range families {
			for _, r := range f.Invariants {
				rules[ruleID{f.Name, r.Name}].Store(true)
			}
		}
		if len(rules.missing()) != 0 {
			b.Fatal("missing evidence")
		}
	}
}
