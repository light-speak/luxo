package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/codegen"
)

const helmChartDirectory = "deploy/helm"
const helmValuesSchema = "values.schema.json"

type helmChartChange struct {
	path      string
	previous  fs.FileInfo
	staged    string
	backup    string
	saved     bool
	installed fs.FileInfo
}

func findGeneratedHelmArtifact(root *os.Root) (path string, err error) {
	deploy, err := openExistingDeploymentRoot(root, "deploy")
	if err != nil || deploy == nil {
		return "", err
	}
	defer func() { err = errors.Join(err, deploy.Close()) }()
	chart, err := openExistingDeploymentRoot(deploy, "helm")
	if err != nil || chart == nil {
		return "", err
	}
	defer func() { err = errors.Join(err, chart.Close()) }()
	if name, err := findGeneratedDeploymentFile(chart, "Chart.yaml", "values.yaml", helmValuesSchema); err != nil || name != "" {
		return filepath.Join(helmChartDirectory, name), err
	}
	templates, err := openExistingDeploymentRoot(chart, "templates")
	if err != nil || templates == nil {
		return "", err
	}
	defer func() { err = errors.Join(err, templates.Close()) }()
	name, err := findGeneratedHelmTemplate(templates)
	if err != nil || name != "" {
		return filepath.Join(helmChartDirectory, "templates", name), err
	}
	return "", nil
}

func openExistingDeploymentRoot(root *os.Root, path string) (*os.Root, error) {
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	name := filepath.Join(root.Name(), path)
	if !info.IsDir() {
		return nil, fmt.Errorf("deployment output path must be a real directory: %s", name)
	}
	dir, err := root.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("open deployment directory %s: %w", name, err)
	}
	opened, err := dir.Lstat(".")
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	if !os.SameFile(info, opened) {
		return nil, errors.Join(fmt.Errorf("deployment output path changed while inspecting %s", name), dir.Close())
	}
	return dir, nil
}

func findGeneratedHelmTemplate(root *os.Root) (name string, err error) {
	dir, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	for {
		entries, err := dir.ReadDir(32)
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !isHelmModuleTemplate(name) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return "", err
			}
			if owned, err := observeDeploymentFile(root, name, info); err != nil || owned {
				return name, err
			}
		}
		if errors.Is(err, io.EOF) {
			return findGeneratedDeploymentFile(root, "gateway-deployment.yaml", "gateway-service.yaml")
		}
	}
}

func publishHelmChart(ctx context.Context, files map[string][]byte) (paths, retired []string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	created, err := prepareHelmDirectories(root)
	defer func() {
		if err != nil {
			for _, path := range slices.Backward(created) {
				err = errors.Join(err, root.Remove(path))
			}
		}
	}()
	if err != nil {
		return nil, nil, err
	}
	started := false
	err = withGenerationLock(ctx, helmChartDirectory+"/.luxo-helm.lock.tmp", func(root *os.Root) error {
		chart, err := root.OpenRoot(helmChartDirectory)
		if err != nil {
			return err
		}
		started = true
		paths, retired, err = applyHelmChart(chart, files)
		return errors.Join(err, chart.Close())
	})
	if err != nil && !started {
		return nil, nil, fmt.Errorf("write %s: %w", helmChartDirectory, err)
	}
	return paths, retired, err
}

func prepareHelmDirectories(root *os.Root) (created []string, err error) {
	for _, path := range []string{"deploy", helmChartDirectory, helmChartDirectory + "/templates"} {
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			if mkdirErr := root.Mkdir(path, 0755); mkdirErr == nil {
				created = append(created, path)
				continue
			} else if !errors.Is(mkdirErr, fs.ErrExist) {
				return created, fmt.Errorf("mkdir %s: %w", path, mkdirErr)
			}
			info, err = root.Lstat(path)
		}
		if err != nil {
			return created, err
		}
		if !info.IsDir() {
			return created, fmt.Errorf("Helm output path must be a real directory: %s", path)
		}
	}
	return created, nil
}

