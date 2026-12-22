package snib_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/paintedwolf-ai/snib"
	"github.com/paintedwolf-ai/snib/snibtest"
)

func TestFixtureDependencies(t *testing.T) {
	const src = "package a\nimport leaks \"go.uber.org/goleak\"\nfunc probe() { leaks.Find() }\n"
	for _, tc := range []struct {
		name, file string
		local      bool
		proxy      bool
		want       snibtest.Outcome
	}{
		{"missing", "a/use.go", false, false, snibtest.Fails},
		{"layout proxy", "a/use.go", false, true, snibtest.Fails},
		{"local module", "a/use.go", true, false, snibtest.Violates},
		{"test import", "a/use_test.go", false, false, snibtest.Violates},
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
			mod := snibtest.DefaultModule
			files := map[string]string{"a/a.go": "package a\n", tc.file: src}
			if tc.local {
				mod += "require go.uber.org/goleak v1.0.0\nreplace go.uber.org/goleak => ./local\n"
				files["local/go.mod"] = "module go.uber.org/goleak\n\ngo 1.23.0\n"
				files["local/leaks.go"] = "package goleak\nfunc Find() {}\n"
			}
			c := snibtest.Fixture(t, layout, mod, files)
			defer c.Close()
			res := snib.Evaluate(c, snib.Invariant{Name: "find", Anchors: []snib.Anchor{snib.File(tc.file)}, Check: func(r *snib.Run) {
				c.Types()
				for _, f := range r.GoFiles(snib.AnyGo, "a") {
					r.RefsTo(f, f.Syntax(), func(ref snib.Reference) {
						r.ReportKey(f.Site(ref.Pos), ref.Pos, "found %s", ref.Object)
					}, snib.Identity{Pkg: "go.uber.org/goleak", Name: "Find"})
				}
			}})
			if n := requests.Load(); n != 0 {
				t.Errorf("fixture made %d proxy requests", n)
			}
			snibtest.Expect(t, res, tc.want, 1)
			if tc.want == snibtest.Violates {
				snibtest.ExpectSite(t, res.Violations, tc.file, 3, tc.file+":probe")
			} else {
				t.Log(res.Err)
			}
		})
	}
}
