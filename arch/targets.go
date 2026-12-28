package arch

import (
	"errors"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"sort"
	"strings"

	"github.com/paintedwolf-ai/snib"
)

type allowedKinds uint8

const (
	kindRefTarget    allowedKinds = iota + 1 // func, method, var, const
	kindFuncOrMethod                         // func, method (including interface methods)
	kindFuncDecl                             // func or concrete method with an *ast.FuncDecl
	kindNamedType                            // named type (Recv == "")
)

func (k allowedKinds) accepts(ok snib.ObjectKind) bool {
	switch k {
	case kindRefTarget:
		return ok == snib.ObjFunc || ok == snib.ObjMethod || ok == snib.ObjVar || ok == snib.ObjConst
	case kindFuncOrMethod, kindFuncDecl:
		return ok == snib.ObjFunc || ok == snib.ObjMethod
	case kindNamedType:
		return ok == snib.ObjType
	default:
		return false
	}
}

func validateIdentitySyntax(r *snib.Run, context string, id snib.Identity) {
	if id.Name == "" || id.Name == "_" || !token.IsIdentifier(id.Name) || token.IsKeyword(id.Name) {
		r.Fatalf("%s: target %v has invalid Name %q (must be a non-blank plain Go identifier)", context, id, id.Name)
	}
	if id.Recv != "" && (id.Recv == "_" || !token.IsIdentifier(id.Recv) || token.IsKeyword(id.Recv)) {
		r.Fatalf("%s: target %v has invalid Recv %q (must be a non-blank plain Go identifier)", context, id, id.Recv)
	}
	if id.Pkg == "" && id.Recv == "" {
		r.Fatalf("%s: target %v has neither Pkg nor Recv (builtins have no identity)", context, id)
	}
	if id.Pkg == "" && id.Recv != "" && (id.Recv != "error" || id.Name != "Error") {
		r.Fatalf("%s: target %v has Recv without Pkg (only (error).Error has no package)", context, id)
	}
	if id.Recv == "" && id.Name == "init" {
		r.Fatalf("%s: target %v names a package-level init function (init has no identity)", context, id)
	}
}

type lookupStatus uint8

const (
	lookupAbsent    lookupStatus = iota // package or symbol does not exist in this context
	lookupValid                         // declared with allowed kind
	lookupWrongKind                     // declared in this context, but incompatible kind (e.g. var instead of func)
	lookupPromoted                      // promoted method from an embedded type
	lookupUnknown                       // cannot determine declaration identity
)

type targetLookup struct {
	status    lookupStatus
	kind      snib.ObjectKind
	declaring snib.Identity
	named     *types.Named
}

func lookupTargetInProgram(g *snib.GoCorpus, prog *snib.Program, id snib.Identity, allowed allowedKinds) targetLookup {
	if id.Pkg == "" && id.Recv == "error" && id.Name == "Error" {
		if allowed == kindRefTarget || allowed == kindFuncOrMethod {
			return targetLookup{status: lookupValid, kind: snib.ObjMethod}
		}
		return targetLookup{status: lookupWrongKind}
	}

	var pkg *types.Package
	tp, inProg := prog.Packages[id.Pkg]
	if inProg {
		pkg = tp.Types
	} else if _, inMain := pkgPathToDir(g.Module, id.Pkg); inMain {
		return targetLookup{status: lookupAbsent}
	} else {
		var err error
		pkg, err = prog.ImportPackage(id.Pkg)
		if err != nil {
			if errors.Is(err, snib.ErrPackageAbsent) {
				return targetLookup{status: lookupAbsent}
			}
			return targetLookup{status: lookupUnknown}
		}
		if pkg == nil {
			return targetLookup{status: lookupUnknown}
		}
	}

	if id.Recv == "" {
		obj := pkg.Scope().Lookup(id.Name)
		if obj == nil {
			return targetLookup{status: lookupAbsent}
		}
		var kind snib.ObjectKind
		var named *types.Named
		switch o := obj.(type) {
		case *types.Func:
			kind = snib.ObjFunc
		case *types.Var:
			kind = snib.ObjVar
		case *types.Const:
			kind = snib.ObjConst
		case *types.TypeName:
			kind = snib.ObjType
			if n, ok := types.Unalias(o.Type()).(*types.Named); ok {
				named = n
			}
		default:
			return targetLookup{status: lookupWrongKind}
		}
		if !allowed.accepts(kind) {
			return targetLookup{status: lookupWrongKind}
		}
		if allowed == kindNamedType && named == nil {
			return targetLookup{status: lookupWrongKind}
		}
		if allowed == kindFuncDecl {
			if tp == nil {
				return targetLookup{status: lookupWrongKind}
			}
			if _, decl := findFuncDecl(tp, id); decl == nil {
				return targetLookup{status: lookupWrongKind}
			}
		}
		return targetLookup{status: lookupValid, kind: kind, named: named}
	}

	if allowed == kindNamedType {
		return targetLookup{status: lookupWrongKind}
	}
	recvObj := pkg.Scope().Lookup(id.Recv)
	if recvObj == nil {
		return targetLookup{status: lookupAbsent}
	}
	tn, ok := recvObj.(*types.TypeName)
	if !ok {
		return targetLookup{status: lookupWrongKind}
	}
	obj, index, _ := types.LookupFieldOrMethod(tn.Type(), true, pkg, id.Name)
	if obj == nil {
		if index != nil {
			return targetLookup{status: lookupUnknown}
		}
		return targetLookup{status: lookupAbsent}
	}
	fn, ok := obj.(*types.Func)
	if !ok {
		return targetLookup{status: lookupWrongKind}
	}
	if isIface, origins, unnamedCount := interfaceMethodOrigins(tn.Type(), index, id.Name); isIface {
		if len(origins) > 1 || (len(origins) == 1 && unnamedCount > 0) {
			return targetLookup{status: lookupUnknown}
		}
	}
	actual, kind, ok := snib.IdentityOf(fn)
	if !ok {
		return targetLookup{status: lookupUnknown}
	}
	if actual != id {
		return targetLookup{status: lookupPromoted, declaring: actual}
	}
	if !allowed.accepts(kind) {
		return targetLookup{status: lookupWrongKind}
	}
	if allowed == kindFuncDecl {
		if tp == nil {
			return targetLookup{status: lookupWrongKind}
		}
		if _, decl := findFuncDecl(tp, id); decl == nil {
			return targetLookup{status: lookupWrongKind}
		}
	}
	return targetLookup{status: lookupValid, kind: kind}
}

