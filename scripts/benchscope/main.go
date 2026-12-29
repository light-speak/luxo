package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type dependencyLister func(root string, packagePaths []string) (map[string][]string, error)

type listedPackage struct {
	ImportPath   string
	ForTest      string
	Dir          string
	DepOnly      bool
	Deps         []string
	Match        []string
	GoFiles      []string
	CgoFiles     []string
	CFiles       []string
	CXXFiles     []string
	MFiles       []string
	HFiles       []string
	FFiles       []string
	SFiles       []string
	SwigFiles    []string
	SwigCXXFiles []string
	SysoFiles    []string
	EmbedFiles   []string

	TestEmbedFiles  []string
	XTestEmbedFiles []string
}

var exitScope = os.Exit

func main() {
	exitScope(scopeCommand(os.Args[1:], os.Stdout, os.Stderr, listBenchmarkInputs))
}

func scopeCommand(args []string, output, errorOutput io.Writer, lister dependencyLister) int {
	if err := runScope(args, output, lister); err != nil {
		fmt.Fprintln(errorOutput, err)
		return 1
	}
	return 0
}

func runScope(args []string, output io.Writer, lister dependencyLister) error {
	if len(args) >= 4 && args[0] == "--verify-local-sums" {
		if !onlyLocalModuleZipSumsChanged(args[1], args[2], args[3:]) {
			return errors.New("could not verify a local workspace checksum rebinding")
		}
		return nil
	}
	if len(args) != 4 {
		return errors.New("usage: benchscope <base-root> <head-root> <changed-files> <benchmark-packages>")
	}
	changed, err := readLines(args[2])
	if err != nil {
		return fmt.Errorf("read changed files: %w", err)
	}
	benchmarks, err := readLines(args[3])
	if err != nil {
		return fmt.Errorf("read benchmark packages: %w", err)
	}
	affected, err := selectAffectedPackages(args[0], args[1], changed, benchmarks, lister)
	if err != nil {
		return err
	}
	for _, packagePath := range affected {
		if _, err := fmt.Fprintln(output, packagePath); err != nil {
			return fmt.Errorf("write affected package: %w", err)
		}
	}
	return nil
}

func selectAffectedPackages(baseRoot, headRoot string, changed, benchmarks []string, lister dependencyLister) ([]string, error) {
	benchmarks = uniqueSorted(benchmarks)
	if moduleDependenciesChanged(baseRoot, headRoot, changed) {
		return benchmarks, nil
	}
	if len(benchmarks) == 0 {
		return nil, nil
	}
	baseInputs, err := lister(baseRoot, benchmarks)
	if err != nil {
		return nil, fmt.Errorf("base revision: %w", err)
	}
	headInputs, err := lister(headRoot, benchmarks)
	if err != nil {
		return nil, fmt.Errorf("head revision: %w", err)
	}
	changedSet := stringSet(changed)
	var affected []string
	for _, packagePath := range benchmarks {
		if setsIntersect(changedSet, stringSet(baseInputs[packagePath])) ||
			setsIntersect(changedSet, stringSet(headInputs[packagePath])) {
			affected = append(affected, packagePath)
		}
	}
	return affected, nil
}

func listProductionInputs(root, packagePath string) ([]string, error) {
	command, _, err := benchmarkListCommand(root, "-json", []string{packagePath})
	if err != nil {
		return nil, err
	}
	result, err := command.Output()
	if err != nil {
		return nil, err
	}
	return parseProductionInputs(command.Dir, bytes.NewReader(result))
}

func parseProductionInputs(root string, input io.Reader) ([]string, error) {
	decoder := json.NewDecoder(input)
	var inputs []string
	for {
		var packageInfo listedPackage
		if err := decoder.Decode(&packageInfo); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if isTestVariant(packageInfo) {
			continue
		}
		inputs = appendPackageFiles(inputs, root, packageInfo.Dir, packageInfo.productionFiles())
		if !packageInfo.DepOnly && len(packageInfo.Match) > 0 {
			inputs = appendPackageFiles(inputs, root, packageInfo.Dir, packageInfo.TestEmbedFiles, packageInfo.XTestEmbedFiles)
		}
	}
	return uniqueSorted(inputs), nil
}

func appendPackageFiles(inputs []string, root, packageDir string, groups ...[]string) []string {
	relativeDir, err := filepath.Rel(root, packageDir)
	if err != nil || outsideRoot(relativeDir) {
		return inputs
	}
	for _, files := range groups {
		for _, file := range files {
			path := filepath.Join(relativeDir, file)
			inputs = append(inputs, filepath.ToSlash(filepath.Clean(path)))
		}
	}
	return inputs
}

func (packageInfo listedPackage) productionFiles() []string {
	files := make([]string, 0, len(packageInfo.GoFiles)+len(packageInfo.EmbedFiles))
	groups := [][]string{
		packageInfo.GoFiles, packageInfo.CgoFiles, packageInfo.CFiles, packageInfo.CXXFiles,
		packageInfo.MFiles, packageInfo.HFiles, packageInfo.FFiles,
		packageInfo.SFiles, packageInfo.SwigFiles, packageInfo.SwigCXXFiles,
		packageInfo.SysoFiles,
	}
	for _, group := range groups {
		for _, file := range group {
			if !strings.HasSuffix(file, "_test.go") {
				files = append(files, file)
			}
		}
	}
	// Embedded files are data even when their names end in _test.go.
	return append(files, packageInfo.EmbedFiles...)
}

func readLines(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines = append(lines, filepath.ToSlash(filepath.Clean(line)))
		}
	}
	return lines, scanner.Err()
}

func isTestVariant(packageInfo listedPackage) bool {
	return packageInfo.ForTest != "" || strings.HasSuffix(packageInfo.ImportPath, ".test") || strings.Contains(packageInfo.ImportPath, " [")
}

func outsideRoot(path string) bool {
	return path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) || filepath.IsAbs(path)
}

func stringSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[filepath.ToSlash(filepath.Clean(value))] = struct{}{}
	}
	return result
}

func setsIntersect(first, second map[string]struct{}) bool {
	for value := range first {
		if _, exists := second[value]; exists {
			return true
		}
	}
	return false
}

func uniqueSorted(values []string) []string {
	set := stringSet(values)
	result := make([]string, 0, len(set))
	for value := range set {
		if value != "." {
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}
