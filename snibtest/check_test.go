package snibtest

import (
	"slices"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

func TestCheck(t *testing.T) {
	c := Fixture(t, snib.Layout{}, "", map[string]string{"p.go": "package example"})
	var visited []string
	makeRule := func(name string) snib.Invariant {
		rule := forbid(name)
		check := rule.Check
		rule.Check = func(r *snib.Run) {
			if r.Corpus != c {
				t.Fatal("rule ran on a different corpus")
			}
			visited = append(visited, name)
			check(r)
		}
		return rule
	}
	Check(t, c,
		snib.Family{Name: "first", Invariants: []snib.Invariant{makeRule("a"), makeRule("b")}},
		snib.Family{Name: "second", Invariants: []snib.Invariant{makeRule("a")}},
	)
	if want := []string{"a", "b", "a"}; !slices.Equal(visited, want) {
		t.Fatalf("visited %v, want %v", visited, want)
	}
}