// validateTarget inspects EVERY build context before accepting id.
// A genuinely absent platform-specific declaration is accepted when valid in
// at least one other context, but a promoted, wrong-kind, or indeterminate
// declaration in ANY context fails validation regardless of context order.
func validateTarget(r *snib.Run, progs []*snib.Program, id snib.Identity, allowed allowedKinds) bool {
	g := r.Go()
	validCount := 0
	var conflict snib.TargetReason
	var declaring snib.Identity
	for _, prog := range progs {
		res := lookupTargetInProgram(g, prog, id, allowed)
		switch res.status {
		case lookupValid:
			validCount++
		case lookupAbsent:
			// Absent in this context; allowed if valid in at least one other context.
		case lookupPromoted:
			conflict = snib.TargetPromoted
			declaring = res.declaring
		case lookupUnknown:
			if conflict != snib.TargetPromoted {
				conflict = snib.TargetUnknown
			}
		case lookupWrongKind:
			if conflict == "" {
				conflict = snib.TargetUndeclared
			}
		}
	}
	if conflict != "" {
		r.RecordTargetFailure(snib.TargetFailure{
			Target:    id,
			Reason:    conflict,
			Declaring: declaring,
		})
		return false
	}
	if validCount == 0 {
		r.RecordTargetFailure(snib.TargetFailure{
			Target: id,
			Reason: snib.TargetUndeclared,
		})
		return false
	}
	return true
}

// resolveNamedTargetInProgram resolves typ as a package-scope named type in
// prog after resolving any type alias, returning its canonical snib.Identity.
func resolveNamedTargetInProgram(g *snib.GoCorpus, prog *snib.Program, typ snib.Identity) (snib.Identity, bool) {
	res := lookupTargetInProgram(g, prog, typ, kindNamedType)
	if res.status != lookupValid || res.named == nil || res.named.Obj() == nil {
		return snib.Identity{}, false
	}
	id, kind, ok := snib.IdentityOf(res.named.Obj())
	if !ok || kind != snib.ObjType {
		return snib.Identity{}, false
	}
	return id, true
}

// validateNamedTarget verifies typ across ALL build contexts: valid in at least
// one context and never wrong-kind or indeterminate in any context.
func validateNamedTarget(r *snib.Run, progs []*snib.Program, typ snib.Identity) bool {
	return validateTarget(r, progs, typ, kindNamedType)
}

