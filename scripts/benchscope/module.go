package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func moduleDependenciesChanged(baseRoot, headRoot string, changed []string) bool {
	rootModuleChanged, setupChanged := false, false
	var sums []string
	for _, name := range changed {
		path := filepath.Clean(name)
		switch filepath.Base(path) {
		case "go.mod":
			if path != "go.mod" {
				return true
			}
			rootModuleChanged = true
		case "go.sum":
			if !filepath.IsLocal(name) || filepath.ToSlash(path) != name {
				return true
			}
			sums = append(sums, name)
		case "go.work", "go.work.sum":
			return true
		}
		slash := filepath.ToSlash(path)
		switch slash {
		case "VERSION", "scripts/setup-modules.sh", ".github/workflows/test.yml", ".github/actions/setup-modules/action.yml":
			setupChanged = true
		}
		// The runner and its layout determine which packages and profiles
		// the workflow actually compiles and runs.
		if (strings.HasPrefix(slash, "scripts/benchrun/") || strings.HasPrefix(slash, "internal/benchlayout/")) &&
			strings.HasSuffix(slash, ".go") && !strings.HasSuffix(slash, "_test.go") {
			setupChanged = true
		}
	}
	if len(sums) > 0 {
		return rootModuleChanged || setupChanged || !onlyLocalModuleZipSumsChanged(baseRoot, headRoot, sums)
	}
	return rootModuleChanged && !onlyIndirectMarkersChanged(baseRoot, headRoot)
}

type moduleRequirement struct {
	version  string
	indirect bool
}

func onlyIndirectMarkersChanged(baseRoot, headRoot string) bool {
	base, head := readModuleRequirements(baseRoot), readModuleRequirements(headRoot)
	if base == nil || head == nil || !slices.Equal(base.directives, head.directives) ||
		len(base.requirements) != len(head.requirements) {
		return false
	}
	markerChanged := false
	for path, requirement := range base.requirements {
		other, ok := head.requirements[path]
		if !ok || requirement.version != other.version {
			return false
		}
		markerChanged = markerChanged || requirement.indirect != other.indirect
	}
	if !markerChanged {
		return false
	}
	baseInputs, headInputs := moduleInputs(baseRoot), moduleInputs(headRoot)
	if baseInputs == nil || headInputs == nil || !maps.Equal(baseInputs, headInputs) || !moduleGraphsMatch(baseRoot, headRoot) {
		return false
	}
	baseAfter, headAfter := moduleInputs(baseRoot), moduleInputs(headRoot)
	return baseAfter != nil && headAfter != nil && maps.Equal(baseAfter, baseInputs) && maps.Equal(headAfter, headInputs)
}

func moduleGraphsMatch(baseRoot, headRoot string) bool {
	// Identical roots and requirement edges select the same MVS build list.
	// Unlike go list -m all, go mod graph does not update workspace sums.
	for _, args := range [][]string{{"env", "GOFLAGS"}, {"mod", "graph"}} {
		left, right := moduleGoOutput(baseRoot, args), moduleGoOutput(headRoot, args)
		if left == nil || right == nil || !slices.Equal(left, right) {
			return false
		}
		if args[0] == "env" && len(left) != 0 && !slices.Equal(left, []string{"-trimpath"}) {
			return false
		}
	}
	return true
}

type moduleSource struct {
	directives   []string
	requirements map[string]moduleRequirement
}

// Accept the ordinary require syntax only. Keep every other nonblank line
// intact. The Go commands subsequently parse and compare the actual graphs.
func readModuleRequirements(root string) *moduleSource {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil
	}
	return parseModuleRequirements(string(data))
}

func parseModuleRequirements(data string) *moduleSource {
	source := &moduleSource{requirements: make(map[string]moduleRequirement)}
	inBlock := false
	for line := range strings.SplitSeq(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if !inBlock {
			if fields[0] != "require" {
				source.directives = append(source.directives, line)
				continue
			}
			fields = fields[1:]
			if slices.Equal(fields, []string{"("}) {
				inBlock = true
				continue
			}
		} else if slices.Equal(fields, []string{")"}) {
			inBlock = false
			continue
		}
		indirect := len(fields) == 4 && fields[2] == "//" && fields[3] == "indirect"
		if len(fields) != 2 && !indirect {
			return nil
		}
		if _, exists := source.requirements[fields[0]]; exists {
			return nil
		}
		source.requirements[fields[0]] = moduleRequirement{version: fields[1], indirect: indirect}
	}
	if inBlock {
		return nil
	}
	return source
}

func moduleInputs(root string) map[string]string {
	if _, err := os.Lstat(filepath.Join(root, "vendor")); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	inputs := make(map[string]string)
	for _, name := range []string{"go.sum", "go.work", "go.work.sum"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil
		}
		inputs[name] = string(data)
	}
	return inputs
}

func moduleGoOutput(root string, args []string) []string {
	command, err := workspaceGoCommand(root, args...)
	if err != nil {
		return nil
	}
	raw, err := command.Output()
	if err != nil {
		return nil
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		if args[0] == "env" {
			return []string{}
		}
		return nil
	}
	lines := strings.Split(string(raw), "\n")
	slices.Sort(lines)
	return lines
}

func workspaceGoCommand(root string, args ...string) (*exec.Cmd, error) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	command := exec.Command("go", args...)
	command.Dir = absoluteRoot
	workspacePath := filepath.Join(absoluteRoot, "go.work")
	workspace := "off"
	if _, err := os.Stat(workspacePath); err == nil {
		workspace = workspacePath
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	command.Env = append(os.Environ(), "GOWORK="+workspace)
	return command, nil
}
