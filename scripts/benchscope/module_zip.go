package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const workspaceModulePath = "github.com/light-speak/luxo"

// Keep in sync with scripts/setup-modules.sh. Additional workspace modules or
// replacement rules require a separate proof before narrowing.
var benchmarkWorkspaceDirs = []string{
	".", "cmd/luxo", "pkg/lux/pg", "pkg/lux/storage/s3", "pkg/lux/cache/redis", "pkg/lux/nats",
}

func onlyLocalModuleZipSumsChanged(baseRoot, headRoot string, changedSums []string) bool {
	base, head := zipProofInputs(baseRoot), zipProofInputs(headRoot)
	if base == nil || head == nil {
		return false
	}
	version := "v" + strings.TrimSuffix(base["VERSION"], "\n")
	dirs := localWorkspaceDirs(base)
	if version == "v" || dirs == nil || !zipProofInputChangesMatch(base, head, dirs, version, changedSums) {
		return false
	}
	if !matchesLocalWorkspace(baseRoot, dirs, version) || !moduleGraphsMatch(baseRoot, headRoot) {
		return false
	}
	// Only the workspace's bound version is eligible. The normal package
	// dependency walk still sees source changes in either checkout.
	return maps.Equal(base, zipProofInputs(baseRoot)) && maps.Equal(head, zipProofInputs(headRoot))
}

func zipProofInputs(root string) map[string]string {
	root, absoluteErr := filepath.Abs(root)
	info, statErr := os.Lstat(root)
	if absoluteErr != nil || statErr != nil || !info.IsDir() {
		return nil
	}
	names := []string{"VERSION", "go.work", "go.work.sum"}
	for _, dir := range benchmarkWorkspaceDirs {
		if _, err := os.Lstat(filepath.Join(root, dir, "vendor")); !errors.Is(err, os.ErrNotExist) {
			return nil
		}
		names = append(names, filepath.Join(dir, "go.mod"), filepath.Join(dir, "go.sum"))
	}
	inputs := make(map[string]string, len(names))
	for _, name := range names {
		data, err := readCheckoutInput(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil
		}
		inputs[filepath.ToSlash(name)] = string(data)
	}
	return inputs
}

var errUnboundInput = errors.New("module input does not identify a regular checkout file")

func readCheckoutInput(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errUnboundInput
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errUnboundInput
	}
	return os.ReadFile(path)
}

func localWorkspaceDirs(inputs map[string]string) map[string]string {
	if inputs["go.work"] == "" || inputs["go.mod"] == "" {
		return nil
	}
	dirs := make(map[string]string)
	for _, dir := range benchmarkWorkspaceDirs {
		name := filepath.ToSlash(filepath.Join(dir, "go.mod"))
		data, exists := inputs[name]
		if !exists {
			continue
		}
		module, diskPath := workspaceModulePath, dir
		if dir != "." {
			module += "/" + dir
			diskPath = "./" + dir
		}
		source := parseModuleRequirements(data)
		if source == nil || !localModuleDirectives(source.directives, module) {
			return nil
		}
		dirs[module] = diskPath
	}
	return dirs
}

func localModuleDirectives(directives []string, module string) bool {
	sawModule, sawGo := false, false
	for _, line := range directives {
		fields := strings.Fields(line)
		switch {
		case strings.HasPrefix(strings.TrimSpace(line), "//"):
		case slices.Equal(fields, []string{"module", module}) && !sawModule:
			sawModule = true
		case len(fields) == 2 && fields[0] == "go" && !sawGo:
			sawGo = true
		default:
			// Module-level replaces can introduce paths outside the workspace.
			return false
		}
	}
	return sawModule && sawGo
}

type workspaceSpec struct {
	Go        string
	Toolchain string
	Godebug   []json.RawMessage
	Use       []struct {
		DiskPath string
		ModPath  string
	}
	Replace []struct {
		Old, New struct {
			Path, Version string
		}
	}
}

