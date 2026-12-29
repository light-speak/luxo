package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
)

// parseFile parses input as a .luxo file with the given filename.
func parseFileWithName(t *testing.T, input, filename string) *ast.File {
	t.Helper()
	l := lexer.New(input, filename)
	tokens, lexErrors := l.Tokenize()
	if len(lexErrors) > 0 {
		t.Fatalf("lexer errors in %s: %v", filename, lexErrors)
	}
	p := parser.New(tokens)
	file, parseErrors := p.Parse(filename)
	if len(parseErrors) > 0 {
		t.Fatalf("parser errors in %s: %v", filename, parseErrors)
	}
	return file
}

// analyzeModules runs the isolated package API on multiple files.
func analyzeModules(t *testing.T, files []*ast.File) *Result {
	t.Helper()
	return AnalyzeModules(files)
}

func TestCommonGlobalsDoNotDependOnServiceFileOrder(t *testing.T) {
	for _, commonFirst := range []bool{false, true} {
		common := parseFileWithName(t, `val BASE_VALUE = 40 val COMMON_NAME = "luxo"`, "origin/common/config.luxo")
		alpha := parseFileWithName(t, `val ALPHA_VALUE = BASE_VALUE + 2 api alphaValue(): Int { return ALPHA_VALUE } api alphaLabel(): String { return COMMON_NAME }`, "origin/alpha/main.luxo")
		files := []*ast.File{alpha, common}
		if commonFirst {
			files = []*ast.File{common, alpha}
		}
		result := analyzeModules(t, files)
		expectNoErrors(t, result)
		if result.Files[0].Name != files[0].Name {
			t.Fatal("analysis reordered caller-owned source files")
		}
	}
}

func TestCommonGlobalErrorsAreReportedOnce(t *testing.T) {
	common := parseFileWithName(t, `var SHARED = 1`, "origin/common/config.luxo")
	alpha := parseFileWithName(t, `api alphaValue(): Int { return SHARED }`, "origin/alpha/main.luxo")
	result := analyzeModules(t, []*ast.File{alpha, common})
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "global 'var' is not allowed") {
		t.Fatalf("common declaration was checked twice or lost its error: %v", result.Errors)
	}
}

func TestComputedAggregateRejectsCrossModuleRelation(t *testing.T) {
	user := parseFileWithName(t, `
extend Post {
  userId: Int
  likes: Int
}
model User {
  id: Int @id
  posts: [Post]
  val avgLikes: Float get @avg(posts.likes)
}
`, "origin/user.luxo")
	post := parseFileWithName(t, `
model Post {
  id: Int @id
  userId: Int
  likes: Int
}
`, "origin/post.luxo")
	result := analyzeModules(t, []*ast.File{user, post})
	expectError(t, result, "computed aggregate relation 'User.posts' must be stored in the same module")
}

// ========== FileToModule Tests ==========

func TestFileToModule_FileBasedModule(t *testing.T) {
	mi := FileToModule("/path/to/origin/user.luxo")
	if mi.Name != "user" {
		t.Errorf("expected module 'user', got %q", mi.Name)
	}
	if mi.IsCommon {
		t.Error("expected IsCommon=false for user module")
	}
}

func TestFileToModule_FolderBasedModule(t *testing.T) {
	mi := FileToModule("/path/to/origin/post/model.luxo")
	if mi.Name != "post" {
		t.Errorf("expected module 'post', got %q", mi.Name)
	}
	if mi.IsCommon {
		t.Error("expected IsCommon=false for post module")
	}
}

func TestFileToModule_FolderBasedModuleDeep(t *testing.T) {
	mi := FileToModule("/path/to/origin/post/sub/deep.luxo")
	if mi.Name != "post" {
		t.Errorf("expected module 'post', got %q", mi.Name)
	}
}

func TestFileToModule_CommonModule(t *testing.T) {
	mi := FileToModule("/path/to/origin/common/base.luxo")
	if mi.Name != "common" {
		t.Errorf("expected module 'common', got %q", mi.Name)
	}
	if !mi.IsCommon {
		t.Error("expected IsCommon=true for common module")
	}
}

func TestFileToModule_CommonFile(t *testing.T) {
	mi := FileToModule("/path/to/origin/common.luxo")
	if mi.Name != "common" {
		t.Errorf("expected module 'common', got %q", mi.Name)
	}
	if !mi.IsCommon {
		t.Error("expected IsCommon=true for common.luxo")
	}
}

func TestFileToModule_NoOrigin(t *testing.T) {
	mi := FileToModule("/some/path/test.luxo")
	if mi.Name != "test" {
		t.Errorf("expected module 'test', got %q", mi.Name)
	}
}

func TestPartialModuleLookupUsesFileName(t *testing.T) {
	var partial *Result
	if got := partial.ModuleForFile("origin/common/base.luxo"); !got.IsCommon || got.Name != "common" {
		t.Fatal("a partial editor query lost its file context", got)
	}
}

func TestSourceRootModuleNames(t *testing.T) {
	for _, filename := range []string{"/outside/common.luxo", "../common.luxo"} {
		if module := FileToModule(filename); module.Name != "common" || module.IsCommon {
			t.Errorf("an external file must not become a shared module: %+v", module)
		}
	}
	for input, want := range map[string]string{
		"":                                     "",
		"common.luxo":                          "common",
		"common/model.luxo":                    "common",
		"notes/models.luxo":                    "notes",
		"origin/part/../notes/models.luxo":     "notes",
		"origin//notes/models.luxo":            "notes",
		"origin/./notes.luxo":                  "notes",
		"origin/foo.bar.luxo":                  "foo.bar",
		"origin/notes/comment/body.luxo":       "notes",
		"/repo/notorigin/part/notes.luxo":      "notes",
		"/repo/origin/notes/models.luxo":       "notes",
		"/repo/origin/origin/notes.luxo":       "origin",
		"origin/origin/notes.luxo":             "origin",
		"/repo/origin/demo/origin/api.luxo":    "api",
		"/repo/origin/origin/api/note.luxo":    "origin",
		"/repo/origin/origin/origin/post.luxo": "origin",
		"./origin/notes/./models.luxo":         "notes",
	} {
		if got := FileToModule(input); got.Name != want || got.IsCommon != (want == "common") {
			t.Errorf("FileToModule(%q)=%+v, want %q", input, got, want)
		}
	}
}

