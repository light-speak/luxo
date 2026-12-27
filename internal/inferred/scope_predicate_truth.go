package inferred

import (
	"cmp"
	"strconv"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// QueryFacts supplies declarations for proofs shared by analysis and generation.
// The global index is needed only when a delete scope uses a bare Boolean value.
type QueryFacts struct {
	Files    []*ast.File
	Inherits func(string, string) bool

	indexedGlobals bool
	globals        map[string]globalDeclaration
}

type globalDeclaration struct {
	initializer ast.Expr
	truth       predicateTruth
	resolved    bool
}

// A row condition or runtime call is not statically constant. An unevaluated
// global can still be always true or always false.
type predicateTruth struct {
	alwaysTruePossible  bool
	alwaysFalsePossible bool
}

var unresolvedConstant = predicateTruth{alwaysTruePossible: true, alwaysFalsePossible: true}

func definiteTruth(value bool) predicateTruth {
	return predicateTruth{alwaysTruePossible: value, alwaysFalsePossible: !value}
}

func (facts *QueryFacts) modelInherits(actual, target string) bool {
	return facts != nil && facts.Inherits != nil && facts.Inherits(actual, target)
}

func (facts *QueryFacts) globalBoolean(name string) predicateTruth {
	if facts == nil {
		return predicateTruth{}
	}
	if !facts.indexedGlobals {
		facts.indexGlobals()
	}
	entry, exists := facts.globals[name]
	if !exists {
		return predicateTruth{}
	}
	if kind := entry.initializer.GetTypeTag(); kind != "" && kind != "Boolean" {
		return predicateTruth{}
	}
	if entry.resolved {
		return entry.truth
	}
	// Stop recursive aliases before descending into an initializer.
	entry.resolved, entry.truth = true, unresolvedConstant
	facts.globals[name] = entry
	truth := predicateConstantTruth(entry.initializer, nil, facts)
	if truth != (predicateTruth{}) {
		entry.truth = truth
	}
	facts.globals[name] = entry
	return entry.truth
}

func (facts *QueryFacts) indexGlobals() {
	facts.indexedGlobals = true
	for _, file := range facts.Files {
		for _, declaration := range file.Globals {
			if declaration.Mutable || len(declaration.Names) != 0 || declaration.Value == nil {
				continue
			}
			if facts.globals == nil {
				facts.globals = make(map[string]globalDeclaration)
			}
			facts.globals[declaration.Name] = globalDeclaration{initializer: declaration.Value}
		}
	}
}

func predicateConstantTruth(expr ast.Expr, model *ast.ModelDecl, facts *QueryFacts) predicateTruth {
	switch node := expr.(type) {
	case *ast.Literal:
		if node.Kind == token.True || node.Kind == token.False {
			return definiteTruth(node.Kind == token.True)
		}
	case *ast.Ident:
		if !scopeFieldName(model, node.Name) {
			return facts.globalBoolean(node.Name)
		}
	case *ast.UnaryExpr:
		if node.Op == "!" {
			truth := predicateConstantTruth(node.Value, model, facts)
			return predicateTruth{alwaysTruePossible: truth.alwaysFalsePossible, alwaysFalsePossible: truth.alwaysTruePossible}
		}
	case *ast.BinaryExpr:
		return predicateBinaryTruth(node, model, facts)
	}
	return predicateTruth{}
}

func scopeFieldName(model *ast.ModelDecl, name string) bool {
	if model != nil {
		for _, field := range model.Fields {
			if field.Name == name {
				return true
			}
		}
	}
	return false
}

func predicateBinaryTruth(node *ast.BinaryExpr, model *ast.ModelDecl, facts *QueryFacts) predicateTruth {
	switch node.Op {
	case "is":
		switch ClassifyTypeTest(node, facts.modelInherits) {
		case TypeTestAlways:
			return definiteTruth(true)
		case TypeTestNever, TypeTestLiteralFalse:
			return definiteTruth(false)
		}
	case "in":
		if isEmptyList(node.Right) {
			return definiteTruth(false)
		}
	case "&&", "||":
		return predicateLogicalTruth(node, model, facts)
	default:
		// A scope comparison runs in SQL. Only global initializers use Go's
		// scalar comparison rules, including Go's string ordering.
		if model == nil {
			return facts.globalComparisonTruth(node)
		}
	}
	return predicateTruth{}
}

func predicateLogicalTruth(node *ast.BinaryExpr, model *ast.ModelDecl, facts *QueryFacts) predicateTruth {
	left := predicateConstantTruth(node.Left, model, facts)
	and := node.Op == "&&"
	if left == definiteTruth(!and) {
		return left
	}
	right := predicateConstantTruth(node.Right, model, facts)
	if and {
		return predicateTruth{
			alwaysTruePossible:  left.alwaysTruePossible && right.alwaysTruePossible,
			alwaysFalsePossible: left.alwaysFalsePossible || right.alwaysFalsePossible,
		}
	}
	return predicateTruth{
		alwaysTruePossible:  left.alwaysTruePossible || right.alwaysTruePossible,
		alwaysFalsePossible: left.alwaysFalsePossible && right.alwaysFalsePossible,
	}
}

func (facts *QueryFacts) globalComparisonTruth(node *ast.BinaryExpr) predicateTruth {
	left := predicateConstantTruth(node.Left, nil, facts)
	right := predicateConstantTruth(node.Right, nil, facts)
	leftKnown := left.alwaysTruePossible != left.alwaysFalsePossible
	rightKnown := right.alwaysTruePossible != right.alwaysFalsePossible
	if leftKnown && rightKnown {
		switch node.Op {
		case "==":
			return definiteTruth(left == right)
		case "!=":
			return definiteTruth(left != right)
		}
	}
	order, known := facts.compareScalarLiterals(node.Left, node.Right)
	if known {
		if value, valid := CompareConstantOrder(node.Op, order); valid {
			return definiteTruth(value)
		}
	}
	return unresolvedConstant
}

func (facts *QueryFacts) compareScalarLiterals(left, right ast.Expr) (int, bool) {
	leftKind, leftText := facts.globalScalarLiteral(left)
	rightKind, rightText := facts.globalScalarLiteral(right)
	if leftKind != rightKind {
		return 0, false
	}
	switch leftKind {
	case token.String:
		return cmp.Compare(leftText, rightText), true
	case token.Int:
		leftNumber, leftErr := strconv.ParseInt(leftText, 10, 64)
		rightNumber, rightErr := strconv.ParseInt(rightText, 10, 64)
		return cmp.Compare(leftNumber, rightNumber), leftErr == nil && rightErr == nil
	}
	return 0, false
}

func (facts *QueryFacts) globalScalarLiteral(expr ast.Expr) (token.Type, string) {
	// An alias can visit each declaration at most once before reaching a
	// literal or encountering a cycle.
	root := expr
	for range len(facts.globals) + 1 {
		switch value := expr.(type) {
		case *ast.Ident:
			expr = facts.globals[value.Name].initializer
		case *ast.Literal:
			if value.Kind == token.Int || value.Kind == token.String {
				facts.cacheScalarAliases(root, value)
			}
			return value.Kind, value.Value
		case *ast.UnaryExpr:
			literal, ok := value.Value.(*ast.Literal)
			if ok && literal.Kind == token.Int && (value.Op == "+" || value.Op == "-") {
				facts.cacheScalarAliases(root, value)
				return token.Int, value.Op + literal.Value
			}
			return token.Illegal, ""
		default:
			return token.Illegal, ""
		}
	}
	return token.Illegal, ""
}

// A resolved chain is acyclic. Point its typed aliases directly at the known
// literal in the fact table, leaving the declarations and their AST intact.
func (facts *QueryFacts) cacheScalarAliases(expr, literal ast.Expr) {
	for {
		alias, ok := expr.(*ast.Ident)
		if !ok {
			return
		}
		entry := facts.globals[alias.Name]
		if entry.initializer == literal {
			return
		}
		switch entry.initializer.GetTypeTag() {
		case "Int", "String":
			expr = entry.initializer
			entry.initializer = literal
			facts.globals[alias.Name] = entry
		default:
			return
		}
	}
}

// CompareConstantOrder interprets a scalar ordering using Luxo comparison operators.
func CompareConstantOrder(operator string, order int) (bool, bool) {
	switch operator {
	case "==":
		return order == 0, true
	case "!=":
		return order != 0, true
	case "<":
		return order < 0, true
	case "<=":
		return order <= 0, true
	case ">":
		return order > 0, true
	case ">=":
		return order >= 0, true
	default:
		return false, false
	}
}
