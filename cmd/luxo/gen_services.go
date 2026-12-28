package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
)

// Go rejects imports that differ only in case, even on case-sensitive disks.
// Preserve the package directory a handwritten resolver already imports.
func projectServiceLayout(root *os.Root, modules map[string][]*ast.File) (*codegen.ServiceLayout, error) {
	entries, err := fs.ReadDir(root.FS(), "service")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return matchServiceDirectories(root, modules, entries)
}

func matchServiceDirectories(root *os.Root, modules map[string][]*ast.File, entries []fs.DirEntry) (*codegen.ServiceLayout, error) {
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
	for _, entry := range entries {
		if !entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
			continue
		}
		dir := entry.Name()
		key := strings.ToLower(dir)
		current, found := names[key]
		if !found {
			if err := checkDetachedService(root, dir); err != nil {
				return nil, err
			}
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
	return codegen.NewServiceLayout(overrides)
}

// A retired package may still have native code and runnable tests. Report
// marked output before publication, leaving the whole package for review.
func checkDetachedService(root *os.Root, name string) error {
	service := filepath.Join("service", name)
	dir := filepath.Join(service, "luxo")
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(dir))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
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
			return fmt.Errorf("generated code for removed module: %s; review native code and tests, then move %s out of the project or restore its source / 已移除模块仍有生成代码，请检查手写实现和测试后将服务目录移出项目，或恢复模块源文件", path, service)
		}
	}
	return nil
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
