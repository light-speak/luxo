package semantic

import (
	"fmt"
	"slices"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/token"
)

// Specific codes let tooling locate the responsible token without parsing messages.
const (
	UnknownTypeCode   = "semantic.unknown_type"
	UnknownFieldCode  = "semantic.unknown_field"
	UndefinedNameCode = "semantic.undefined_name"
)

type errorCode uint8

const (
	generalError errorCode = iota
	unknownTypeError
	unknownFieldError
	undefinedNameError
	viaCollectionError
	viaMemberError
	removedBooleanElvisGuardError
	removedSelectError
)

var errorCodeNames = [...]string{
	generalError:                  "",
	unknownTypeError:              UnknownTypeCode,
	unknownFieldError:             UnknownFieldCode,
	undefinedNameError:            UndefinedNameCode,
	viaCollectionError:            viaCollectionCode,
	viaMemberError:                ViaMemberCode,
	removedBooleanElvisGuardError: "semantic.removed_boolean_elvis_guard",
	removedSelectError:            RemovedSelectCode,
}

// Error represents a semantic error. The compact code and optional details
// share one field so every diagnostic slice entry stays small.
type Error struct {
	Pos      token.Position
	Message  string
	metadata errorMetadata
}

type errorMetadata interface {
	diagnosticDetails() errorDetails
}

// Borrow the AST position when the diagnostic has no spelling suggestion.
type unknownTypeReference token.Position

func (p *unknownTypeReference) diagnosticDetails() errorDetails {
	return errorDetails{reference: (*token.Position)(p), code: unknownTypeError}
}

type errorDetails struct {
	reference *token.Position
	closest   string
	code      errorCode
}

func (c errorCode) diagnosticDetails() errorDetails    { return errorDetails{code: c} }
func (d errorDetails) diagnosticDetails() errorDetails { return d }

func (e Error) diagnosticDetails() errorDetails {
	if e.metadata == nil {
		return errorDetails{}
	}
	return e.metadata.diagnosticDetails()
}

// Code returns the stable diagnostic identifier, or "" for a general error.
func (e Error) Code() string { return errorCodeNames[e.diagnosticDetails().code] }

// Reference identifies a more precise type token within the declaration at Pos.
func (e Error) Reference() *token.Position { return e.diagnosticDetails().reference }

// Suggestion formats the closest known spelling, if one was found.
func (e Error) Suggestion() string {
	if closest := e.diagnosticDetails().closest; closest != "" {
		return "did you mean '" + closest + "'?"
	}
	return ""
}

func (e Error) Error() string {
	s := fmt.Sprintf("%s: %s", e.Pos, e.Message)
	if suggestion := e.Suggestion(); suggestion != "" {
		s += " (" + suggestion + ")"
	}
	return s
}

const (
	RemovedSelectCode   = "semantic.removed_select"
	NativeModelReadCode = "semantic.native_model_read"
)

// WarningKind is independent of the localized message and its source span.
type WarningKind uint8

const (
	WarningGeneral WarningKind = iota
	WarningUnusedVariable
	WarningNativeModelRead
)

// Warning represents a semantic warning.
type Warning struct {
	Pos     token.Position
	NameLen uint32 // Byte width of an unused name. Zero asks the editor to use the original token.
	Kind    WarningKind
	Message string
}

// Result is the output of semantic analysis.
type Result struct {
	Scope    *Scope
	Types    map[string]*ResolvedType // all resolved types by name
	Files    []*ast.File              // original AST files (for codegen access to directives, bodies, etc.)
	Errors   []Error
	Warnings []Warning
	// GenericExprTypes preserves generic value arguments, excluding the transient Result ABI.
	GenericExprTypes map[ast.Expr]*ResolvedType
	// ExecutionCacheDependencies contains compiled model reads and declared native
	// dependencies reachable from each cached API, before client-selected relations.
	ExecutionCacheDependencies map[*ast.ApiDecl][]CacheDependency
	// CachePolicies contains value snapshots, never runtime policy-name lookups.
	CachePolicies map[*ast.Directive]cachepolicy.Policy
	bindings      *sourceBindings
	valueTypes    *valueTypeCompilation
}

// Options binds source-controlled contracts to one isolated compilation.
type Options struct {
	CachePolicies   *cachepolicy.Catalog
	ModuleIsolation bool
	// SourceRoot identifies the actual origin directory when an editor
	// supplies absolute paths. CLI-relative file names need no override.
	SourceRoot string
}

type columnChecks uint8

const (
	checkEncryptedColumns columnChecks = 1 << iota
	checkInternalColumns
)

