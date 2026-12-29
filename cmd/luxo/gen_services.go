package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
)

// Go rejects imports that differ only in case, even on case-sensitive disks.
// Preserve the package directory a handwritten resolver already imports.
func projectServiceLayout(root *os.Root, modules map[string][]*ast.File) (*codegen.ServiceLayout, error) {
	directory, info, err := inspectGenerationDestination(root, "service", replaceGeneratedFile)
	if err != nil {
		return nil, err
	}
	var entries []string
	if info != nil {
		if !info.IsDir() {
			return nil, &os.PathError{Op: "readdir", Path: directory, Err: syscall.ENOTDIR}
		}
		entries, err = serviceDirectories(root, directory, modules)
		if err != nil {
			return nil, err
		}
	}
	return matchServiceDirectories(root, modules, entries)
}

// ReadDir may stat every child. An exact module match already gets checked
// when planning its outputs. Inspect only possible renames and retired names.
func serviceDirectories(root *os.Root, directory string, modules map[string][]*ast.File) ([]string, error) {
	file, err := root.Open(directory)
	if err != nil {
		return nil, err
	}
	names, err := file.Readdirnames(-1)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	dirs := names[:0]
	for _, name := range names {
		if _, current := modules[name]; !current {
			info, err := root.Lstat(filepath.Join(directory, name))
			if err != nil {
				return nil, err
			}
			if !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 {
				continue
			}
		}
		dirs = append(dirs, name)
	}
	slices.Sort(dirs)
	return dirs, nil
}

// The service listing is sorted, but may contain duplicates if the directory
// changed during enumeration. Use the general matcher for any uncertainty.
func exactServiceDirectories(modules map[string][]*ast.File, entries []string) bool {
	for name := range modules {
		for i := range len(name) {
			if c := name[i]; c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf {
				return false
			}
		}
	}
	for i, dir := range entries {
		if _, ok := modules[dir]; !ok || i > 0 && entries[i-1] >= dir {
			return false
		}
	}
	return true
}

func matchServiceDirectories(root *os.Root, modules map[string][]*ast.File, entries []string) (*codegen.ServiceLayout, error) {
	if exactServiceDirectories(modules, entries) {
		return nil, nil
	}
	type service struct{ name, directory string }
	names := make(map[string]service, len(modules))
	for name := range modules {
		key := strings.ToLower(name)
		if other, found := names[key]; found {
			return nil, fmt.Errorf("Go service names differ only in case: %q and %q", min(name, other.name), max(name, other.name))
		}
		names[key] = service{name: name}
	}
	var overrides map[string]string
	var detached []string
	for _, dir := range entries {
		key := strings.ToLower(dir)
		current, found := names[key]
		if !found {
			detached = append(detached, dir)
			continue
		}
		if current.directory != "" {
			return nil, fmt.Errorf("ambiguous service directories: %q and %q", current.directory, dir)
		}
		current.directory = dir
		names[key] = current
		if dir != current.name {
			if overrides == nil {
				overrides = make(map[string]string)
			}
			overrides[current.name] = dir
		}
	}
	layout, err := codegen.NewServiceLayout(overrides)
	if err != nil {
		return nil, err
	}
	for _, dir := range detached {
		if err := checkDetachedService(root, dir, modules, layout); err != nil {
			return nil, err
		}
	}
	return layout, nil
}

// A retired package may still have native code and runnable tests. Report
// marked output before publication, leaving the whole package for review.
func checkDetachedService(root *os.Root, name string, modules map[string][]*ast.File, layout *codegen.ServiceLayout) error {
	service := filepath.Join("service", name)
	dir := filepath.Join(service, "luxo")
	target, info, err := inspectGenerationDestination(root, dir, replaceGeneratedFile)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil || info == nil || !info.IsDir() {
		return err
	}
	// The directory was just observed. A later failure must stop publication.
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(target))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".gen.go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		marked, err := detachedServiceMarker(root, path)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		if marked {
			active, err := activeServiceOutput(root, info, modules, layout)
			if err != nil || active {
				return err
			}
			return fmt.Errorf("generated code for removed module: %s; review native code and tests, then move %s out of the project or restore its source / 已移除模块仍有生成代码，请检查手写实现和测试后将服务目录移出项目，或恢复模块源文件", path, service)
		}
	}
	return nil
}

func activeServiceOutput(root *os.Root, output os.FileInfo, modules map[string][]*ast.File, layout *codegen.ServiceLayout) (bool, error) {
	for module := range modules {
		path := filepath.Join("service", layout.Directory(module), "luxo")
		_, info, err := inspectGenerationDestination(root, path, replaceGeneratedFile)
		if err != nil {
			return false, err
		}
		if info != nil && os.SameFile(output, info) {
			return true, nil
		}
	}
	return false, nil
}

func detachedServiceMarker(root *os.Root, path string) (bool, error) {
	target, info, err := inspectGenerationDestination(root, path, replaceGeneratedFile)
	if err != nil || info == nil || !info.Mode().IsRegular() {
		return false, err
	}
	file, _, err := filepublish.OpenExistingReadOnly(root, target, info)
	if err != nil {
		return false, err
	}
	return readGeneratedFileMarker(file)
}