func TestAdjacentOriginDirectoriesShareLexicalRoot(t *testing.T) {
	const source = "/repo/origin"
	for _, suffix := range []string{"origin/models.luxo", "origin/api/note.luxo", "origin/origin/sub/links.luxo"} {
		path := source + "/" + suffix
		if got := OriginDirectory(path); got != source {
			t.Errorf("OriginDirectory(%q) = %q, want %q", path, got, source)
		}
		if got := FileToModule(path); got.Name != FileToModule("origin/"+suffix).Name {
			t.Errorf("absolute and relative modules disagree for %s: %+v", path, got)
		}
	}
	root := newSourceRoot(source + "/origin")
	if got := root.module(source + "/origin/api/note.luxo"); got.Name != "api" {
		t.Fatalf("explicit source root lost a directory module: %+v", got)
	}
}

func TestModuleRPCAddressCollision(t *testing.T) {
	for _, sample := range []struct {
		label, root, first, second, firstName, secondName, key string
	}{
		{"case", "", "origin/Foo/main.luxo", "origin/foo.luxo", "Foo", "foo", "FOO_SERVICE_ADDR"},
		{"reverse case", "", "origin/foo.luxo", "origin/Foo/main.luxo", "foo", "Foo", "FOO_SERVICE_ADDR"},
		{"unicode uppercase mapping", "", "origin/σ.luxo", "origin/ς/main.luxo", "σ", "ς", "Σ_SERVICE_ADDR"},
		{"explicit source root", "/project/sources", "/project/sources/Foo.luxo", "/project/sources/foo/main.luxo", "Foo", "foo", "FOO_SERVICE_ADDR"},
		{"common module", "", "origin/common.luxo", "origin/Common/main.luxo", "common", "Common", "COMMON_SERVICE_ADDR"},
	} {
		t.Run(sample.label, func(t *testing.T) {
			first := parseFileWithName(t, "api first(): Int { return 1 }", sample.first)
			second := parseFileWithName(t, "api second(): Int { return 2 }", sample.second)
			result := AnalyzeWithOptions([]*ast.File{first, second}, Options{ModuleIsolation: true, SourceRoot: sample.root})
			if len(result.Errors) != 1 {
				t.Fatalf("expected one module collision, got %v", result.Errors)
			}
			issue := result.Errors[0]
			if issue.Pos.File != second.Name || issue.Pos.Line != 1 || issue.Pos.Col != 1 {
				t.Errorf("module collision location = %+v", issue.Pos)
			}
			for _, part := range []string{sample.first, sample.second, fmt.Sprintf("%q", sample.firstName), fmt.Sprintf("%q", sample.secondName), sample.key} {
				if !strings.Contains(issue.Message, part) {
					t.Errorf("module collision %q does not include %q", issue.Message, part)
				}
			}
		})
	}
}

func TestModuleRPCAddressIsolation(t *testing.T) {
	for _, sample := range []struct {
		label, root     string
		paths           []string
		moduleIsolation bool
	}{
		{"different project roots", "", []string{"/one/origin/Foo.luxo", "/two/origin/foo/main.luxo"}, true},
		{"standalone siblings", "", []string{"/one/Foo.luxo", "/one/foo.luxo"}, true},
		{"outside explicit source root", "/one/source", []string{"/one/source/Foo.luxo", "/one/source-other/foo.luxo"}, true},
		{"unisolated", "", []string{"origin/Foo/main.luxo", "origin/foo.luxo"}, false},
		{"same module across files and common", "", []string{"origin/Foo.luxo", "origin/Foo/main.luxo", "origin/common/config.luxo", "origin/abc.luxo"}, true},
		{"single mixed-case module", "", []string{"origin/Foo.luxo"}, true},
	} {
		t.Run(sample.label, func(t *testing.T) {
			files := make([]*ast.File, len(sample.paths))
			for i, path := range sample.paths {
				files[i] = parseFileWithName(t, fmt.Sprintf("api read%d(): Int { return %d }", i, i), path)
			}
			expectNoErrors(t, AnalyzeWithOptions(files, Options{ModuleIsolation: sample.moduleIsolation, SourceRoot: sample.root}))
		})
	}
}

func TestModuleRPCAddressCollisionReportsSpellingOnce(t *testing.T) {
	files := []*ast.File{
		{Name: "origin/foo.luxo"},
		{Name: "origin/foo/helpers.luxo"},
		{Name: "origin/Foo/main.luxo"},
		{Name: "origin/Foo/extra.luxo"},
		{Name: "origin/FOO/main.luxo"},
	}
	result := New().AnalyzeWithModules(files)
	if len(result.Errors) != 2 || result.Errors[0].Pos.File != files[2].Name || result.Errors[1].Pos.File != files[4].Name {
		t.Fatalf("expected one diagnostic per additional spelling, got %v", result.Errors)
	}
}

func TestModuleRPCAddressCollisionAllocations(t *testing.T) {
	for _, sample := range []struct {
		name, first, last string
	}{
		{"lowercase", "shop0", "shop15"},
		{"mixed first", "Shop0", "shop15"},
		{"mixed last", "shop0", "Shop15"},
		{"mixed module with two files", "Shop0", "Shop0"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			files := make([]*ast.File, 16)
			files[0] = &ast.File{Name: "origin/" + sample.first + "/main.luxo"}
			for i := 1; i < len(files)-1; i++ {
				files[i] = &ast.File{Name: fmt.Sprintf("origin/shop%d.luxo", i)}
			}
			files[len(files)-1] = &ast.File{Name: "origin/" + sample.last + "/extra.luxo"}
			analyzer := &Analyzer{moduleMap: BuildFileModuleMap(files)}
			if allocations := testing.AllocsPerRun(20, func() {
				analyzer.checkModuleAddressCollisions(files, "")
			}); allocations != 0 {
				t.Errorf("valid module names allocated %g times", allocations)
			}
			if len(analyzer.errors) != 0 {
				t.Fatal(analyzer.errors)
			}
		})
	}
}

func TestModuleRPCAddressCollisionWithOneMixedSpelling(t *testing.T) {
	files := []*ast.File{
		{Name: "origin/Shop/main.luxo"},
		{Name: "origin/warehouse.luxo"},
		{Name: "origin/Shop/extra.luxo"},
		{Name: "origin/shop.luxo"},
		{Name: "origin/shop/extra.luxo"},
	}
	analyzer := &Analyzer{moduleMap: BuildFileModuleMap(files)}
	analyzer.checkModuleAddressCollisions(files, "")
	if len(analyzer.errors) != 1 {
		t.Fatalf("expected one module collision, got %v", analyzer.errors)
	}
	issue := analyzer.errors[0]
	if issue.Pos.File != files[3].Name || !strings.Contains(issue.Message, files[0].Name) || !strings.Contains(issue.Message, "SHOP_SERVICE_ADDR") {
		t.Errorf("module collision lost its first source or address: %+v", issue)
	}
}

