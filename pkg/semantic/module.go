package semantic

import (
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// ModuleInfo describes which module a file belongs to.
type ModuleInfo struct {
	// Name is the module name, e.g. "user", "post", "common".
	Name string
	// IsCommon is true for the special common/ module whose types are globally visible.
	IsCommon bool
}

// FileModuleMap maps file names (as set in ast.File.Name) to their module info.
type FileModuleMap map[string]*ModuleInfo

// FileToModule derives the module name from a file path.
// Rules:
//   - origin/user.luxo → module "user"
//   - origin/post/model.luxo → module "post"
//   - origin/common/base.luxo → module "common" (IsCommon = true)
//   - notes/main.luxo → module "notes" (relative to the source root)
//   - absolute path outside origin/ → filename stem
func FileToModule(filename string) *ModuleInfo {
	info := fileModuleInfo(filename)
	return &info
}

// OriginDirectory returns the slash-delimited source directory, if present.
// Use the same lexical root for module analysis, editor files and synthetic types.
func OriginDirectory(filename string) string {
	root, _ := splitOrigin(filepath.ToSlash(filepath.Clean(filename)))
	return root
}

func splitOrigin(clean string) (root, relative string) {
	if rel, ok := strings.CutPrefix(clean, "origin/"); ok {
		return "origin", rel
	}
	const marker = "/origin"
	i := strings.LastIndex(clean, marker+"/")
	if i < 0 {
		return "", clean
	}
	// Without an explicit project root, the first adjacent origin directory
	// is the source root. Descending into a module cannot change its owner.
	for strings.HasSuffix(clean[:i], marker) {
		i -= len(marker)
	}
	end := i + len(marker)
	return clean[:end], clean[end+1:]
}

func fileModuleInfo(filename string) ModuleInfo {
	if filename == "" {
		return ModuleInfo{}
	}
	clean := filepath.ToSlash(filepath.Clean(filename))
	root, rel := splitOrigin(clean)
	if root == "" && (strings.HasPrefix(clean, "/") || filepath.IsAbs(clean) || strings.HasPrefix(clean, "../")) {
		// Outside the source tree a stem must not grant common visibility.
		base := filepath.Base(clean)
		return ModuleInfo{Name: strings.TrimSuffix(base, filepath.Ext(base))}
	}
	return relativeModule(rel)
}

func relativeModule(rel string) ModuleInfo {
	name, _, nested := strings.Cut(rel, "/")
	if !nested {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return ModuleInfo{Name: name, IsCommon: name == "common"}
}

// Share one optional record for source-specific bindings. Most analysis
// results and their generated projections need neither of these indexes.
type sourceBindings struct {
	root   sourceRoot
	scopes map[scopeAuthKey]*ast.ScopeDecl
}

func newSourceBindings(root sourceRoot, scopes map[scopeAuthKey]*ast.ScopeDecl) *sourceBindings {
	if root == "" && scopes == nil {
		return nil
	}
	return &sourceBindings{root: root, scopes: scopes}
}

func (r *Result) sourceRoot() sourceRoot {
	if r == nil || r.bindings == nil {
		return ""
	}
	return r.bindings.root
}

// A project and a directory module may both be named origin. Keep the
// editor's resolved source root alongside the analysis, without doing I/O
// in the compiler or changing absolute diagnostic positions.
type sourceRoot string

func newSourceRoot(directory string) sourceRoot {
	if directory == "" {
		return ""
	}
	return sourceRoot(filepath.ToSlash(filepath.Clean(directory)))
}

func (root sourceRoot) module(filename string) ModuleInfo {
	if root != "" {
		if rel, ok := root.relative(filename); ok {
			return relativeModule(rel)
		}
	}
	return fileModuleInfo(filename)
}

func (root sourceRoot) relative(filename string) (string, bool) {
	rel, ok := strings.CutPrefix(filepath.ToSlash(filepath.Clean(filename)), string(root))
	return strings.TrimPrefix(rel, "/"), ok && (strings.HasPrefix(rel, "/") || strings.HasSuffix(string(root), "/"))
}

func (root sourceRoot) projectDirectory(filename string) string {
	if root == "" {
		return OriginDirectory(filename)
	}
	if _, ok := root.relative(filename); ok {
		return string(root)
	}
	return ""
}

func (a *Analyzer) checkModuleAddressCollisions(files []*ast.File, root sourceRoot) {
	// Distinct lowercase ASCII names cannot share an address. One spelling
	// containing ASCII uppercase letters only needs a pass for its lowercase form.
	var mixed string
	for _, file := range files {
		name := a.fileModule(file.Name)
		if name == mixed {
			continue
		}
		uppercase := false
		for i := range len(name) {
			ch := name[i]
			if ch >= utf8.RuneSelf {
				// Unicode lowercase spellings can share an uppercase form.
				a.reportModuleAddressCollisions(files, root)
				return
			}
			if ch >= 'A' && ch <= 'Z' {
				uppercase = true
			}
		}
		if uppercase {
			if mixed != "" {
				a.reportModuleAddressCollisions(files, root)
				return
			}
			mixed = name
		}
	}
	if mixed == "" {
		return
	}
	for _, file := range files {
		name := a.fileModule(file.Name)
		if name != mixed && strings.EqualFold(name, mixed) {
			a.reportModuleAddressCollisions(files, root)
			return
		}
	}
}

func (a *Analyzer) reportModuleAddressCollisions(files []*ast.File, root sourceRoot) {
	type moduleKey struct{ origin, name string }
	type moduleSource struct{ name, file string }
	owners := make(map[moduleKey]moduleSource)
	var reported map[moduleKey]bool
	for _, file := range files {
		origin := root.projectDirectory(file.Name)
		if origin == "" {
			continue
		}
		name := a.fileModule(file.Name)
		address := strings.ToUpper(name)
		key := moduleKey{origin, address}
		first, exists := owners[key]
		if !exists {
			owners[key] = moduleSource{name, file.Name}
			continue
		}
		key.name = name
		if first.name == name || reported[key] {
			continue
		}
		if reported == nil {
			reported = make(map[moduleKey]bool)
		}
		reported[key] = true
		a.addError(token.Position{File: file.Name, Line: 1, Col: 1},
			"modules %[1]q (%[2]s) and %[3]q (%[4]s) use the same RPC address variable %[5]s / 模块 %[1]q（%[2]s）和 %[3]q（%[4]s）使用同一个 RPC 地址变量 %[5]s",
			first.name, first.file, name, file.Name, address+"_SERVICE_ADDR")
	}
}

// ModuleForFile uses the same source root as the completed analysis.
// Partial editor queries can have no analysis yet.
func (r *Result) ModuleForFile(filename string) ModuleInfo {
	return r.sourceRoot().module(filename)
}

// BuildFileModuleMap creates a FileModuleMap from a list of AST files.
func BuildFileModuleMap(files []*ast.File) FileModuleMap {
	return sourceRoot("").modules(files)
}

func (root sourceRoot) modules(files []*ast.File) FileModuleMap {
	m := make(FileModuleMap, len(files))
	for _, f := range files {
		info := root.module(f.Name)
		m[f.Name] = &info
	}
	return m
}

// typeOwnership tracks which module declared each type name.
type typeOwnership struct {
	// typeName → module name
	owners map[string]string
}

func newTypeOwnership() *typeOwnership {
	return &typeOwnership{}
}

// register records that a type was declared in a given module.
func (o *typeOwnership) register(typeName, moduleName string) {
	if o.owners == nil {
		o.owners = make(map[string]string)
	}
	o.owners[typeName] = moduleName
}

// ownerOf returns the module that owns the given type, or "" if unknown (builtin).
func (o *typeOwnership) ownerOf(typeName string) string {
	return o.owners[typeName]
}
