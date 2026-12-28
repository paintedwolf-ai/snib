package snib_test

import (
	"go/ast"
	"slices"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestArgumentRules(t *testing.T) {
	t.Parallel()
	const source = `package probe
import (
	"os"
	"example.com/fixture/keys"
)
const key = "PATH"
func check(runtime string) {
	os.Getenv("PATH")
	os.Getenv(key)
	os.Getenv(keys.Search)
	os.Getenv("PA" + "TH")
	os.Getenv(("PATH"))
	os.Getenv(
		runtime)
	g := os.Getenv
	g("PATH")
	h := os.Getenv
	h("HOME")
	os.Getenv("HOME")
}
`
	for _, name := range []string{"direct.go", "direct_test.go", "syntax.go", "other.go"} {
		t.Run(name, func(t *testing.T) {
			file := "probe/" + name
			files := map[string]string{
				"keys/keys.go":  "package keys\nconst Search = \"PATH\"\n",
				"probe/base.go": "package probe\n",
				file:            source,
			}
			if name == "other.go" {
				files[file] = "//go:build otherplatform\n\npackage probe\nimport \"os\"\nfunc check(){ const key = \"PATH\"; os.Getenv(key) }\n"
			}
			layout := rootLayout
			if name == "syntax.go" {
				layout.ExcludeTypeCheck = []string{"probe"}
			}
			corpus := snibtest.Fixture(t, layout, "", files)
			defer corpus.Close()
			for _, strict := range []bool{false, true} {
				t.Run(map[bool]string{false: "path", true: "registered"}[strict], func(t *testing.T) {
					type answer struct {
						key    string
						status snib.StringStatus
					}
					var got []answer
					rule := snib.Invariant{Name: "keys", Claim: "Environment reads must use approved keys so configuration stays explicit.", Anchors: []snib.Anchor{snib.Package("probe")}, Check: func(r *snib.Run) {
						for _, f := range r.GoFiles(snib.AnyGo, "probe") {
							values := snib.AcceptUse("Only direct reads name a key here")
							dynamic := snib.AcceptUse("Dynamic keys are selected by the caller")
							if strict {
								values = snib.ReportUse("read the key directly")
								dynamic = snib.ReportUse("use a constant key")
							}
							r.CallsTo(f, f.Syntax(), values, func(c *ast.CallExpr, id snib.Identity) {
								key, status := r.StringValue(f, r.Argument(c, 0), dynamic)
								got = append(got, answer{key, status})
								if status == snib.StringConstant && (key == "PATH" || strict && key != "HOME") {
									r.ReportAt(c.Pos(), snib.ID{Call: "env", Finding: "forbidden_key", Key: f.Site(c.Pos())}, "forbidden key")
								}
							}, snib.Identity{Pkg: "os", Name: "Getenv"})
						}
					}}
					res := snib.Evaluate(corpus, rule)
					if name == "other.go" {
						if !slices.Equal(got, []answer{{"", snib.StringUnresolved}}) {
							t.Fatal(got)
						}
						snibtest.Expect(t, res, snibtest.Unresolved, 1)
						snibtest.ExpectSite(t, res.Unresolved, file, 5, 45, snib.ID{})
						if len(res.Violations) != 0 {
							t.Fatal(res)
						}
						return
					}
					path := answer{"PATH", snib.StringConstant}
					want := []answer{path, path, path, path, path, {"", snib.NotConstant}, {"HOME", snib.StringConstant}}
					if !slices.Equal(got, want) {
						t.Fatalf("argument answers %v, want %v", got, want)
					}
					sites := []snib.Finding{
						{Call: "env", Name: "forbidden_key", File: file, Line: 8, Column: 2, Key: file + ":check"},
						{Call: "env", Name: "forbidden_key", File: file, Line: 9, Column: 2, Key: file + ":check"},
						{Call: "env", Name: "forbidden_key", File: file, Line: 10, Column: 2, Key: file + ":check"},
						{Call: "env", Name: "forbidden_key", File: file, Line: 11, Column: 2, Key: file + ":check"},
						{Call: "env", Name: "forbidden_key", File: file, Line: 12, Column: 2, Key: file + ":check"},
					}
					if strict {
						sites = []snib.Finding{
							{Call: "calls_to", Name: "value_use", File: file, Line: 15, Column: 10, Key: file + ":check"},
							{Call: "calls_to", Name: "value_use", File: file, Line: 17, Column: 10, Key: file + ":check"},
							{Call: "env", Name: "forbidden_key", File: file, Line: 8, Column: 2, Key: file + ":check"},
							{Call: "env", Name: "forbidden_key", File: file, Line: 9, Column: 2, Key: file + ":check"},
							{Call: "env", Name: "forbidden_key", File: file, Line: 10, Column: 2, Key: file + ":check"},
							{Call: "env", Name: "forbidden_key", File: file, Line: 11, Column: 2, Key: file + ":check"},
							{Call: "env", Name: "forbidden_key", File: file, Line: 12, Column: 2, Key: file + ":check"},
							{Call: "string_value", Name: "not_constant", File: file, Line: 14, Column: 3, Key: file + ":check"},
						}
					}
					snibtest.Expect(t, res, snibtest.Violates, len(sites))
					snibtest.ExpectSites(t, res.Violations, sites)
				})
			}
		})
	}
}

func TestUsePolicy(t *testing.T) {
	t.Parallel()
	const file = "probe/key.go"
	corpus := snibtest.Fixture(t, rootLayout, "", map[string]string{file: "package probe\nimport \"os\"\nfunc check(){ os.Getenv(\"HOME\") }\n"})
	defer corpus.Close()
	accept := snib.AcceptUse("only direct constants are restricted")
	report := snib.ReportUse("must be a direct constant")
	for _, index := range []int{-1, 1} {
		res := snib.Evaluate(corpus, snib.Invariant{Name: "index", Claim: "Environment reads must use approved keys so configuration stays explicit.", Anchors: []snib.Anchor{snib.File(file)}, Check: func(r *snib.Run) {
			for _, f := range r.GoFiles(snib.AnyGo, "probe") {
				r.CallsTo(f, f.Syntax(), report, func(c *ast.CallExpr, _ snib.Identity) {
					r.Argument(c, index)
				}, snib.Identity{Pkg: "os", Name: "Getenv"})
			}
		}})
		snibtest.Expect(t, res, snibtest.Fails, 0)
	}
	for _, tc := range []struct {
		name            string
		values, dynamic snib.UsePolicy
		want            snibtest.Outcome
	}{
		{"accept", accept, accept, snibtest.Passes},
		{"report", report, report, snibtest.Passes},
		{"no value policy", snib.UsePolicy{}, report, snibtest.Fails},
		{"no dynamic policy", accept, snib.UsePolicy{}, snibtest.Fails},
		{"blank reason", snib.AcceptUse(" "), accept, snibtest.Fails},
		{"blank message", accept, snib.ReportUse(""), snibtest.Fails},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := snib.Evaluate(corpus, snib.Invariant{Name: "policy", Claim: "Environment reads must use approved keys so configuration stays explicit.", Anchors: []snib.Anchor{snib.File(file)}, Check: func(r *snib.Run) {
				for _, f := range r.GoFiles(snib.AnyGo, "probe") {
					r.CallsTo(f, f.Syntax(), tc.values, func(c *ast.CallExpr, _ snib.Identity) {
						r.StringValue(f, r.Argument(c, 0), tc.dynamic)
					}, snib.Identity{Pkg: "os", Name: "Getenv"})
				}
			}})
			snibtest.Expect(t, res, tc.want, 0)
		})
	}
}
