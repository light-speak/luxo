package semantic

import (
	"path/filepath"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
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
	end := i + len(marker)
	// In .../origin/origin/name.luxo the second origin is a legal
	// directory module. Keep it in the path, just like the CLI does.
	if strings.HasSuffix(clean[:i], marker) && !strings.Contains(clean[end+1:], "/") {
		end = i
	}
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

// A project and a directory module may both be named origin. Keep the
// editor's resolved source root alongside the analysis, without doing I/O
// in the compiler or changing absolute diagnostic positions.
type sourceRoot struct{ prefix string }

func newSourceRoot(directory string) *sourceRoot {
	if directory == "" {
		return nil
	}
	return &sourceRoot{prefix: filepath.ToSlash(filepath.Clean(directory)) + "/"}
}

func (root *sourceRoot) module(filename string) ModuleInfo {
	if root != nil {
		if rel, ok := strings.CutPrefix(filepath.ToSlash(filepath.Clean(filename)), root.prefix); ok {
			return relativeModule(rel)
		}
	}
	return fileModuleInfo(filename)
}

// ModuleForFile uses the same source root as the completed analysis.
// Partial editor queries can have no analysis yet.
func (r *Result) ModuleForFile(filename string) ModuleInfo {
	if r == nil {
		return fileModuleInfo(filename)
	}
	return r.sourceRoot.module(filename)
}

// BuildFileModuleMap creates a FileModuleMap from a list of AST files.
func BuildFileModuleMap(files []*ast.File) FileModuleMap {
	return (*sourceRoot)(nil).modules(files)
}

func (root *sourceRoot) modules(files []*ast.File) FileModuleMap {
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