// ========== Cross-Module Visibility Tests ==========

func TestDeclarationsWithoutModulesLeaveVisibilityIndexesEmpty(t *testing.T) {
	file := parseFileWithName(t, "model Entry { id: Int }", "entry.luxo")
	analyzer := newAnalyzer()
	analyzer.collectDeclarations(file)
	if analyzer.typeOwners.owners != nil || analyzer.extendVisible != nil || analyzer.extendFieldVisible != nil {
		t.Fatal("unscoped declarations allocated module visibility indexes")
	}
}

func TestModuleCrossModuleTypeWithoutExtend(t *testing.T) {
	// user.luxo defines model User and enum Role
	userFile := parseFileWithName(t, `
model User {
  name: String
  role: Role
}

enum Role {
  USER
  ADMIN
}
`, "/project/origin/user.luxo")

	// post.luxo uses Role directly without extend — should ERROR
	postFile := parseFileWithName(t, `
model Post {
  title: String
  authorRole: Role
}
`, "/project/origin/post.luxo")

	result := analyzeModules(t, []*ast.File{userFile, postFile})

	// should have error about Role being from user module
	found := false
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "Role") && strings.Contains(err.Message, "module") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected error about cross-module type 'Role', got errors: %v", result.Errors)
	}
}

func TestModuleExtendMakesTypeVisible(t *testing.T) {
	// user.luxo defines model User
	userFile := parseFileWithName(t, `
model User {
  name: String
}
`, "/project/origin/user.luxo")

	// post.luxo extends User — should be OK to reference User
	postFile := parseFileWithName(t, `
model Post {
  title: String
  author: User
}

extend User {
  posts: [Post]
}
`, "/project/origin/post.luxo")

	result := analyzeModules(t, []*ast.File{userFile, postFile})

	// should have NO error about User visibility (extend makes it visible)
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "module") && strings.Contains(err.Message, "User") {
			t.Errorf("unexpected module visibility error: %v", err)
		}
	}
}

func TestFederationExtendRequiresForeignKey(t *testing.T) {
	productFile := parseFileWithName(t, `
model Product {
  sku: String @id
}
`, "/project/origin/product.luxo")
	reviewFile := parseFileWithName(t, `
model Review {
  id: Int @id
}

extend Product {
  reviews: [Review]
}
`, "/project/origin/review.luxo")

	result := analyzeModules(t, []*ast.File{productFile, reviewFile})
	expectError(t, result, "requires foreign-key field 'productSku'")
}

func TestFederationExtendRequiresMatchingForeignKeyType(t *testing.T) {
	productFile := parseFileWithName(t, `
model Product {
  sku: String @id
}
`, "/project/origin/product.luxo")
	reviewFile := parseFileWithName(t, `
model Review {
  id: Int @id
  productSku: Int
}

extend Product {
  reviews: [Review]
}
`, "/project/origin/review.luxo")

	result := analyzeModules(t, []*ast.File{productFile, reviewFile})
	expectError(t, result, "foreign-key field 'Review.productSku' must match primary key 'Product.sku'")
}

func TestFederationExtendRequiresStoredForeignKey(t *testing.T) {
	const owner = `model Product @noTime { key: Int @id }`
	const notes = `model Note @noTime { id: Int @id reviewId: Int }`
	const aggregates = `model Review @noTime {
  id: Int @id
  notes: [Note]
  val productKey: Int get @count(notes)
}`
	for _, tc := range []struct {
		name, models, extension string
		wantError               bool
	}{
		{"computed without extension", aggregates, "", false},
		{"computed implicit key", aggregates, "reviews: [Review]", true},
		{"computed explicit key", aggregates, "review: Review? @by(key -> productKey)", true},
		{"stored implicit key", "model Review @noTime { id: Int @id productKey: Int }", "reviews: [Review]", false},
		{"stored nullable inherited key", `interface ReviewFields { productKey: Int? @hidden }
model Review : ReviewFields @noTime { id: Int @id }`, "review: Review? @by(key -> productKey)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := notes + "\n" + tc.models
			if tc.extension != "" {
				source += "\nextend Product { " + tc.extension + " }"
			}
			product := parseFileWithName(t, owner, "origin/catalog/product.luxo")
			review := parseFileWithName(t, source, "origin/review/review.luxo")
			result := analyzeModules(t, []*ast.File{product, review})
			if !tc.wantError {
				expectNoErrors(t, result)
				return
			}
			if len(result.Errors) != 1 || result.Errors[0].Pos != review.Extends[0].Fields[0].Pos {
				t.Fatalf("expected one diagnostic on the invalid relation, got %v", result.Errors)
			}
			expectError(t, result, "foreign-key field 'Review.productKey' must be a stored scalar")
		})
	}
}

func TestModuleCommonTypesVisibleEverywhere(t *testing.T) {
	// common/base.luxo defines interface Base
	commonFile := parseFileWithName(t, `
interface Base {
  id: Int
  createdAt: DateTime
}
`, "/project/origin/common/base.luxo")

	// user.luxo uses Base — should be OK without extend
	userFile := parseFileWithName(t, `
model User : Base {
  name: String
}
`, "/project/origin/user.luxo")

	result := analyzeModules(t, []*ast.File{commonFile, userFile})

	// should have no error about Base visibility
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "module") && strings.Contains(err.Message, "Base") {
			t.Errorf("unexpected module visibility error: %v", err)
		}
	}
}

func TestModuleSameNameTypeDifferentModules(t *testing.T) {
	// user.luxo defines enum Role
	userFile := parseFileWithName(t, `
enum Role {
  USER
  ADMIN
}
`, "/project/origin/user.luxo")

	// post.luxo also defines enum Role — should ERROR (cross-module duplicate)
	postFile := parseFileWithName(t, `
enum Role {
  AUTHOR
  EDITOR
}
`, "/project/origin/post.luxo")

	result := analyzeModules(t, []*ast.File{userFile, postFile})

	// should have error about duplicate type across modules
	found := false
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "Role") && strings.Contains(err.Message, "already declared") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected error about same-named type 'Role' in different modules, got errors: %v", result.Errors)
	}
}

