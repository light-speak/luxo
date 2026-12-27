package inferred

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

type extensionPosition struct{ file, declaration int }
type extensionScope struct{ module, model string }
type extensionGroup struct {
	first       extensionPosition
	declaration *ast.ExtendDecl
	merged      bool
}

// MergeModuleExtensions preserves source ASTs and combines only same-service projections.
func MergeModuleExtensions(files []*ast.File, moduleName func(string) string) []*ast.File {
	count := 0
	for _, file := range files {
		count += len(file.Extends)
	}
	if count < 2 {
		return files
	}
	groups := make(map[extensionScope]extensionGroup, count)
	var skipped map[extensionPosition]bool
	for fi, file := range files {
		if len(file.Extends) == 0 {
			continue
		}
		module := moduleName(file.Name)
		for ei, extension := range file.Extends {
			key := extensionScope{module, extension.Name}
			position := extensionPosition{fi, ei}
			group, found := groups[key]
			if !found {
				groups[key] = extensionGroup{first: position, declaration: extension}
				continue
			}
			if !group.merged {
				copy := *group.declaration
				copy.Fields = slices.Clone(copy.Fields)
				group.declaration = &copy
				group.merged = true
				groups[key] = group
			}
			group.declaration.Fields = append(group.declaration.Fields, extension.Fields...)
			if skipped == nil {
				skipped = make(map[extensionPosition]bool)
			}
			skipped[position] = true
		}
	}
	if len(skipped) == 0 {
		return files
	}
	output := slices.Clone(files)
	for fi, file := range files {
		extensions, changed := mergedFileExtensions(fi, file, moduleName(file.Name), groups, skipped)
		if changed {
			copy := *file
			copy.Extends = extensions
			output[fi] = &copy
		}
	}
	return output
}

func mergedFileExtensions(fi int, file *ast.File, module string, groups map[extensionScope]extensionGroup, skipped map[extensionPosition]bool) ([]*ast.ExtendDecl, bool) {
	var output []*ast.ExtendDecl
	changed := false
	for ei, extension := range file.Extends {
		position := extensionPosition{fi, ei}
		group := groups[extensionScope{module, extension.Name}]
		omit := skipped[position]
		replace := group.merged && group.first == position
		if !changed && (omit || replace) {
			output = append(make([]*ast.ExtendDecl, 0, len(file.Extends)), file.Extends[:ei]...)
			changed = true
		}
		if !changed {
			continue
		}
		if omit {
			continue
		}
		if replace {
			extension = group.declaration
		}
		output = append(output, extension)
	}
	return output, changed
}
