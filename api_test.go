package snib_test

import (
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Import the compiled API without the extra declarations in export_test.go.
func TestPublicTypes(t *testing.T) {
	cmd := exec.Command("go", "list", "-p", "4", "-deps", "-export", "-f", "{{.ImportPath}}={{.Export}}", ".", "./snibtest")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list export data: %v\n%s", err, output)
	}
	archives := map[string]string{}
	for _, line := range strings.Split(string(output), "\n") {
		path, file, ok := strings.Cut(line, "=")
		if ok {
			archives[path] = file
		}
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) { return os.Open(archives[path]) })
	const root = "github.com/paintedwolf-ai/snib"
	for _, path := range []string{root, root + "/snibtest"} {
		pkg, err := imp.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range pkg.Scope().Names() {
			obj := pkg.Scope().Lookup(name)
			if !obj.Exported() {
				continue
			}
			checkPublic(t, path+"."+name, obj.Type(), map[types.Type]bool{})
		}
	}
}

func checkPublic(t *testing.T, at string, typ types.Type, seen map[types.Type]bool) {
	if seen[typ] {
		return
	}
	seen[typ] = true
	check := func(typ types.Type) { checkPublic(t, at, typ, seen) }
	member := func(obj types.Object) {
		if obj.Exported() {
			checkPublic(t, at+"."+obj.Name(), obj.Type(), seen)
		}
	}
	params := func(list *types.TypeParamList) {
		for i := 0; i < list.Len(); i++ {
			check(list.At(i).Constraint())
		}
	}
	switch x := typ.(type) {
	case *types.Named:
		obj := x.Obj()
		if !obj.Exported() && obj.Pkg() != nil {
			t.Errorf("%s exposes %s", at, obj)
			return
		}
		for i := 0; i < x.TypeArgs().Len(); i++ {
			check(x.TypeArgs().At(i))
		}
		if obj.Pkg() == nil || obj.Pkg().Path() != "github.com/paintedwolf-ai/snib" && obj.Pkg().Path() != "github.com/paintedwolf-ai/snib/snibtest" {
			return
		}
		params(x.TypeParams())
		check(x.Underlying())
		for i := 0; i < x.NumMethods(); i++ {
			member(x.Method(i))
		}
	case *types.Alias:
		check(types.Unalias(x))
	case *types.Pointer:
		check(x.Elem())
	case *types.Slice:
		check(x.Elem())
	case *types.Array:
		check(x.Elem())
	case *types.Chan:
		check(x.Elem())
	case *types.Map:
		check(x.Key())
		check(x.Elem())
	case *types.Struct:
		for i := 0; i < x.NumFields(); i++ {
			member(x.Field(i))
		}
	case *types.Signature:
		params(x.TypeParams())
		check(x.Params())
		check(x.Results())
	case *types.Tuple:
		for i := 0; i < x.Len(); i++ {
			check(x.At(i).Type())
		}
	case *types.Interface:
		for i := 0; i < x.NumMethods(); i++ {
			member(x.Method(i))
		}
		for i := 0; i < x.NumEmbeddeds(); i++ {
			check(x.EmbeddedType(i))
		}
	case *types.Union:
		for i := 0; i < x.Len(); i++ {
			check(x.Term(i).Type())
		}
	}
}
