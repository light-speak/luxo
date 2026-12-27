package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Build the same local catalog the handler compiler sees after field
// inheritance and same-service projection merging.
type inferredCatalogs struct {
	files       []*ast.File
	modules     FileModuleMap
	inheritance bool
	checked     bool
	multiple    bool
	byModule    map[string]map[string]*ast.ModelDecl
	grouped     map[string][]*ast.File
}

// A nil result leaves the common single-service index on the analyzer's stack.
func (c *inferredCatalogs) forFile(file *ast.File) map[string]*ast.ModelDecl {
	if !c.checked {
		c.multiple = c.hasMultipleServices()
		c.checked = true
	}
	if !c.multiple {
		return nil
	}
	if c.grouped == nil {
		c.groupFiles()
	}
	module := c.modules[file.Name].Name
	catalog := c.byModule[module]
	if catalog == nil {
		catalog = inferred.Models(c.grouped[module])
		c.byModule[module] = catalog
	}
	return catalog
}

func (c *inferredCatalogs) hasMultipleServices() bool {
	if c.modules == nil || len(c.files) < 2 {
		return false
	}
	first := c.moduleName(c.files[0].Name)
	for _, file := range c.files[1:] {
		if c.moduleName(file.Name) != first {
			return true
		}
	}
	return false
}

func (c *inferredCatalogs) moduleName(name string) string { return c.modules[name].Name }

func (c *inferredCatalogs) effectiveFiles() []*ast.File {
	files := c.files
	if c.inheritance {
		files = inferred.ExpandedFiles(files)
	}
	return inferred.MergeModuleExtensions(files, c.moduleName)
}

func (c *inferredCatalogs) singleServiceModels(direct map[string]*ast.ModelDecl) map[string]*ast.ModelDecl {
	files := c.files
	if c.modules != nil && len(files) > 1 {
		files = c.effectiveFiles()
	}
	if c.inheritance {
		return inferred.Models(files)
	}
	inferred.IndexModelDeclarations(files, direct)
	return direct
}

func (c *inferredCatalogs) groupFiles() {
	files := c.effectiveFiles()
	c.grouped = make(map[string][]*ast.File)
	for _, file := range files {
		module := c.moduleName(file.Name)
		c.grouped[module] = append(c.grouped[module], file)
	}
	c.byModule = make(map[string]map[string]*ast.ModelDecl, len(c.grouped))
}