func TestModuleSameModuleTypesVisible(t *testing.T) {
	// post/model.luxo defines model Post and enum PostStatus
	postModelFile := parseFileWithName(t, `
model Post {
  title: String
  status: PostStatus
}
`, "/project/origin/post/model.luxo")

	// post/enums.luxo defines PostStatus — same module "post"
	postEnumsFile := parseFileWithName(t, `
enum PostStatus {
  DRAFT
  PUBLISHED
}
`, "/project/origin/post/enums.luxo")

	result := analyzeModules(t, []*ast.File{postModelFile, postEnumsFile})

	// should have NO module visibility errors
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "module") {
			t.Errorf("unexpected module visibility error: %v", err)
		}
	}
}

func TestModuleNoModuleIsolationWithAnalyze(t *testing.T) {
	// When using Analyze() (not AnalyzeWithModules), no module isolation is enforced.
	userFile := parseFileWithName(t, `
model User {
  name: String
}

enum Role {
  USER
  ADMIN
}
`, "/project/origin/user.luxo")

	postFile := parseFileWithName(t, `
model Post {
  title: String
  authorRole: Role
}
`, "/project/origin/post.luxo")

	a := New()
	result := a.Analyze([]*ast.File{userFile, postFile})

	// no module errors because Analyze doesn't enforce modules
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "module") {
			t.Errorf("unexpected module error with Analyze(): %v", err)
		}
	}
}

func TestModuleExtendVisibilityForApiReturnType(t *testing.T) {
	// user.luxo defines model User
	userFile := parseFileWithName(t, `
model User {
  id: Int @id
  name: String
}
`, "/project/origin/user.luxo")

	// post.luxo uses User as API return type — needs extend
	postFile := parseFileWithName(t, `
model Post {
  title: String
}

extend User {
  name: String
}

api getPostAuthor(userId: Int): User? {
  return User.load(userId)
}
`, "/project/origin/post.luxo")

	result := analyzeModules(t, []*ast.File{userFile, postFile})

	// User is made visible by extend — no module visibility error
	expectNoErrors(t, result)
}

func TestModuleCrossModuleWithoutExtendError(t *testing.T) {
	// user.luxo defines model User
	userFile := parseFileWithName(t, `
model User {
  name: String
}
`, "/project/origin/user.luxo")

	// post.luxo references User without extend — ERROR
	postFile := parseFileWithName(t, `
api getAuthor(postId: Int): User {
  return find(User, id: postId)
}
`, "/project/origin/post.luxo")

	result := analyzeModules(t, []*ast.File{userFile, postFile})

	found := false
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "User") && strings.Contains(err.Message, "extend") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected error about 'User' requiring extend, got errors: %v", result.Errors)
	}
}

func TestBuildFileModuleMap(t *testing.T) {
	files := []*ast.File{
		{Name: "/project/origin/user.luxo"},
		{Name: "/project/origin/post/model.luxo"},
		{Name: "/project/origin/common/base.luxo"},
	}
	m := BuildFileModuleMap(files)

	if m["/project/origin/user.luxo"].Name != "user" {
		t.Errorf("expected module 'user', got %q", m["/project/origin/user.luxo"].Name)
	}
	if m["/project/origin/post/model.luxo"].Name != "post" {
		t.Errorf("expected module 'post', got %q", m["/project/origin/post/model.luxo"].Name)
	}
	if !m["/project/origin/common/base.luxo"].IsCommon {
		t.Error("expected IsCommon=true for common module")
	}
}

func TestModuleFnParamCrossRef(t *testing.T) {
	// fn using a type from another module without extend → error
	fileA := parseFileWithName(t, `model User { id: Int }`, "origin/user.luxo")
	fileB := parseFileWithName(t, `fn doSomething(user: User): String { return "" }`, "origin/post.luxo")

	a := New()
	result := a.AnalyzeWithModules([]*ast.File{fileA, fileB})
	found := false
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "User") {
			found = true
		}
	}
	if !found {
		t.Error("expected error for fn using User without extend")
	}
}

func TestModuleEventParamCrossRef(t *testing.T) {
	fileA := parseFileWithName(t, `model Order { id: Int }`, "origin/order.luxo")
	fileB := parseFileWithName(t, `event OrderCreated(order: Order)`, "origin/user.luxo")

	a := New()
	result := a.AnalyzeWithModules([]*ast.File{fileA, fileB})
	found := false
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "Order") {
			found = true
		}
	}
	if !found {
		t.Error("expected error for event using Order without extend")
	}
}

func TestModuleExtendMakesTypeVisibleForFn(t *testing.T) {
	fileA := parseFileWithName(t, `model User { id: Int }`, "origin/user.luxo")
	fileB := parseFileWithName(t, `
extend User { id: Int }
fn getUser(id: Int): User { return nil }
`, "origin/post.luxo")

	a := New()
	result := a.AnalyzeWithModules([]*ast.File{fileA, fileB})
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "User") && strings.Contains(e.Message, "not visible") {
			t.Errorf("User should be visible via extend: %s", e.Message)
		}
	}
}

func TestModuleNilTypeRefDoesNotPanic(t *testing.T) {
	// Field with nil type should not cause panic in visibility check
	fileA := parseFileWithName(t, `model User { id: Int }`, "origin/user.luxo")
	a := New()
	result := a.AnalyzeWithModules([]*ast.File{fileA})
	_ = result // just ensure no panic
}

// ========== load + Cross-Module Restriction Tests ==========

func TestCrossModuleLoadAllowed(t *testing.T) {
	fileUser := parseFileWithName(t, `
model User {
	id: Int
	phone: String
}
`, "origin/user.luxo")

	filePost := parseFileWithName(t, `
model Post {
	id: Int
	userId: Int
}

extend User {
	phone: String
}

api getAuthorPhone(postId: Int): String {
	val post = Post.find(postId)
	val author = User.load(post.userId)
	return author.phone
}
`, "origin/post.luxo")

	result := analyzeModules(t, []*ast.File{fileUser, filePost})
	for _, e := range result.Errors {
		// load should be allowed, no errors about "can only use load"
		if strings.Contains(e.Message, "can only use 'load'") {
			t.Errorf("unexpected error: %s", e.Message)
		}
	}
}

func TestNamedLoadValidatesLookupFields(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int
  email: String
  active: Boolean
}
api byEmail(email: String): [User] {
  User.load(email: email)
}
api unknown(email: String): [User] {
  User.load(missing: email)
}
api mismatch(id: Int): [User] {
  User.load(email: id)
}
api unsupported(active: Boolean): [User] {
  User.load(active: active)
}
`)
	expectError(t, result, "model 'User' has no load field 'missing'")
	expectError(t, result, "load field 'email' expects 'String', got 'Int'")
	expectError(t, result, "load field 'active' must be Int, String, or UUID")
}

func TestNamedLoadRejectsDuplicateAndMixedArguments(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int
  email: String
}
api duplicate(email: String): [User] {
  User.load(email: email, email: email)
}
api mixed(id: Int, email: String): [User] {
  User.load(id, email: email)
}
`)
	expectError(t, result, "duplicate load field 'email'")
	expectError(t, result, "cannot mix positional and named arguments")
}

