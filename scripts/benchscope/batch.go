package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/light-speak/luxo/internal/benchlayout"
)

const dependencyFields = "ImportPath,ForTest,Dir,DepOnly,Deps,Match," +
	"GoFiles,CgoFiles,CFiles,CXXFiles,MFiles,HFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles," +
	"EmbedFiles,TestEmbedFiles,XTestEmbedFiles"

func listBenchmarkInputs(root string, packagePaths []string) (map[string][]string, error) {
	if len(packagePaths) > 1 {
		if inputs, err := listBatchInputs(root, packagePaths); err == nil {
			return inputs, nil
		}
	}

	// Individual queries retain package diagnostics and handle ambiguous graphs.
	inputs := make(map[string][]string, len(packagePaths))
	for _, path := range packagePaths {
		files, err := listProductionInputs(root, path)
		if err != nil {
			return nil, fmt.Errorf("list production inputs for %s: %w", path, err)
		}
		inputs[path] = files
	}
	return inputs, nil
}

func listBatchInputs(root string, packagePaths []string) (map[string][]string, error) {
	command, physical, err := benchmarkListCommand(root, "-json="+dependencyFields, packagePaths)
	if err != nil {
		return nil, err
	}
	result, err := command.Output()
	if err != nil {
		return nil, err
	}
	return parseBatchInputs(command.Dir, physical, bytes.NewReader(result))
}

func benchmarkListCommand(root, jsonFlag string, packagePaths []string) (*exec.Cmd, map[string][]string, error) {
	command, err := workspaceGoCommand(root, "list", "-deps", "-test", jsonFlag)
	if err != nil {
		return nil, nil, err
	}
	physical := make(map[string][]string, len(packagePaths))
	for _, path := range packagePaths {
		packages, err := benchlayout.Packages(command.Dir, path)
		if err != nil {
			return nil, nil, err
		}
		for _, pkg := range packages {
			argument := "./" + pkg
			if physical[argument] == nil {
				command.Args = append(command.Args, argument)
			}
			physical[argument] = append(physical[argument], path)
		}
	}
	return command, physical, nil
}

type dependencyGraph struct {
	files     map[string][]string
	requested map[string]listedPackage
	tests     map[string][]listedPackage
}

func parseBatchInputs(root string, physical map[string][]string, input io.Reader) (map[string][]string, error) {
	graph, err := readDependencyGraph(root, input)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]string)
	for argument, logical := range physical {
		pkg, exists := graph.requested[argument]
		if !exists {
			return nil, fmt.Errorf("missing go list argument %s", argument)
		}
		files, err := graph.benchmarkInputs(root, pkg)
		if err != nil {
			return nil, err
		}
		for _, path := range logical {
			result[path] = append(result[path], files...)
		}
	}
	for path, files := range result {
		result[path] = uniqueSorted(files)
	}
	return result, nil
}

func readDependencyGraph(root string, input io.Reader) (dependencyGraph, error) {
	graph := dependencyGraph{
		files:     make(map[string][]string),
		requested: make(map[string]listedPackage),
		tests:     make(map[string][]listedPackage),
	}
	decoder := json.NewDecoder(input)
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			return graph, nil
		} else if err != nil {
			return dependencyGraph{}, err
		}
		if err := graph.addPackage(root, pkg); err != nil {
			return dependencyGraph{}, err
		}
	}
}

func (graph dependencyGraph) addPackage(root string, pkg listedPackage) error {
	if _, exists := graph.files[pkg.ImportPath]; exists || pkg.ImportPath == "" {
		return fmt.Errorf("ambiguous go list package %q", pkg.ImportPath)
	}
	if strings.Contains(pkg.ImportPath, " [") && pkg.ForTest == "" {
		return fmt.Errorf("go list package has a build variant: %s", pkg.ImportPath)
	}
	graph.files[pkg.ImportPath] = nil
	if !isTestVariant(pkg) {
		graph.files[pkg.ImportPath] = appendPackageFiles(nil, root, pkg.Dir, pkg.productionFiles())
	}
	if pkg.DepOnly {
		return nil
	}
	if pkg.ForTest != "" {
		graph.tests[pkg.ForTest] = append(graph.tests[pkg.ForTest], pkg)
	} else if len(pkg.Match) == 0 {
		owner, testMain := strings.CutSuffix(pkg.ImportPath, ".test")
		if !testMain {
			return fmt.Errorf("unrecognized go list root %s", pkg.ImportPath)
		}
		graph.tests[owner] = append(graph.tests[owner], pkg)
	} else {
		for _, argument := range pkg.Match {
			if _, exists := graph.requested[argument]; exists {
				return fmt.Errorf("ambiguous go list argument %s", argument)
			}
			graph.requested[argument] = pkg
		}
	}
	return nil
}

func (graph dependencyGraph) benchmarkInputs(checkout string, pkg listedPackage) ([]string, error) {
	// go list includes the original package and its explicitly requested test
	// packages as separate roots. Their Deps retain the test-specific import IDs.
	roots := append([]listedPackage{pkg}, graph.tests[pkg.ImportPath]...)
	// Test embeds belong only to the requested package, even when another
	// requested package imports it.
	files := appendPackageFiles(nil, checkout, pkg.Dir, pkg.TestEmbedFiles, pkg.XTestEmbedFiles)
	for _, root := range roots {
		files = append(files, graph.files[root.ImportPath]...)
		for _, dependency := range root.Deps {
			inputs, exists := graph.files[dependency]
			if !exists {
				return nil, fmt.Errorf("missing go list dependency %s", dependency)
			}
			files = append(files, inputs...)
		}
	}
	return files, nil
}
