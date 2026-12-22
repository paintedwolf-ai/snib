package snib

import (
	"go/ast"
	"go/token"
)

// External resolver tests use snibtest to load fixtures. Expose internal
// observations only in the test binary.
type (
	FileCoverageForTest = fileCoverage
	ObjectKindForTest   = objectKind
	RefUseForTest       = refUse
	ResolutionForTest   = resolution
)

const (
	CoverageBuildConstraintForTest = coverageBuildConstraint
	CoverageTypedOnDemandForTest   = coverageTypedOnDemand
	CoverageTypedUpFrontForTest    = coverageTypedUpFront
	NotRefConversionForTest        = notRefConversion
	NotRefDynamicCallForTest       = notRefDynamicCall
	NotRefOtherForTest             = notRefOther
	ObjConstForTest                = objConst
	ObjFuncForTest                 = objFunc
	ObjMethodForTest               = objMethod
	ObjUnknownForTest              = objUnknown
	ObjVarForTest                  = objVar
	ReasonCgoTypeErrorForTest      = reasonCgoTypeError
	ReasonShadowedQualifierForTest = reasonShadowedQualifier
	ReasonTypesRequiredForTest     = reasonTypesRequired
	RefValueForTest                = refValue
)

func (f *GoFile) CoverageForTest() fileCoverage      { return f.coverage() }
func (s stats) OnDemandChecksForTest() int64         { return s.onDemandChecks }
func (s stats) OnDemandUnitsForTest() int64          { return s.onDemandUnits }
func (r resolution) IsUnresolvedForTest() bool       { return r.isUnresolved() }
func (r resolution) ReasonForTest() unresolvedReason { return r.reason }
func (r resolution) DetailForTest() string           { return r.detail }
func (r resolution) PosForTest() token.Pos           { return r.pos }
func (p *TypedPackage) TypeErrorsForTest() []string  { return p.typeErrors() }
func (r *Run) ReferencesForTest(f *GoFile, n ast.Node, visit func(Reference)) {
	r.references(f, n, visit)
}
func (r *Run) SelectorsForTest(f *GoFile, n ast.Node, visit func(*ast.SelectorExpr, Identity)) {
	r.selectors(f, n, visit)
}
