package snib

import (
	"go/ast"
	"go/token"
)

// External resolver tests use snibtest to load fixtures. Expose internal
// observations only in the test binary.
type (
	FileCoverageForTest = fileCoverage
)

const (
	CoverageBuildConstraintForTest = coverageBuildConstraint
	CoverageTypedOnDemandForTest   = coverageTypedOnDemand
	CoverageTypedUpFrontForTest    = coverageTypedUpFront
	NotRefConversionForTest        = notRefConversion
	NotRefOtherForTest             = notRefOther
)

func (f *GoFile) CoverageForTest() fileCoverage      { return f.coverage() }
func (r Resolution) ReasonForTest() UnresolvedReason { return r.reason }
func (r Resolution) DetailForTest() string           { return r.detail }
func (r Resolution) PosForTest() token.Pos           { return r.pos }
func (p *TypedPackage) TypeErrorsForTest() []string  { return p.typeErrors() }
func (r *Run) ReferencesForTest(f *GoFile, n ast.Node, visit func(Reference)) {
	r.references(f, n, visit)
}
func (r *Run) SelectorsForTest(f *GoFile, n ast.Node, visit func(*ast.SelectorExpr, Identity)) {
	r.selectors(f, n, visit)
}

func (r Resolution) NotRefForTest() notRefKind { return r.notRef }
