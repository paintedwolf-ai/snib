package snibtest

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/paintedwolf-ai/snib"
)

type ruleID struct{ family, name string }

type coverage map[ruleID]*atomic.Bool

// Run builds the index before starting tests. Only seen changes during a run.
var enrolled coverage

func index(families []snib.Family) (coverage, error) {
	if len(families) == 0 {
		return nil, fmt.Errorf("no families enrolled")
	}
	names := make(map[string]bool)
	rules := make(coverage)
	for _, f := range families {
		if strings.TrimSpace(f.Name) == "" || names[f.Name] || len(f.Invariants) == 0 {
			return nil, fmt.Errorf("empty or duplicate family %q", f.Name)
		}
		names[f.Name] = true
		for _, r := range f.Invariants {
			id := ruleID{f.Name, r.Name}
			if strings.TrimSpace(r.Name) == "" || rules[id] != nil {
				return nil, fmt.Errorf("empty or duplicate rule %q in %q", r.Name, f.Name)
			}
			rules[id] = new(atomic.Bool)
		}
	}
	return rules, nil
}

func (c coverage) missing() []string {
	var gaps []string
	for id, e := range c {
		if !e.Load() {
			gaps = append(gaps, id.family+"/"+id.name)
		}
	}
	sort.Strings(gaps)
	return gaps
}

// Run runs m and fails a full run if any rule in families lacks a demonstrated
// violation. Call os.Exit(snibtest.Run(m, families...)) from TestMain.
func Run(m *testing.M, families ...snib.Family) int {
	rules, err := index(families)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	enrolled = rules
	code := m.Run()
	for _, name := range []string{"test.run", "test.skip", "test.list", "test.fuzz"} {
		if f := flag.Lookup(name); f != nil && f.Value.String() != "" {
			fmt.Fprintln(os.Stderr, "partial run: failing fixture coverage unchecked")
			return code
		}
	}
	if gaps := rules.missing(); len(gaps) != 0 {
		fmt.Fprintln(os.Stderr, "rules without a failing fixture:")
		for _, gap := range gaps {
			fmt.Fprintln(os.Stderr, gap)
		}
		if code == 0 {
			return 1
		}
	}
	return code
}

func (c coverage) record(f snib.Finding) {
	family, name, ok := f.ViolationRule()
	if !ok || f.File == "" || (f.Line == 0 && f.Key == "") {
		return
	}
	if seen := c[ruleID{family, name}]; seen != nil {
		seen.Store(true)
	}
}

// Check runs each rule against the same repository corpus as a family/rule
// subtest. Use Run in TestMain to check failing fixtures separately.
func Check(t *testing.T, corpus *snib.Corpus, families ...snib.Family) {
	t.Helper()
	if _, err := index(families); err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		for _, rule := range family.Invariants {
			t.Run(family.Name+"/"+rule.Name, func(t *testing.T) {
				result := snib.Evaluate(corpus, Rule(t, family, rule.Name))
				if result.Failed() {
					t.Error(result.String())
				}
			})
		}
	}
}
