package snib_test

import (
	"go/ast"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

// TestProbeShapes documents the five identity resolution shapes from the probe.
// Each subtest asserts the expected behavior once unified identity resolution
// and reference tracking are in place.
func TestProbeShapes(t *testing.T) {
	t.Parallel()

	yamlPkg := "package yaml\n\nfunc Load() {}\n"

	for name, tc := range map[string]struct {
		files      map[string]string
		want       snibtest.Outcome
		violations int
	}{
		"direct qualified call": {
			files: map[string]string{
				"internal/a/real.go": "package a\n\nimport \"os\"\n\nfunc real() { os.Exit(1) }\n",
			},
			want:       snibtest.Violates,
			violations: 1,
		},
		"shadowed import qualifier": {
			files: map[string]string{
				"internal/a/shadow.go": "package a\n\nimport \"os\"\n\nvar _ = os.Args\n\ntype fake struct{}\n\nfunc (fake) Exit(int) {}\n\nfunc shadow() { os := fake{}; os.Exit(1) }\n",
			},
			want: snibtest.Passes,
		},
		"dot-imported call": {
			files: map[string]string{
				"internal/a/dot.go": "package a\n\nimport . \"os\"\n\nfunc dot() { Exit(1) }\n",
			},
			want:       snibtest.Violates,
			violations: 1,
		},
		"versioned import path": {
			files: map[string]string{
				"internal/yaml.v3/y.go": yamlPkg,
				"internal/a/ver.go":     "package a\n\nimport \"example.com/fixture/internal/yaml.v3\"\n\nfunc ver() { yaml.Load() }\n",
			},
			want:       snibtest.Violates,
			violations: 1,
		},
		"function value": {
			files: map[string]string{
				"internal/a/val.go": "package a\n\nimport \"os\"\n\nfunc val() { f := os.Exit; f(1) }\n",
			},
			want:       snibtest.Violates,
			violations: 1,
		},
	} {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			corpus := snibtest.Fixture(t, rootLayout, "", tc.files)
			defer corpus.Close()

			rule := snib.Invariant{
				Name:    "probe-forbidden-call",
				Anchors: []snib.Anchor{snib.Package("internal/a")},
				Check: func(r *snib.Run) {
					for _, f := range r.GoFiles(snib.Production, "internal/a") {
						f.Calls(f.Syntax(), func(call *ast.CallExpr, pkg, name string) {
							if (pkg == "os" && name == "Exit") || (pkg == "example.com/fixture/internal/yaml.v3" && name == "Load") {
								r.ReportAt(call.Pos(), "forbidden call %s.%s", pkg, name)
							}
						})
					}
				},
			}
			snibtest.Expect(t, snib.Evaluate(corpus, rule), tc.want, tc.violations)
		})
	}
}