func applyHelmChart(root *os.Root, files map[string][]byte) (paths, retired []string, err error) {
	stage := ".luxo-helm-" + rand.Text() + ".tmp"
	if err := root.Mkdir(stage, 0700); err != nil {
		return nil, nil, fmt.Errorf("write %s: %w", helmChartDirectory, err)
	}
	recovered := true
	defer func() {
		if recovered {
			err = errors.Join(err, root.RemoveAll(stage))
		}
	}()
	names := slices.Sorted(maps.Keys(files))
	updates, removed, err := prepareHelmChanges(root, stage, names, files)
	if err != nil {
		return nil, nil, err
	}
	for i := range updates {
		if err := applyHelmChange(root, &updates[i]); err != nil {
			rollbackErr := rollbackHelmChanges(root, updates[:i+1])
			recovered = rollbackErr == nil
			if !recovered {
				rollbackErr = fmt.Errorf("restore Helm chart from %s: %w", stage, rollbackErr)
			}
			return nil, nil, errors.Join(err, rollbackErr)
		}
	}
	paths = make([]string, 0, len(files))
	for _, name := range names {
		paths = append(paths, filepath.FromSlash(name))
	}
	return paths, removed, nil
}

func prepareHelmChanges(root *os.Root, stage string, names []string, files map[string][]byte) ([]helmChartChange, []string, error) {
	updates := make([]helmChartChange, 0, len(files))
	keep := make(map[string]fs.FileInfo, len(files))
	for i, name := range names {
		path := filepath.FromSlash(name)
		data := files[name]
		info, unchanged, err := helmTargetFile(root, path, data)
		if err != nil {
			return nil, nil, err
		}
		keep[strings.ToLower(path)] = info
		if unchanged {
			continue
		}
		mode := fs.FileMode(0644)
		if info != nil {
			mode = info.Mode().Perm()
		}
		staged := filepath.Join(stage, fmt.Sprintf("new-%d", i))
		file, err := root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return nil, nil, fmt.Errorf("write %s: %w", path, err)
		}
		if err := writeProjectFileContent(file, data); err != nil {
			return nil, nil, fmt.Errorf("write %s: %w", path, err)
		}
		if info != nil {
			if err := root.Chmod(staged, mode); err != nil {
				return nil, nil, fmt.Errorf("write %s: %w", path, err)
			}
		}
		updates = append(updates, helmChartChange{
			path: path, previous: info, staged: staged, backup: filepath.Join(stage, fmt.Sprintf("old-%d", i)),
		})
	}
	retired, err := retiredHelmModules(root, stage, files, keep)
	if err != nil {
		return nil, nil, err
	}
	removed := make([]string, 0, len(retired))
	for _, change := range retired {
		removed = append(removed, change.path)
	}
	return append(updates, retired...), removed, nil
}

func helmTargetFile(root *os.Root, path string, data []byte) (fs.FileInfo, bool, error) {
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("write %s: Helm output must be a regular file", path)
	}
	if info.Size() == int64(len(data)) {
		if previous, err := root.ReadFile(path); err == nil && bytes.Equal(previous, data) {
			return info, true, nil
		}
	}
	if path == helmValuesSchema {
		owned, err := observeDeploymentFile(root, path, info)
		if err != nil {
			return nil, false, err
		}
		if !owned {
			return nil, false, fmt.Errorf("refusing to replace a custom %s: preserve your validation rules before regenerating the chart", filepath.Join(helmChartDirectory, path))
		}
	}
	file, err := root.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return nil, false, fmt.Errorf("write %s: %w", path, err)
	}
	return info, false, file.Close()
}

func retiredHelmModules(root *os.Root, stage string, files map[string][]byte, keep map[string]fs.FileInfo) ([]helmChartChange, error) {
	const templates = "templates"
	entries, err := fs.ReadDir(root.FS(), templates)
	if err != nil {
		return nil, err
	}
	var retired []helmChartChange
	for _, entry := range entries {
		name := entry.Name()
		if _, current := files["templates/"+name]; current || !entry.Type().IsRegular() || !isHelmModuleTemplate(name) {
			continue
		}
		path := filepath.Join(templates, name)
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		// A case-only rename may refer to the current output on this filesystem.
		if current := keep[strings.ToLower(path)]; current != nil && os.SameFile(current, info) {
			continue
		}
		generated, err := isOwnedHelmTemplate(root, path)
		if err != nil {
			return nil, err
		}
		if generated {
			retired = append(retired, helmChartChange{
				path: path, previous: info, backup: filepath.Join(stage, fmt.Sprintf("retired-%d", len(retired))),
			})
		}
	}
	return retired, nil
}

