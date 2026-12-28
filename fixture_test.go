package snib_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestFixtureDependencies(t *testing.T) {
	const src = "package a\nimport leaks \"go.uber.org/goleak\"\nfunc probe() { leaks.Find() }\n"
	const unaliased = "package a\nimport \"go.uber.org/goleak\"\nfunc probe() { goleak.Find() }\n"
	for _, tc := range []struct {
		name, file string
		source     string
		local      bool
		proxy      bool
		newer      bool
		want       snibtest.Outcome
	}{
		{"missing", "a/use.go", src, false, false, false, snibtest.Fails},
		{"layout proxy", "a/use.go", src, false, true, false, snibtest.Fails},
		{"local module", "a/use.go", src, true, false, false, snibtest.Violates},
		{"test import", "a/use_test.go", src, false, true, false, snibtest.Violates},
		{"package name lookup", "a/use_test.go", unaliased, false, true, false, snibtest.Fails},
		{"newer Go", "a/use.go", src, true, true, true, snibtest.Fails},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layout := rootLayout
			layout.GoRoots = []string{"a"}
			layout.SourceRoots = layout.GoRoots
			layout.GoEnv = []string{"GOMODCACHE=" + t.TempDir()}
			var requests atomic.Int64
			if tc.proxy {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.NotFound(w, r)
				}))
				defer server.Close()
				layout.GoEnv = append(layout.GoEnv, "GOPROXY="+server.URL)
			}
			mod := "module example.com/fixture\n\ngo 1.23.0\n"
			files := map[string]string{"a/a.go": "package a\n", tc.file: tc.source}
			if tc.newer {
				mod = "module example.com/fixture\n\ngo 1.999.0\n"
			}
			if tc.local {
				mod += "require go.uber.org/goleak v1.0.0\nreplace go.uber.org/goleak => ./local\n"
				files["local/go.mod"] = "module go.uber.org/goleak\n\ngo 1.23.0\n"
				files["local/leaks.go"] = "package goleak\nfunc Find() {}\n"
			}
			c := snibtest.Fixture(t, layout, mod, files)
			defer c.Close()
			res := snib.Evaluate(c, snib.Invariant{Name: "find", Claim: "A declared dependency must resolve offline so fixture results cannot depend on the network.", Anchors: []snib.Anchor{snib.File(tc.file)}, Check: func(r *snib.Run) {
				c.Types()
				for _, f := range r.GoFiles(snib.AnyGo, "a") {
					r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
						r.ReportAt(ref.Pos, snib.ID{Call: "deps", Finding: "goleak", Key: f.Site(ref.Pos)}, "found %s", ref.Object)
					}, snib.Identity{Pkg: "go.uber.org/goleak", Name: "Find"})
				}
			}})
			if n := requests.Load(); n != 0 {
				t.Errorf("fixture made %d proxy requests", n)
			}
			snibtest.Expect(t, res, tc.want, 1)
			if tc.want == snibtest.Violates {
				snibtest.ExpectSite(t, res.Violations, tc.file, 3, 22, snib.ID{Call: "deps", Finding: "goleak", Key: tc.file + ":probe"})
				return
			}
			t.Log(res.Err)
			var dep *snib.FixtureImportError
			if tc.newer {
				var exit *exec.ExitError
				if !errors.As(res.Err, &exit) || errors.As(res.Err, &dep) {
					t.Fatalf("expected a toolchain failure, got %v", res.Err)
				}
			} else if !errors.As(res.Err, &dep) || dep.ImportPath != "go.uber.org/goleak" {
				t.Fatalf("expected missing goleak dependency, got %v", res.Err)
			}
		})
	}
}