// Analyzer owns the mutable state of one semantic compilation.
// Use Analyze or AnalyzeModules for independent concurrent compilations.
type Analyzer struct {
	defaultAuthSubject         *ast.ModelDecl
	authIdentities             map[string]*ResolvedType
	scope                      *Scope
	types                      map[string]*ResolvedType
	activeType                 *ast.TypeDecl // Provides type parameters only inside its declaration.
	valueTypes                 *genericAnalysis
	rejectedTypeDeclarations   map[typeDeclarationKey]bool // Allocated only for rejected source declarations.
	functions                  map[string]*ast.FnDecl
	firstTypeFunction          typeFunctionBinding
	typeFunctions              map[*Symbol]*Symbol // Allocated only for additional functions sharing type names.
	apiBodyReturns             map[*ast.ApiDecl]*ResolvedType
	events                     map[string]*ast.EventDecl
	errors                     []Error
	errorConstructors          map[string]*ast.ErrorDecl
	warnings                   []Warning
	inLambda                   bool // Database-query restricted collection or predicate context.
	inScopeWhere               bool // Scope predicates can bind claims shared by their auth subjects.
	scopeClaims                scopeClaimKind
	queryCaptureInTransaction  bool // The innermost query capture boundary is a transaction.
	columnChecks               columnChecks
	awaitContext               awaitCheckContext
	typePassDone               bool
	scopeState                 scopeQueryState
	loopDepth                  int // Explicit loops reachable in the current execution scope.
	scopeModel                 *ResolvedType
	activeCall                 *ast.CallExpr // Innermost call whose callee is being checked.
	resultOperand              *ast.CallExpr // only this call can supply the current '?' operand
	expectedReturn             *ResolvedType
	letReturns                 []*ast.ReturnStmt
	queryCaptureScope          *Scope
	spareQueryScope            *Scope        // Inactive child held for the next transaction or async block.
	sealedProofBoundary        *Scope        // Branches and closures update their own sealed facts.
	sealedWriteVersion         uint64        // Avoid rescanning paths that checked no sealed assignment.
	voidResult                 *ResolvedType // Read-only Void metadata, allocated once per analysis.
	files                      []*ast.File
	currentFile                *ast.File // file being analyzed in Pass 4
	executionCacheDependencies map[*ast.ApiDecl][]CacheDependency
	cacheModelReads            map[ast.Expr]CacheDependency
	cachePolicies              *cachepolicy.Catalog
	resolvedCachePolicies      map[*ast.Directive]cachepolicy.Policy
	genericExprTypes           map[ast.Expr]*ResolvedType
	integerConstants           map[ast.Expr]integerConstant

	// module isolation
	moduleMap          FileModuleMap                         // file → module info
	typeOwners         *typeOwnership                        // type name → owning module
	extendVisible      map[string]map[string]bool            // module → set of type names visible via extend
	extendFieldVisible map[string]map[string]map[string]bool // module → modelName → set of field names visible via extend
}

// New creates a new Analyzer.
func New() *Analyzer {
	return newAnalyzer()
}

func newAnalyzer() *Analyzer {
	types := BuiltinTypes()
	scope := &Scope{symbols: make(map[string]*Symbol, len(types))}
	// The symbol records have the same lifetime as this analyzer's builtin types.
	symbols := make([]Symbol, len(types))
	index := 0
	for name, typ := range types {
		symbols[index] = Symbol{Name: name, Kind: SymType, Type: typ}
		scope.symbols[name] = &symbols[index]
		index++
	}
	return &Analyzer{
		scope:      scope,
		types:      types,
		typeOwners: newTypeOwnership(),
	}
}

// Analyze creates an isolated semantic context for one compilation.
func Analyze(files []*ast.File) *Result {
	return AnalyzeWithOptions(files, Options{})
}

// AnalyzeModules creates an isolated semantic context with module boundaries.
func AnalyzeModules(files []*ast.File) *Result {
	return AnalyzeWithOptions(files, Options{ModuleIsolation: true})
}

// AnalyzeWithOptions resolves policy references once, alongside type checking.
// Each compilation owns its AST (type checking annotates expressions), while
// immutable policy catalogs can be shared. Policy references are not rewritten.
func AnalyzeWithOptions(files []*ast.File, options Options) *Result {
	a := newAnalyzer()
	a.cachePolicies = options.CachePolicies
	var root sourceRoot
	if options.ModuleIsolation {
		root = newSourceRoot(options.SourceRoot)
		a.moduleMap = root.modules(files)
	}
	return a.analyzeInternal(files, root)
}

// Analyze performs semantic analysis on one or more parsed files.
// When module isolation is not needed (e.g., single-file analysis), use this method.
func (a *Analyzer) Analyze(files []*ast.File) *Result {
	return a.analyzeInternal(files, "")
}