func TestCrossModuleNamedLoadRequiresVisibleField(t *testing.T) {
	owner := parseFileWithName(t, `
model User {
  id: Int
  email: String
  name: String
}
`, "origin/user.luxo")
	caller := parseFileWithName(t, `
extend User { name: String }
api lookup(email: String): [User] {
  User.load(email: email)
}
`, "origin/post.luxo")
	result := analyzeModules(t, []*ast.File{owner, caller})
	expectError(t, result, "load field 'email' not declared in extend User")
}

func TestCrossModuleFindForbidden(t *testing.T) {
	fileUser := parseFileWithName(t, `
model User {
	id: Int
	phone: String
}
`, "origin/user.luxo")

	filePost := parseFileWithName(t, `
model Post {
	id: Int
	userId: Int
}

extend User {
	phone: String
}

api getAuthorPhone(postId: Int): String {
	val post = Post.find(postId)
	val author = User.find(post.userId)
	return author.phone
}
`, "origin/post.luxo")

	result := analyzeModules(t, []*ast.File{fileUser, filePost})
	found := false
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "can only use 'load'") && strings.Contains(e.Message, "'find'") {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected error: cross-module model 'User' can only use 'load', not 'find'")
	}
}

func TestCrossModuleFieldVisibility(t *testing.T) {
	fileUser := parseFileWithName(t, `
model User {
	id: Int
	phone: String
	email: String
}
`, "origin/user.luxo")

	filePost := parseFileWithName(t, `
model Post {
	id: Int
	userId: Int
}

extend User {
	phone: String
}

api getAuthorEmail(postId: Int): String {
	val post = Post.find(postId)
	val author = User.load(post.userId)
	return author.email
}
`, "origin/post.luxo")

	result := analyzeModules(t, []*ast.File{fileUser, filePost})
	found := false
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "not declared in extend") && strings.Contains(e.Message, "email") {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected error: field 'email' not declared in extend User")
	}
}

func TestCrossModuleExtendFieldAccessAllowed(t *testing.T) {
	fileUser := parseFileWithName(t, `
model User {
	id: Int
	phone: String
	email: String
}
`, "origin/user.luxo")

	filePost := parseFileWithName(t, `
model Post {
	id: Int
	userId: Int
}

extend User {
	phone: String
	email: String
}

api getAuthorInfo(postId: Int): String {
	val post = Post.find(postId)
	val author = User.load(post.userId)
	return author.phone
}
`, "origin/post.luxo")

	result := analyzeModules(t, []*ast.File{fileUser, filePost})
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "not declared in extend") {
			t.Errorf("unexpected extend field error: %s", e.Message)
		}
	}
}

func TestCrossModuleScalarExtensionRequiresResolverModel(t *testing.T) {
	owner := parseFileWithName(t, `
model User {
	id: Int @id
	name: String
}
`, "origin/user.luxo")
	extension := parseFileWithName(t, `
extend User {
	postCount: Int
}
`, "origin/post.luxo")

	result := analyzeModules(t, []*ast.File{owner, extension})
	expectError(t, result, "scalar field 'User.postCount' has no federation resolver")
}

func TestCrossModuleProjectionMustMatchOwnerFieldType(t *testing.T) {
	owner := parseFileWithName(t, `
model User {
	id: Int @id
	email: String
}
`, "origin/user.luxo")
	projection := parseFileWithName(t, `
extend User {
	email: Int
}
`, "origin/post.luxo")

	result := analyzeModules(t, []*ast.File{owner, projection})
	expectError(t, result, "must match owner type 'String'")
}

func TestSameModuleFindAllowed(t *testing.T) {
	// Same-module model operations should not be restricted
	fileUser := parseFileWithName(t, `
model User {
	id: Int
	name: String
}

api getUser(id: Int): User {
	return User.find(id)
}
`, "origin/user.luxo")

	result := analyzeModules(t, []*ast.File{fileUser})
	for _, e := range result.Errors {
		if strings.Contains(e.Message, "can only use 'load'") {
			t.Errorf("same-module find should be allowed: %s", e.Message)
		}
	}
}

func TestInheritedStorageValidationAcrossModules(t *testing.T) {
	for _, reversed := range []bool{false, true} {
		common := parseFileWithName(t, `type Detail { level: Int }
 type Base { detail: Detail }`, "origin/common/types.luxo")
		model := parseFileWithName(t, `model Record : Base { id: Int @id }`, "origin/record/main.luxo")
		files := []*ast.File{common, model}
		if reversed {
			files[0], files[1] = files[1], files[0]
		}
		expectError(t, analyzeModules(t, files), "has no database mapping")
	}
}

func TestUnsupportedColumnTypeDirectives(t *testing.T) {
	for _, sample := range []struct{ field, hint string }{
		{"code: String @length(26)", "use String @varchar(n)"},
		{"key: String? @uuid", "use the UUID type"},
		{"keys: [String] @uuid", "use the UUID type"},
	} {
		t.Run(sample.field, func(t *testing.T) {
			file := parseFileWithName(t, "model Record @noTime { "+sample.field+" }", "origin/record/main.luxo")
			position := file.Models[0].Fields[0].Directives[0].Pos
			result := analyzeModules(t, []*ast.File{file})
			if len(result.Errors) != 1 || result.Errors[0].Pos != position {
				t.Fatalf("expected one diagnostic at %v, got %v", position, result.Errors)
			}
			expectError(t, result, sample.hint)
		})
	}
}

func TestUnsupportedColumnTypeDirectiveOnInheritedField(t *testing.T) {
	common := parseFileWithName(t, `interface RecordFields { code: String @length(26) }
type AliasFields { key: String @uuid }`, "origin/common/types.luxo")
	model := parseFileWithName(t, `model Record : RecordFields, AliasFields @noTime { id: Int @id }`, "origin/record/main.luxo")
	result := analyzeModules(t, []*ast.File{model, common})
	if len(result.Errors) != 2 {
		t.Fatalf("expected both inherited column diagnostics, got %v", result.Errors)
	}
	for _, position := range []int{common.Interfaces[0].Fields[0].Directives[0].Pos.Offset, common.Types[0].Fields[0].Directives[0].Pos.Offset} {
		found := false
		for _, diagnostic := range result.Errors {
			found = found || (diagnostic.Pos.File == common.Name && diagnostic.Pos.Offset == position)
		}
		if !found {
			t.Errorf("missing inherited directive diagnostic at offset %d in %s", position, common.Name)
		}
	}
}