func matchesLocalWorkspace(root string, dirs map[string]string, version string) bool {
	command, err := workspaceGoCommand(root, "work", "edit", "-json")
	if err != nil {
		return false
	}
	raw, err := command.Output()
	if err != nil {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var spec workspaceSpec
	if err := decoder.Decode(&spec); err != nil || spec.Go == "" || spec.Toolchain != "" || len(spec.Godebug) != 0 {
		return false
	}
	uses, replacements := make(map[string]string), make(map[string]string)
	for _, use := range spec.Use {
		uses[use.DiskPath] = use.ModPath
	}
	for _, replace := range spec.Replace {
		if replace.Old.Version != version || replace.New.Version != "" {
			return false
		}
		replacements[replace.Old.Path] = replace.New.Path
	}
	if len(spec.Use) != len(dirs) || len(uses) != len(dirs) || len(spec.Replace) != len(dirs) || !maps.Equal(replacements, dirs) {
		return false
	}
	for module, dir := range dirs {
		if declared, exists := uses[dir]; !exists || declared != "" && declared != module {
			return false
		}
	}
	return true
}

func zipProofInputChangesMatch(base, head, dirs map[string]string, version string, changedSums []string) bool {
	if len(base) != len(head) {
		return false
	}
	changed := stringSet(changedSums)
	compare := localZipComparison{
		dirs: dirs, version: version,
		base: make(map[string]string), head: make(map[string]string),
	}
	seen := 0
	for name, old := range base {
		next, ok := head[name]
		if !ok {
			return false
		}
		if _, isChangedSum := changed[name]; isChangedSum {
			dir := filepath.ToSlash(filepath.Dir(name))
			if old == next || dir == "." || dirs[workspaceModulePath+"/"+dir] == "" {
				return false
			}
			seen++
		} else if old != next {
			return false
		}
		if filepath.Base(name) == "go.sum" && !compare.matchFile(old, next) {
			return false
		}
	}
	return seen == len(changedSums)
}

type moduleSumKey struct {
	path, version string
}

type localZipComparison struct {
	dirs       map[string]string
	version    string
	base, head map[string]string
}

func (comparison localZipComparison) matchFile(base, head string) bool {
	if !strings.HasSuffix(base, "\n") || !strings.HasSuffix(head, "\n") {
		return false
	}
	oldLines, newLines := strings.Split(base, "\n"), strings.Split(head, "\n")
	if len(oldLines) != len(newLines) {
		return false
	}
	seen := make(map[moduleSumKey]struct{}, len(oldLines)-1)
	for i, line := range oldLines[:len(oldLines)-1] {
		oldKey, oldSum, oldOK := parseModuleSumLine(line)
		newKey, newSum, newOK := parseModuleSumLine(newLines[i])
		if !oldOK || !newOK || oldKey != newKey {
			return false
		}
		if _, duplicate := seen[oldKey]; duplicate {
			return false
		}
		seen[oldKey] = struct{}{}
		if oldKey.version == comparison.version && comparison.dirs[oldKey.path] != "" {
			if !matchTrackedZip(comparison.base, oldKey.path, oldSum) || !matchTrackedZip(comparison.head, oldKey.path, newSum) {
				return false
			}
		} else if oldSum != newSum {
			return false
		}
	}
	return true
}

func matchTrackedZip(zips map[string]string, path, sum string) bool {
	if previous, present := zips[path]; present && previous != sum {
		return false
	}
	zips[path] = sum
	return true
}

func parseModuleSumLine(line string) (moduleSumKey, string, bool) {
	fields := strings.Fields(line)
	if len(fields) != 3 || strings.Join(fields, " ") != line {
		return moduleSumKey{}, "", false
	}
	encoded, ok := strings.CutPrefix(fields[2], "h1:")
	if !ok || len(encoded) != base64.StdEncoding.EncodedLen(32) {
		return moduleSumKey{}, "", false
	}
	digest, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return moduleSumKey{fields[0], fields[1]}, fields[2], err == nil && len(digest) == 32
}