// AnalyzeWithModules performs semantic analysis with module scope isolation.
// Files are grouped into modules based on their path under origin/.
// Cross-module type references are only allowed via extend declarations.
func (a *Analyzer) AnalyzeWithModules(files []*ast.File) *Result {
	a.moduleMap = BuildFileModuleMap(files)
	return a.analyzeInternal(files, "")
}

func (a *Analyzer) analyzeInternal(files []*ast.File, root sourceRoot) *Result {
	a.integerConstants = nil
	files, scopedDeletes := a.resolveDeclarations(files)
	scopeAuth := a.runBodyPass(files)
	a.checkInferredDeleteScopes(scopedDeletes)
	a.runPostAnalysisPass(files)
	if len(a.errors) == 0 {
		files = inferred.ExpandedFiles(files)
		a.validateAllRelationKeys(files)
		var overrides map[createHandler]bool
		if a.columnChecks&checkInternalColumns != 0 {
			overrides = make(map[createHandler]bool)
			a.collectCreateHandlerOverrides(files, overrides)
		}
		for _, file := range files {
			for _, model := range file.Models {
				a.validateInheritedStoredFields(model)
				a.validateModelConstraints(file.Name, model, overrides)
				if a.columnChecks&checkEncryptedColumns != 0 {
					a.validateEncryptedPrimaryKey(model)
				}
				if len(model.Parents) > 0 {
					a.validatePrimaryKeyFields(model)
				}
				if field := inferred.InvalidSoftDeleteTimestamp(model); field != nil {
					a.addError(field.Pos, "soft-delete field '%s.deletedAt' must be a persisted DateTime? scalar / 软删除字段 '%s.deletedAt' 必须是持久化的 DateTime? 标量", model.Name, model.Name)
				}
			}
		}
	}

	return &Result{
		Scope:                      a.scope,
		Types:                      a.types,
		Files:                      files,
		Errors:                     uniqueReferenceErrors(a.errors),
		Warnings:                   a.warnings,
		GenericExprTypes:           a.genericExprTypes,
		ExecutionCacheDependencies: a.executionCacheDependencies,
		CachePolicies:              a.resolvedCachePolicies,
		bindings:                   newSourceBindings(root, scopeAuth),
		valueTypes:                 a.valueTypeCompilation(),
	}
}

func (a *Analyzer) resolveDeclarations(files []*ast.File) ([]*ast.File, []inferredDeleteScopeCheck) {
	a.files = files
	extensions := a.runDeclarationPass(files)
	var promoted promotedRelations
	if extensions != 0 {
		// Keep the index local to the two passes. Most modules extend one model.
		local := localExtensions{owners: a.extensionOwners(), fields: make(promotedRelations, extensions)}
		a.collectExtendVisibility(local)
		if len(local.fields) != 0 && len(a.errors) == 0 {
			a.files = a.withLocalRelations(files, local)
			promoted = local.fields
		}
	}
	scopedDeletes := a.runTypePass(a.files, promoted, extensions)
	return a.files, scopedDeletes
}

// A local relation belongs to the model for type checking, loading and encoding.
// Keep projections and the source AST separate from the effective model.
func (a *Analyzer) withLocalRelations(files []*ast.File, local localExtensions) []*ast.File {
	var inherited inferred.ParentFieldIndex
	var result []*ast.File
	for i, file := range files {
		for j, model := range file.Models {
			fields := local.fields[model.Name]
			if len(fields) == 0 {
				continue
			}
			if len(model.Parents) != 0 && inherited == nil {
				inherited = inferred.ParentFields(files)
			}
			updated := a.appendLocalRelations(model, inherited, local, fields)
			// Only the appended declarations were checked as model fields.
			// Projections can have the same position, especially in an editor.
			local.fields[model.Name] = updated.Fields[len(model.Fields):]
			if updated == model {
				continue
			}
			if result == nil {
				result = slices.Clone(files)
			}
			if result[i] == file {
				clone := *file
				clone.Models = slices.Clone(file.Models)
				result[i] = &clone
			}
			result[i].Models[j] = updated
		}
	}
	if result == nil {
		return files
	}
	return result
}

func (a *Analyzer) appendLocalRelations(model *ast.ModelDecl, inherited inferred.ParentFieldIndex, local localExtensions, fields []*ast.FieldDecl) *ast.ModelDecl {
	result := model
	module := local.owners.ownerOf(model.Name)
	for _, field := range fields {
		if field.Type == nil || !a.isLocalModel(local.owners, field.Type.Name, module) {
			continue
		}
		if existing := inherited.Lookup(model, field.Name, local.fields); existing != nil {
			if directive := inferred.ConflictingProjectionKey(existing, field); directive != nil {
				a.addError(directive.Pos, "projection '%[1]s.%[2]s' cannot change @by, declare the mapping on the owner / 请在所属模型声明关系键，投影 '%[1]s.%[2]s' 不能更改 @by", model.Name, field.Name)
			}
			continue
		}
		if result == model {
			clone := *model
			clone.Fields = make([]*ast.FieldDecl, len(model.Fields), len(model.Fields)+len(fields))
			copy(clone.Fields, model.Fields)
			result = &clone
		}
		result.Fields = append(result.Fields, field)
	}
	return result
}