func TestProjectionOnlyIndexDirectives(t *testing.T) {
	owner := parseFileWithName(t, `model Account @noTime { id: Int @id email: String changedAt: DateTime }`, "origin/accounts/model.luxo")
	consumer := parseFileWithName(t, `extend Account { email: String @index @unique @length(40) @uuid changedAt: DateTime @brin }`, "origin/reader/api.luxo")
	directives := []string{"@index", "@unique", "@brin", "@length", "@uuid"}
	for _, moduleIsolation := range []bool{false, true} {
		result := AnalyzeWithOptions([]*ast.File{consumer, owner}, Options{ModuleIsolation: moduleIsolation})
		if len(result.Errors) != len(directives) {
			t.Fatalf("module isolation %t: expected diagnostics for %v, got %v", moduleIsolation, directives, result.Errors)
		}
		for _, directive := range directives[:3] {
			expectError(t, result, directive+" cannot be declared on extend field 'Account.")
		}
		expectError(t, result, "@length has no effect")
		expectError(t, result, "@uuid has no effect")
		for _, diagnostic := range result.Errors {
			if diagnostic.Pos.File != consumer.Name || !strings.Contains(diagnostic.Message, "owning model") {
				t.Errorf("expected a diagnostic in %s with an owning model hint, got %v", consumer.Name, diagnostic)
			}
		}
	}
}

func TestCrossModuleLoadUsesInheritedPrimaryKey(t *testing.T) {
	owner := parseFileWithName(t, `model Base @noTime { key: UUID @id } model Product : Base @noTime { name: String }`, "origin/catalog/model.luxo")
	for _, sample := range []struct {
		keyType string
		valid   bool
	}{{"UUID", true}, {"Int", false}} {
		consumer := parseFileWithName(t, "extend Product { name: String } api lookup(key: "+sample.keyType+"): Product? { return Product.load(key) }", "origin/client/api.luxo")
		result := analyzeModules(t, []*ast.File{owner, consumer})
		if sample.valid {
			expectNoErrors(t, result)
		} else {
			expectError(t, result, "load key expects 'UUID', got 'Int'")
		}
	}
}

func TestFederationUsesInheritedPrimaryKey(t *testing.T) {
	owner := parseFileWithName(t, `model Base @noTime { key: String @id } model Product : Base @noTime { name: String }`, "origin/catalog/model.luxo")
	consumer := parseFileWithName(t, `model Review @noTime { id: Int @id productKey: String }
extend Product { reviews: [Review] @by(key -> productKey) }`, "origin/review/model.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{owner, consumer}))
}

func TestFederationRequiresUnmodifiedPrimaryKey(t *testing.T) {
	for _, directive := range []string{"@hidden", "@internal", "@mask", "@transform { it.trim() }"} {
		t.Run(directive, func(t *testing.T) {
			model := `model Base @noTime { key: String @id ` + directive + ` }
model Product : Base @noTime { id: String name: String }`
			for _, source := range []string{
				`model Review @noTime { productKey: String } extend Product { id: String reviews: [Review] }`,
				`model Review @noTime { code: String } extend Product { review: Review? @by(key -> code) }`,
				`extend Product { name: String } api read(key: String): Product? { return Product.load(key) }`,
			} {
				owner := parseFileWithName(t, model, "origin/catalog/model.luxo")
				consumer := parseFileWithName(t, source, "origin/review/model.luxo")
				expectError(t, analyzeModules(t, []*ast.File{owner, consumer}), "federation primary key 'Product.key'")
			}
			owner := parseFileWithName(t, `model Product @noTime { key: String @id name: String }`, "origin/catalog/model.luxo")
			consumer := parseFileWithName(t, `extend Product { key: String `+directive+` name: String }
api read(key: String): Product? { return Product.load(key) }`, "origin/review/model.luxo")
			expectError(t, analyzeModules(t, []*ast.File{owner, consumer}), "federation primary key 'Product.key'")
		})
	}
}

func TestFederationProjectionCannotReassignPrimaryKey(t *testing.T) {
	for _, directive := range []string{"@id", "@serial"} {
		owner := parseFileWithName(t, `model Product @noTime { key: String @id id: Int }`, "origin/catalog/model.luxo")
		consumer := parseFileWithName(t, `extend Product { id: Int `+directive+` }`, "origin/review/model.luxo")
		expectError(t, analyzeModules(t, []*ast.File{owner, consumer}), "projection 'Product.id' cannot declare a different primary key")
	}
}

func TestFederationAllowsPrivateLocalKeys(t *testing.T) {
	owner := parseFileWithName(t, `model Product @noTime { key: String @id id: String @hidden }`, "origin/catalog/model.luxo")
	consumer := parseFileWithName(t, `model Review @noTime { id: Int @id @internal productKey: String @hidden }
extend Product { reviews: [Review] }`, "origin/review/model.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{owner, consumer}))
}

func TestStandaloneAnalysisOnlyPromotesSameModuleRelations(t *testing.T) {
	for _, extension := range []string{"notes", "tags"} {
		t.Run(extension, func(t *testing.T) {
			files := []*ast.File{
				parseFileWithName(t, `model Note @noTime { id: Int @id }`, "origin/notes/main.luxo"),
				parseFileWithName(t, `model Tag @noTime { id: Int @id noteId: Int }`, "origin/tags/main.luxo"),
				parseFileWithName(t, `extend Note { tags: [Tag] }`, "origin/"+extension+"/links.luxo"),
			}
			result := Analyze(files)
			expectNoErrors(t, result)
			if result.Types["Note"].LookupField("tags") != nil || len(result.Files[0].Models[0].Fields) != 1 {
				t.Fatal("cross-module extension changed the owning model")
			}
		})
	}
}

func TestStandaloneLocalExtensionChecksRelationOnce(t *testing.T) {
	links := parseFileWithName(t, `extend Note { tags: [Tag] @index }`, "origin/notes/link.luxo")
	models := parseFileWithName(t, `model Note @noTime { id: Int @id }
model Tag @noTime { id: Int @id noteId: Int }`, "origin/notes/models.luxo")
	result := Analyze([]*ast.File{links, models})
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "@index cannot be applied to relation") {
		t.Fatalf("expected a single relation diagnostic: %v", result.Errors)
	}
}

func TestStandaloneExtensionCannotPromoteUsingDiagnosticFile(t *testing.T) {
	models := parseFileWithName(t, `model Note @noTime { id: Int @id }`, "origin/notes/original.luxo")
	models.Name = "origin/products/models.luxo"
	target := parseFileWithName(t, `model Tag @noTime { id: Int @id noteId: Int }`, "origin/products/tag.luxo")
	links := parseFileWithName(t, `extend Note { tags: [Tag] }`, "origin/notes/links.luxo")
	result := Analyze([]*ast.File{links, models, target})
	expectNoErrors(t, result)
	if result.Types["Note"].LookupField("tags") != nil || result.Files[1] != models {
		t.Fatal("a diagnostic path turned a foreign extension into an owned relation")
	}
}

func TestLocalExtensionUsesDeclarationIdentity(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		for _, projection := range []bool{false, true} {
			existing := ""
			if projection {
				existing = " tags: [Tag]"
			}
			models := parseFileWithName(t, `model Note @noTime { id: Int @id`+existing+` }
model Tag @noTime { id: Int @id noteId: Int }`, "origin/notes/models.luxo")
			links := parseFileWithName(t, `extend Note { tags: [Tag] @index }`, "origin/notes/links.luxo")
			field := links.Extends[0].Fields[0]
			if projection {
				field.Pos = models.Models[0].Fields[1].Pos
			} else {
				field.Pos.File = ""
			}
			result := AnalyzeWithOptions([]*ast.File{links, models}, Options{ModuleIsolation: isolated})
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "@index cannot be applied to relation") {
				t.Errorf("isolated=%t projection=%t: expected one diagnostic, got %v", isolated, projection, result.Errors)
			}
		}
	}
}