func isHelmModuleTemplate(name string) bool {
	module, ok := strings.CutPrefix(name, "module-")
	if !ok {
		return false
	}
	for _, suffix := range []string{"-deployment.yaml", "-service.yaml"} {
		if name, ok := strings.CutSuffix(module, suffix); ok {
			return name != ""
		}
	}
	return false
}

func isOwnedHelmTemplate(root *os.Root, path string) (bool, error) {
	file, err := root.Open(path)
	if err != nil {
		return false, err
	}
	return readDeploymentMarker(file, codegen.HelmGeneratedFileComment)
}

func readDeploymentMarker(file *os.File, expected string) (bool, error) {
	var header [max(len(codegen.HelmGeneratedFileComment), len(codegen.HelmValuesSchemaHeader)) + 2]byte
	n, readErr := io.ReadFull(file, header[:])
	if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
		readErr = nil
	}
	line, _, ok := bytes.Cut(header[:n], []byte{'\n'})
	return ok && string(bytes.TrimSuffix(line, []byte{'\r'})) == expected,
		errors.Join(readErr, file.Close())
}

func applyHelmChange(root *os.Root, change *helmChartChange) error {
	current, err := root.Lstat(change.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !sameHelmOutput(change.previous, current) {
		return fmt.Errorf("Helm output changed during generation: %s", change.path)
	}
	if change.previous != nil {
		if err := root.Rename(change.path, change.backup); err != nil {
			return fmt.Errorf("write %s: %w", change.path, err)
		}
		change.saved = true
		saved, err := root.Lstat(change.backup)
		if err != nil {
			return fmt.Errorf("read Helm backup for %s: %w", change.path, err)
		}
		if !sameHelmOutput(change.previous, saved) {
			return fmt.Errorf("Helm output changed during backup: %s", change.path)
		}
	}
	if change.staged != "" {
		return installHelmOutput(root, change)
	}
	return nil
}

func installHelmOutput(root *os.Root, change *helmChartChange) error {
	staged, err := root.Lstat(change.staged)
	if err != nil {
		return fmt.Errorf("write %s: %w", change.path, err)
	}
	// Claim the destination atomically while preserving any concurrent write.
	if err := root.Link(change.staged, change.path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("Helm output changed during generation: %s: %w", change.path, err)
		}
		return fmt.Errorf("write %s: %w", change.path, err)
	}
	change.installed = staged
	return nil
}

func sameHelmOutput(expected, current fs.FileInfo) bool {
	if expected == nil || current == nil {
		return expected == nil && current == nil
	}
	return os.SameFile(expected, current) && current.Mode() == expected.Mode() &&
		current.Size() == expected.Size() && current.ModTime().Equal(expected.ModTime())
}

func rollbackHelmChanges(root *os.Root, changes []helmChartChange) error {
	var result error
	for _, change := range slices.Backward(changes) {
		if err := rollbackHelmChange(root, change); err != nil {
			if change.saved {
				err = fmt.Errorf("backup retained at %s: %w", change.backup, err)
			}
			result = errors.Join(result, fmt.Errorf("restore %s: %w", change.path, err))
		}
	}
	return result
}

func rollbackHelmChange(root *os.Root, change helmChartChange) error {
	if change.installed != nil {
		if err := withdrawHelmOutput(root, change); err != nil {
			return err
		}
	}
	if change.saved {
		// Restoring via a link fails atomically if another writer took the name.
		return root.Link(change.backup, change.path)
	}
	return nil
}

func withdrawHelmOutput(root *os.Root, change helmChartChange) error {
	current, err := root.Lstat(change.path)
	if err != nil {
		return err
	}
	if !sameHelmOutput(change.installed, current) {
		return errors.New("output changed during rollback")
	}
	// Move the file into the private staging directory before discarding it.
	// If the name changed after Lstat, keep that file and restore it if possible.
	withdrawn := change.staged + ".withdrawn"
	if err := root.Rename(change.path, withdrawn); err != nil {
		return err
	}
	moved, err := root.Lstat(withdrawn)
	if err != nil {
		return err
	}
	if !sameHelmOutput(change.installed, moved) {
		return errors.Join(fmt.Errorf("output changed during rollback, preserved at %s", withdrawn),
			root.Link(withdrawn, change.path))
	}
	return nil
}