// checkUnexamined verifies build-context coverage for every non-test Go file in
// scopeDirs, records Result.Unexamined, fails closed on unlisted unexamined
// files, and marks stale Layout.Unexamined entries.
func checkUnexamined(r *snib.Run, callID string, progs []*snib.Program, scopeDirs []string) {
	g := r.Go()

	// Validate Layout.Unexamined entries.
	declared := map[string]bool{}
	var declaredOrder []string
	for _, u := range r.Corpus.Unexamined() {
		rawFile := strings.TrimSpace(u.File)
		if rawFile == "" {
			r.Fatalf("Layout.Unexamined entry has empty file path")
		}
		if strings.TrimSpace(u.Reason) == "" {
			r.Fatalf("Layout.Unexamined entry %q requires a non-blank reason", u.File)
		}
		rel := strings.TrimPrefix(path.Clean(rawFile), "./")
		if declared[rel] {
			r.Fatalf("Layout.Unexamined lists %q twice", rel)
		}
		declared[rel] = true
		declaredOrder = append(declaredOrder, rel)
	}

	// Build set of files compiled in at least one build context.
	compiled := map[string]bool{}
	for _, prog := range progs {
		for _, tp := range prog.Packages {
			for _, f := range tp.Files {
				compiled[f.Rel] = true
			}
		}
	}

	// Index all non-test files on disk in the corpus.
	existing := map[string]bool{}
	for _, f := range g.Files() {
		if !f.IsTest {
			existing[f.Rel] = true
		}
	}

	// Check for stale Layout.Unexamined entries (compiled by some context or missing).
	for _, rel := range declaredOrder {
		if compiled[rel] || !existing[rel] {
			r.RecordStaleExemption(snib.ID{
				Call:    callID,
				Finding: "unexamined",
				Key:     rel,
			})
		}
	}

	// Check every non-test file in scopeDirs.
	dirSet := make(map[string]bool, len(scopeDirs))
	for _, d := range scopeDirs {
		dirSet[d] = true
	}
	var unlisted []string
	for _, f := range g.Files() {
		if f.IsTest || !dirSet[f.Dir] {
			continue
		}
		if !compiled[f.Rel] {
			r.RecordUnexamined(f.Rel)
			if !declared[f.Rel] {
				unlisted = append(unlisted, f.Rel)
			}
		}
	}
	if len(unlisted) > 0 {
		sort.Strings(unlisted)
		r.Fatalf("unexamined files in scope (add a build context or list in Layout.Unexamined): %s", strings.Join(unlisted, ", "))
	}
}

type dedupFinding struct {
	pos     token.Pos
	finding string
	key     string
	msg     string
}

type findingCollector struct {
	seen  map[dedupKey]bool
	items []dedupFinding
}

type dedupKey struct {
	finding string
	pos     token.Pos
	key     string
}

func (c *findingCollector) add(pos token.Pos, finding, key, msg string) {
	if c.seen == nil {
		c.seen = map[dedupKey]bool{}
	}
	k := dedupKey{finding: finding, pos: pos, key: key}
	if c.seen[k] {
		return
	}
	c.seen[k] = true
	c.items = append(c.items, dedupFinding{pos: pos, finding: finding, key: key, msg: msg})
}

func (c *findingCollector) emit(r *snib.Run, callID string) {
	for _, item := range c.items {
		r.ReportCheckAt(item.pos, snib.ID{Call: callID, Finding: item.finding, Key: item.key}, "%s", item.msg)
	}
}

func interfaceMethodOrigins(recv types.Type, index []int, methodName string) (isIface bool, origins []snib.Identity, unnamedCount int) {
	t := recv
	for i := 0; i < len(index)-1; i++ {
		t = types.Unalias(t)
		if ptr, ok := t.(*types.Pointer); ok {
			t = ptr.Elem()
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok || index[i] < 0 || index[i] >= st.NumFields() {
			return false, nil, 0
		}
		t = st.Field(index[i]).Type()
	}
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false, nil, 0
	}
	seenIface := map[*types.Interface]bool{}
	seenID := map[snib.Identity]bool{}
	var walk func(*types.Interface)
	walk = func(cur *types.Interface) {
		if cur == nil || seenIface[cur] {
			return
		}
		seenIface[cur] = true
		for i := 0; i < cur.NumExplicitMethods(); i++ {
			m := cur.ExplicitMethod(i)
			if m.Name() != methodName {
				continue
			}
			if id, _, ok := snib.IdentityOf(m); ok {
				if !seenID[id] {
					seenID[id] = true
					origins = append(origins, id)
				}
			} else {
				unnamedCount++
			}
		}
		for i := 0; i < cur.NumEmbeddeds(); i++ {
			et := types.Unalias(cur.EmbeddedType(i))
			if sub, ok := et.Underlying().(*types.Interface); ok {
				walk(sub)
			}
		}
	}
	walk(iface)
	return true, origins, unnamedCount
}

func resolveDirectCall(r *snib.Run, tp *snib.TypedPackage, call *ast.CallExpr) (snib.Identity, token.Pos, bool) {
	res := r.ResolveCallIn(tp, call)
	if !res.IsResolved() {
		return snib.Identity{}, token.NoPos, false
	}
	return res.Object, res.Pos(), true
}