func TestStandaloneExtensionKeepsProjectionAndPromotionSeparate(t *testing.T) {
	models := parseFileWithName(t, `model Note @noTime { id: Int @id tags: [Tag] }
model Tag @noTime { id: Int @id noteId: Int }`, "origin/notes/models.luxo")
	project := parseFileWithName(t, `extend Note { id: Int tags: [Tag] @index }`, "origin/notes/project.luxo")
	links := parseFileWithName(t, `extend Note { related: [Tag] @by(id -> noteId) }`, "origin/notes/links.luxo")
	external := parseFileWithName(t, `extend Note { related: [Tag] @index }`, "origin/other/links.luxo")
	result := Analyze([]*ast.File{external, links, models, project})
	if len(result.Errors) != 2 || result.Types["Note"].LookupField("related") == nil {
		t.Fatalf("expected invalid projections without losing the declared relation: %v", result.Errors)
	}
	expectError(t, result, "@index cannot be applied to relation 'Note.tags'")
	expectError(t, result, "@index cannot be applied to relation 'Note.related'")
}

func TestLocalExtensionsResolveOnOwnerWithoutMutatingSource(t *testing.T) {
	models := parseFileWithName(t, `
model Base @noTime { sku: String @id }
model Product : Base @noTime { id: Int ownerKey: Int }
model Review @noTime { id: Int @id productSku: String }
model User @noTime { key: Int @id name: String }`, "origin/catalog/model.luxo")
	relations := parseFileWithName(t, `
extend Product { id: Int sku: String reviews: [Review] }
api reviews(sku: String): [Review] { return Product.find(sku).reviews }`, "origin/catalog/reviews.luxo")
	author := parseFileWithName(t, `
extend Product { owner: User @by(ownerKey -> key) }
api author(sku: String): String { return Product.find(sku).owner.name }`, "origin/catalog/owner.luxo")
	result := analyzeModules(t, []*ast.File{relations, models, author})
	expectNoErrors(t, result)
	model := result.Files[1].Models[1]
	if len(model.Fields) != 5 || result.Types["Product"].LookupField("reviews") == nil || result.Types["Product"].LookupField("owner") == nil {
		t.Fatal("local extensions were not merged into the effective model")
	}
	if len(models.Models[1].Fields) != 2 || len(relations.Extends[0].Fields) != 3 {
		t.Fatal("local extension rewrote source declarations")
	}
}

func TestExtensionConflictsUseModuleScope(t *testing.T) {
	const model = `model Product @noTime { key: Int @id name: String }`
	const projection = `extend Product { name: String }`
	for _, module := range []string{"catalog", "orders"} {
		t.Run(module, func(t *testing.T) {
			owner := parseFileWithName(t, model, "origin/catalog/product.luxo")
			project := parseFileWithName(t, projection, "origin/"+module+"/one.luxo")
			foreign := parseFileWithName(t, projection, "origin/inventory/one.luxo")
			expectNoErrors(t, analyzeModules(t, []*ast.File{owner, project, foreign}))
			duplicate := parseFileWithName(t, projection, "origin/"+module+"/two.luxo")
			result := analyzeModules(t, []*ast.File{owner, project, duplicate})
			expectError(t, result, "extend field 'Product.name' conflicts")
			expectError(t, result, project.Name)
		})
	}
}

func TestLocalExtensionProjectionUsesExistingRelationOnce(t *testing.T) {
	owner := parseFileWithName(t, `model Product @noTime { key: Int @id reviews: [Review] }
model Review @noTime { id: Int @id productKey: Int }`, "origin/catalog/products.luxo")
	projection := parseFileWithName(t, `extend Product { key: Int reviews: [Review] }`, "origin/catalog/project.luxo")
	consumer := parseFileWithName(t, `extend Product { key: Int }`, "origin/other/project.luxo")
	result := analyzeModules(t, []*ast.File{owner, projection, consumer})
	expectNoErrors(t, result)
	if result.Files[0] != owner || len(owner.Models[0].Fields) != 2 {
		t.Fatal("a projection changed the effective owner")
	}
}