func (a *Analyzer) isLocalModel(owners extensionOwners, name, module string) bool {
	typ := a.types[name]
	return typ != nil && typ.Kind == TypeModel && owners.ownerOf(name) == module
}

func (a *Analyzer) runDeclarationPass(files []*ast.File) int {
	// Pass 1: collect all top-level declarations.
	extensionCount := 0
	for _, file := range files {
		a.collectDeclarations(file)
		extensionCount += len(file.Extends)
	}
	if a.moduleMap != nil {
		a.checkCrossModuleDuplicates()
	}
	return extensionCount
}

func (a *Analyzer) runTypePass(files []*ast.File, promoted promotedRelations, extensionCount int) []inferredDeleteScopeCheck {
	// Pass 2: resolve inheritance, fields, directives, and module visibility.
	hasModelInheritance := false
	for _, file := range files {
		if a.resolveInheritance(file) {
			hasModelInheritance = true
		}
	}
	a.checkInheritanceCycles(files)
	for _, file := range files {
		a.resolveFields(file)
	}
	if extensionCount != 0 {
		// An extension can precede its owning file in the input.
		extensions := make(map[extensionField]token.Position, extensionCount)
		for _, file := range files {
			if len(file.Extends) != 0 {
				a.resolveExtendFields(file, extensions, promoted)
			}
		}
	}
	a.resolveGenericInstanceFields()
	a.validateComputedFields(files)
	scopedDeletes := a.validateInferredParameters(files, hasModelInheritance)
	if a.moduleMap != nil {
		a.validateFederationExtendFields(promoted)
		a.checkModuleVisibility()
	}
	return scopedDeletes
}

func (a *Analyzer) runBodyPass(files []*ast.File) map[scopeAuthKey]*ast.ScopeDecl {
	// Pass 3: check API and function bodies.
	a.selectDefaultIdentity(files)
	if id := a.types["Identity"].Fields["id"]; id.Type == nil {
		id.Type = a.types["Int"]
	}
	// A declared stores field takes precedence; otherwise roles use JWT strings.
	if role := a.types["Identity"].Fields["role"]; role.Type == nil {
		role.Type = a.types["String"]
	}
	// Cache effects cannot publish dependencies after declaration/type errors.
	// Still check every body below so independent diagnostics remain available.
	if len(a.errors) == 0 && hasCachedAPI(files) {
		a.cacheModelReads = make(map[ast.Expr]CacheDependency)
	}
	// Common declarations are service source dependencies, independent of the
	// directory listing order. Retain the caller's file and local declaration order.
	for _, file := range files {
		if len(file.Globals) == 0 {
			continue
		}
		if module := a.moduleMap[file.Name]; module != nil && module.IsCommon {
			a.currentFile = file
			a.checkGlobalDeclarations(file)
		}
	}
	auth := scopeAuthPass{Analyzer: a}
	for _, file := range files {
		a.currentFile = file
		if module := a.moduleMap[file.Name]; module == nil || !module.IsCommon {
			a.checkGlobalDeclarations(file)
		}
		a.checkBodies(file, &auth.index)
	}
	// A field may call a helper defined later in another source file.
	check := fieldRuntimeCheck{analyzer: a}
	for _, file := range files {
		a.currentFile = file
		check.module = a.fileModule(file.Name)
		a.checkFieldConditions(file, &check)
	}
	a.currentFile = nil
	return auth.checkAppliedScopeClaims(files)
}

func (a *Analyzer) runPostAnalysisPass(files []*ast.File) {
	// Pass 4: validate event cycles and annotate query plans.
	a.validateEventSnapshots(files)
	a.checkEventCycles()
	for _, file := range files {
		a.analyzeQueries(file)
	}
	a.validateCacheableDeclarations(files)
	a.validateCacheEffects(files)
	a.validatePaginationPlans(files)
}

// Multiple declaration and body passes can resolve the same type node.
// Keep distinct spellings at distinct locations, even within a single API.
func uniqueReferenceErrors(problems []Error) []Error {
	if len(problems) < 2 {
		return problems
	}
	seen := make(map[*token.Position]bool)
	return slices.DeleteFunc(problems, func(problem Error) bool {
		reference := problem.Reference()
		if reference == nil {
			return false
		}
		duplicate := seen[reference]
		seen[reference] = true
		return duplicate
	})
}