func TestInheritedLocalExtensionProjectionsPreserveRelationDeclarations(t *testing.T) {
	const ancestors = `
model Root @noTime { id: Int @id oldKey: Int }
model Alternate @noTime { alternateKey: Int }
model Tag @noTime { id: Int @id noteId: Int alternateId: Int entryId: Int rootId: Int middleId: Int }
model Label @noTime { id: Int @id entryId: Int }
interface Description { description: String }
extend Root { tags: [Tag] %s }
extend Alternate {
  tags: [Tag] @by(alternateKey -> alternateId)
  secondary: [Tag] @by(alternateKey -> alternateId)
}
`
	const descendants = `
model Entry : Middle, Alternate, Description @noTime { name: String }
model Middle : Root @noTime { summary: String }
extend Entry {
  tags: [Tag] %s
  secondary: [Tag]
  description: String
  labels: [Label] @by(id -> entryId)
}
`
	for _, sample := range []struct{ name, owner, projection string }{
		{"omitted", "@by(oldKey -> noteId)", ""},
		{"matching", "@by(oldKey -> noteId)", "@by(oldKey -> noteId)"},
		{"implicit owner", "", ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			for _, isolated := range []bool{false, true} {
				for _, split := range []bool{false, true} {
					for _, descendantsFirst := range []bool{false, true} {
						before := fmt.Sprintf(ancestors, sample.owner)
						after := fmt.Sprintf(descendants, sample.projection)
						if descendantsFirst {
							before, after = after, before
						}
						input := []*ast.File{parseFileWithName(t, before+after, "origin/notes/all.luxo")}
						if split {
							input = []*ast.File{
								parseFileWithName(t, before, "origin/notes/first.luxo"),
								parseFileWithName(t, after, "origin/notes/second.luxo"),
							}
						}
						result := AnalyzeWithOptions(input, Options{ModuleIsolation: isolated})
						expectNoErrors(t, result)
						model := func(name string) *ast.ModelDecl {
							for _, file := range result.Files {
								for _, declaration := range file.Models {
									if declaration.Name == name {
										return declaration
									}
								}
							}
							t.Fatalf("missing model %s", name)
							return nil
						}
						entry := model("Entry")
						if findModelField(entry, "tags") != findModelField(model("Root"), "tags") ||
							findModelField(entry, "secondary") != findModelField(model("Alternate"), "secondary") ||
							findModelField(entry, "labels") == nil {
							t.Fatalf("split=%t descendantsFirst=%t isolated=%t: extension replaced an inherited relation or lost a new one", split, descendantsFirst, isolated)
						}
						for _, file := range input {
							for _, declaration := range file.Models {
								if declaration.Name == "Entry" && len(declaration.Fields) != 1 {
									t.Fatal("extension rewrote the source model")
								}
							}
						}
					}
				}
			}
		})
	}
}

func TestLocalProjectionLeavesViaOnOwningModel(t *testing.T) {
	for _, via := range []string{"memberships.team", "memberships.user"} {
		input := parseFileWithName(t, viaFixture+"\nextend User { teams: [Team] @via("+via+") }", "origin/teams/main.luxo")
		expectError(t, AnalyzeModules([]*ast.File{input}), "@via is allowed only on a model")
	}
}

func TestLocalProjectionCannotSilentlyReplaceRelationKeys(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		for _, source := range []string{
			`model Note @noTime { id: Int @id code: Int tags: [Tag] @by(code -> noteId) }
extend Note { tags: [Tag] @by(id -> otherId) }`,
			`model Note @noTime { id: Int @id tags: [Tag] }
extend Note { tags: [Tag] @by(id -> otherId) }`,
			`model Note : Base @noTime { title: String }
extend Note { tags: [Tag] @by(id -> otherId) }
model Base @noTime { id: Int @id code: Int }
extend Base { tags: [Tag] @by(code -> noteId) }`,
		} {
			input := parseFileWithName(t, source+"\nmodel Tag @noTime { id: Int @id noteId: Int otherId: Int }", "origin/notes/model.luxo")
			result := AnalyzeWithOptions([]*ast.File{input}, Options{ModuleIsolation: isolated})
			expectError(t, result, "projection 'Note.tags' cannot change")
		}
	}
}

func TestInheritedLocalExtensionCycleStillReportsInheritanceError(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		input := parseFileWithName(t, `
model Child : Parent @noTime { id: Int @id }
model Parent : Child @noTime { marker: Int }
model Tag @noTime { id: Int @id childId: Int }
extend Child { tags: [Tag] @by(id -> childId) }
extend Parent { tags: [Tag] @by(id -> childId) }
`, "origin/notes/all.luxo")
		result := AnalyzeWithOptions([]*ast.File{input}, Options{ModuleIsolation: isolated})
		expectError(t, result, "inheritance cycle")
		if len(input.Models[0].Fields) != 1 || len(input.Models[1].Fields) != 1 {
			t.Fatal("cyclic extensions changed the source models")
		}
	}
}

func TestInheritedLocalExtensionRepeatedProjectionStillConflicts(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		models := parseFileWithName(t, `
model Note : Base @noTime { summary: String }
model Base @noTime { id: Int @id oldKey: Int }
model Tag @noTime { id: Int @id noteId: Int }
extend Base { tags: [Tag] @by(oldKey -> noteId) }
`, "origin/notes/models.luxo")
		first := parseFileWithName(t, "extend Note { tags: [Tag] }", "origin/notes/first.luxo")
		second := parseFileWithName(t, "extend Note { tags: [Tag] @by(id -> noteId) }", "origin/notes/second.luxo")
		result := AnalyzeWithOptions([]*ast.File{first, models, second}, Options{ModuleIsolation: isolated})
		expectError(t, result, "extend field 'Note.tags' conflicts with previous declaration")
		expectError(t, result, first.Name)
	}
}

func TestLocalProjectionPreservesOwnerDeclaration(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{"memo: String", "owning model"},
		{"key: Int @serial", "owning model"},
		{"note: String @id", "owning model"},
		{"note: Int", "must match owner type"},
		{"note: String?", "must match owner type"},
		{"key: Int @id note: String", ""},
	} {
		t.Run(tc.field, func(t *testing.T) {
			models := parseFileWithName(t, `model Report @noTime { key: Int @id note: String }`, "origin/reports/model.luxo")
			extension := parseFileWithName(t, "extend Report { "+tc.field+" }", "origin/reports/summary.luxo")
			result := analyzeModules(t, []*ast.File{extension, models})
			if tc.want == "" {
				expectNoErrors(t, result)
				return
			}
			expectError(t, result, tc.want)
		})
	}
}

func TestLocalExtensionRelationsValidateKeysAndConflicts(t *testing.T) {
	for _, tc := range []struct{ extra, want string }{
		{`extend Product { reviews: [Review] @by(key -> missing) }`, "requires existing keys"},
		{`extend Product { reviews: [Review] }`, "requires matching stored"},
		{`extend Product { reviews: [Review] @by(key -> sku) }`, "duplicate field"},
	} {
		models := parseFileWithName(t, `model Product @noTime { key: String @id }
model Review @noTime { id: Int @id sku: String productKey: Int }`, "origin/catalog/model.luxo")
		fields := parseFileWithName(t, tc.extra, "origin/catalog/extension.luxo")
		files := []*ast.File{models, fields}
		if tc.want == "duplicate field" {
			files = append(files, parseFileWithName(t, tc.extra, "origin/catalog/duplicate.luxo"))
		}
		expectError(t, analyzeModules(t, files), tc.want)
	}
}
