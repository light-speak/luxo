package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/spf13/cobra"
)

var deployCmd = &cobra.Command{
	Use:   "deploy <target>",
	Short: "Generate deployment files / 生成部署文件",
	Long: `Generate deployment configuration files for the specified target.
为指定目标生成部署配置文件。

Targets / 目标:
  compose    Generate Dockerfile + docker-compose.yml
  helm       Generate Helm Chart in deploy/helm/

Example / 示例:
  luxo deploy compose
  luxo deploy helm`,
	Args:      cobra.ExactArgs(1),
	ValidArgs: []string{"compose", "helm"},
	RunE:      runDeploy,
}

func init() {
	rootCmd.AddCommand(deployCmd)
}

func runDeploy(cmd *cobra.Command, args []string) error {
	target := args[0]
	ctx := context.Background()
	if cmd != nil && cmd.Context() != nil {
		ctx = cmd.Context()
	}
	switch target {
	case "compose":
		return runDeployComposeContext(ctx)
	case "helm":
		return runDeployHelm(ctx)
	default:
		return fmt.Errorf("unknown deploy target: %s", target)
	}
}

func runDeployCompose() error {
	return runDeployComposeContext(context.Background())
}

func runDeployComposeContext(ctx context.Context) error {
	var deploy *codegen.DeployFiles
	if err := withGenerationProject(ctx, func(root *os.Root) error {
		var err error
		deploy, err = planComposeDeployment(root)
		if err != nil {
			return err
		}
		if err := checkGenerationProject(root); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if deploy == nil {
			return rejectStaleDeploymentArtifact(findGeneratedDeploymentFile(root, composeDockerfile, composeYAML))
		}
		journal, err := prepareComposePublication(ctx, root, deploy)
		if err != nil || journal.transaction == nil {
			return err
		}
		var applier generationEntryApplier
		return commitGenerationPublication(ctx, root, journal, applier.apply)
	}); err != nil {
		return err
	}
	if deploy == nil {
		fmt.Println("No modules found / 未找到模块")
		return nil
	}

	green := "\033[32m"
	reset := "\033[0m"

	for _, name := range []string{composeDockerfile, composeYAML} {
		fmt.Printf("  %s+%s %s\n", green, reset, name)
	}

	fmt.Printf("\n%s✓ Deploy files generated%s\n", green, reset)
	fmt.Printf("  Run: docker-compose up -d\n\n")
	return nil
}

func planComposeDeployment(root *os.Root) (*codegen.DeployFiles, error) {
	backends, err := generationBackends()
	if err != nil {
		return nil, err
	}
	schemaFiles, err := findSchemaFiles()
	if err != nil {
		return nil, err
	}
	files, err := parseAllFiles(schemaFiles)
	if err != nil {
		return nil, err
	}
	result, err := analyzeFiles(files)
	if err != nil {
		return nil, err
	}

	modulePath, err := goModulePath()
	if err != nil {
		return nil, err
	}
	projectName := modulePath
	if idx := strings.LastIndex(projectName, "/"); idx >= 0 {
		projectName = projectName[idx+1:]
	}
	if projectName == "" {
		projectName = "luxo"
	}

	index := composeEntryIndex{root: root}
	return codegen.GenerateDeployFilesWithOptions(result, projectName, codegen.ComposeOptions{
		Backends: backends, EntryDirectory: index.directory,
	})
}

// A directory can retain its old spelling after a case-only rename. Docker
// archives that spelling, even if both names work on the developer's machine.
type composeEntryIndex struct {
	root     *os.Root
	children map[string]composeEntryNames
}

func (index *composeEntryIndex) directory(logical string) (string, error) {
	parent, start := ".", 0
	for name := range strings.SplitSeq(logical, "/") {
		names, err := index.names(parent)
		if err != nil {
			return "", err
		}
		end := start + len(name)
		if actual := names.lookup(name); actual != name {
			listed := path.Join(parent, actual)
			same, err := index.sameDirectory(logical[:end], listed)
			if err != nil {
				return "", err
			}
			if same {
				logical = listed + logical[end:]
				end = len(listed)
			}
		}
		parent, start = logical[:end], end+1
	}
	return logical, nil
}

// On Linux both spellings may exist, or the old directory may contain
// only handwritten files. Never redirect to another entry.
func (index *composeEntryIndex) sameDirectory(requested, listed string) (bool, error) {
	expected, err := index.root.Lstat(filepath.FromSlash(requested))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	actual, err := index.root.Lstat(filepath.FromSlash(listed))
	if err != nil {
		return false, err
	}
	return os.SameFile(expected, actual), nil
}

// Sort the directory's own name slice once. The same ASCII comparison is
// used for ordering and lookup, regardless of the number of siblings.
type composeEntryNames []string

func indexComposeEntries(entries []string) composeEntryNames {
	slices.SortFunc(entries, compareComposeEntry)
	return entries
}

func compareComposeEntry(a, b string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			if d := int(lowerEntryByte(a[i])) - int(lowerEntryByte(b[i])); d != 0 {
				return d
			}
		}
	}
	return len(a) - len(b)
}

func lowerEntryByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func (names composeEntryNames) lookup(name string) string {
	i, found := slices.BinarySearchFunc(names, name, compareComposeEntry)
	// Multiple spellings can coexist on a case-sensitive filesystem. Keep
	// the requested path instead of choosing an arbitrary sibling.
	if !found || i+1 < len(names) && compareComposeEntry(names[i+1], name) == 0 {
		return name
	}
	return names[i]
}

func (index *composeEntryIndex) names(parent string) (composeEntryNames, error) {
	if names, ok := index.children[parent]; ok {
		return names, nil
	}
	// Inspect metadata solely when a candidate differs in case.
	dir, err := index.root.Open(filepath.FromSlash(parent))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var names composeEntryNames
	if dir != nil {
		entries, err := dir.Readdirnames(-1)
		if err := errors.Join(err, dir.Close()); err != nil {
			return nil, err
		}
		names = indexComposeEntries(entries)
	}
	if index.children == nil {
		index.children = make(map[string]composeEntryNames)
	}
	index.children[parent] = names
	return names, nil
}

const (
	composePublicationScope generationPublicationScope = "compose"
	composeDockerfile                                  = "Dockerfile"
	composeYAML                                        = "docker-compose.yml"
	composeDockerIgnore                                = ".dockerignore"
	composeDockerfileIgnore                            = "Dockerfile.dockerignore"
	composeEnvironmentRules                            = ".env\n.env.local\n"
)

func validComposePublicationPath(path string) bool {
	switch path {
	case composeDockerfile, composeYAML, composeDockerIgnore, composeDockerfileIgnore:
		return true
	default:
		return false
	}
}

func validComposePublicationSet(paths map[string]bool) bool {
	return paths[composeDockerfile] && paths[composeYAML] &&
		!(paths[composeDockerIgnore] && paths[composeDockerfileIgnore])
}

func prepareComposePublication(ctx context.Context, root *os.Root, deploy *codegen.DeployFiles) (generationJournal, error) {
	ignore, data, err := planComposeIgnore(root)
	if err != nil {
		return generationJournal{}, err
	}
	if data == nil {
		current, err := retainCurrentComposeOutputs(ctx, root, deploy, ignore)
		if current || err != nil {
			return generationJournal{}, err
		}
		if err := ignore.revalidateRetained(root); err != nil {
			return generationJournal{}, fmt.Errorf("protect Docker build context in %s: %w", ignore.path, err)
		}
	}
	operations := composePublicationOperations(deploy, ignore.path, data)
	return prepareScopedGenerationPublication(ctx, root, operations, composePublicationScope, func(ctx context.Context, phase generationPublicationPhase, journal generationJournal) error {
		if phase == generationBeforeCommit {
			if err := ignore.revalidateApplied(root, data, journal); err != nil {
				return fmt.Errorf("validate Docker ignore before committing Compose outputs: %w", err)
			}
			return ctx.Err()
		}
		return ignore.revalidatePublication(ctx, root, data, phase == generationBeforeApply)
	})
}

type composeOutputObservation struct {
	path string
	data []byte
	info os.FileInfo
}

// Both generated files must already match and the effective ignore must
// need no update. The project guard covers inspection, sync and validation.
func retainCurrentComposeOutputs(ctx context.Context, root *os.Root, deploy *codegen.DeployFiles, ignore composeIgnoreSnapshot) (bool, error) {
	outputs := [...]composeOutputObservation{
		{path: composeDockerfile, data: deploy.Dockerfile},
		{path: composeYAML, data: deploy.DockerCompose},
	}
	for i := range outputs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		same, err := outputs[i].observe(root)
		if err != nil || !same {
			return false, err
		}
	}
	if sameGenerationPath(outputs[0].info, outputs[1].info) {
		return false, nil
	}
	for _, output := range outputs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := output.sync(root); err != nil {
			return false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := syncGenerationDirectory(root, "."); err != nil {
		return false, fmt.Errorf("sync Compose publication directory: %w", err)
	}
	if err := ignore.syncRetained(ctx, root); err != nil {
		return false, err
	}
	for _, output := range outputs {
		if err := output.revalidate(root); err != nil {
			return false, err
		}
	}
	return true, ctx.Err()
}

func (output *composeOutputObservation) observe(root *os.Root) (bool, error) {
	info, err := generationPathInfo(root, output.path)
	if err != nil || info == nil {
		return false, output.writeError(err)
	}
	same, err := filepublish.ObservedContentsEqual(root, output.path, info, output.data)
	if same {
		output.info = info
	}
	return same, output.writeError(err)
}

func (output composeOutputObservation) sync(root *os.Root) error {
	return output.writeError(filepublish.SyncObservedFile(root, output.path, output.info, errComposeOutputChanged))
}

var errComposeOutputChanged = errors.New("Compose output changed during publication")

func (output composeOutputObservation) revalidate(root *os.Root) error {
	same, err := retainedGenerationContentsEqual(root, output.path, output.info, output.data)
	if err == nil && !same {
		err = errComposeOutputChanged
	}
	return output.writeError(err)
}

func (output composeOutputObservation) writeError(err error) error {
	if err == nil {
		return nil
	}
	return newGenerationErrorContext("", output.path, true).wrap(err)
}

func composePublicationOperations(deploy *codegen.DeployFiles, ignore string, data []byte) []generationFile {
	operations := make([]generationFile, 0, 3)
	if data != nil {
		// Bootstrap protection without replacing an editor's save.
		operations = append(operations, generationFile{
			path: ignore, data: data, action: createGeneratedFile,
			errorContext: "protect Docker build context in " + ignore,
		})
	}
	return append(operations,
		generationFile{path: composeDockerfile, data: deploy.Dockerfile, action: replaceGeneratedFile, errorContext: "write " + composeDockerfile},
		generationFile{path: composeYAML, data: deploy.DockerCompose, action: replaceGeneratedFile, errorContext: "write " + composeYAML})
}

type composeIgnoreSnapshot struct {
	path string
	info os.FileInfo
}

func effectiveComposeIgnore(root *os.Root) (composeIgnoreSnapshot, error) {
	specific, err := generationPathInfo(root, composeDockerfileIgnore)
	if err != nil || specific != nil {
		return composeIgnoreSnapshot{path: composeDockerfileIgnore, info: specific}, err
	}
	info, err := generationPathInfo(root, composeDockerIgnore)
	return composeIgnoreSnapshot{path: composeDockerIgnore, info: info}, err
}

func (snapshot composeIgnoreSnapshot) revalidate(root *os.Root) error {
	current, err := effectiveComposeIgnore(root)
	if err != nil {
		return err
	}
	if current.path != snapshot.path || !sameComposeFileObservation(snapshot.info, current.info) {
		return fmt.Errorf("effective Docker ignore file changed during generation (%s to %s)", snapshot.path, current.path)
	}
	return nil
}

func (snapshot composeIgnoreSnapshot) revalidatePublication(ctx context.Context, root *os.Root, update []byte, publishing bool) error {
	if update != nil {
		return snapshot.revalidate(root)
	}
	if publishing {
		// New outputs depend on the existing rules surviving a crash.
		return snapshot.syncRetained(ctx, root)
	}
	return snapshot.revalidateRetained(root)
}

func (snapshot composeIgnoreSnapshot) revalidateApplied(root *os.Root, update []byte, journal generationJournal) error {
	if update == nil {
		return snapshot.revalidateRetained(root)
	}
	for _, entry := range journal.Entries {
		if entry.Path != snapshot.path || entry.Stage == "" {
			continue
		}
		staged, err := generationEntryAnchor(root, journal.transaction, entry.Stage, entry.stageRecordPath)
		if err != nil {
			return err
		}
		if staged.Size() != int64(len(composeEnvironmentRules)) {
			return fmt.Errorf("%w (%s)", errComposeIgnoreChanged, snapshot.path)
		}
		snapshot.info = staged
		return snapshot.revalidateRetained(root)
	}
	return fmt.Errorf("Docker ignore file is missing from publication journal (%s)", snapshot.path)
}

func (snapshot composeIgnoreSnapshot) revalidateRetained(root *os.Root) error {
	return snapshot.checkRetained(root, false)
}

func (snapshot composeIgnoreSnapshot) syncRetained(ctx context.Context, root *os.Root) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := snapshot.checkRetained(root, true); err != nil {
		return fmt.Errorf("sync retained Docker ignore %s: %w", snapshot.path, err)
	}
	return nil
}

var errComposeIgnoreChanged = errors.New("Docker ignore rules changed during generation")

func (snapshot composeIgnoreSnapshot) checkRetained(root *os.Root, durable bool) (err error) {
	reader, opened, err := filepublish.OpenExistingReadOnly(root, snapshot.path, snapshot.info)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	present, err := composeEnvironmentRulesPresent(reader, opened.Size())
	if err != nil {
		return err
	}
	if !sameComposeFileObservation(snapshot.info, opened) {
		return fmt.Errorf("%w (%s)", errComposeIgnoreChanged, snapshot.path)
	}
	if !present {
		return fmt.Errorf("%w (%s): add .env and .env.local as the final rules", errComposeIgnoreChanged, snapshot.path)
	}
	if durable {
		return errors.Join(syncComposeIgnore(root, snapshot.path, reader, opened), snapshot.revalidate(root))
	}
	return snapshot.revalidate(root)
}

func sameComposeFileObservation(left, right os.FileInfo) bool {
	return sameGenerationPath(left, right) && (left == nil ||
		left.Size() == right.Size() && left.Mode() == right.Mode() && left.ModTime().Equal(right.ModTime()))
}

func planComposeIgnore(root *os.Root) (composeIgnoreSnapshot, []byte, error) {
	snapshot, err := effectiveComposeIgnore(root)
	if err != nil {
		return snapshot, nil, err
	}
	if snapshot.info == nil {
		return snapshot, []byte(composeEnvironmentRules), nil
	}
	return snapshot, nil, nil
}

func composeEnvironmentRulesPresent(file *os.File, size int64) (bool, error) {
	if size < int64(len(composeEnvironmentRules)) {
		return false, nil
	}
	var tail [len(composeEnvironmentRules) + 1]byte
	offset := max(size-int64(len(tail)), 0)
	data := tail[:size-offset]
	if _, err := file.ReadAt(data, offset); err != nil {
		return false, err
	}
	return string(data) == composeEnvironmentRules || string(data) == "\n"+composeEnvironmentRules, nil
}

func runDeployHelm(ctx context.Context) error {
	backends, err := generationBackends()
	if err != nil {
		return err
	}
	schemaFiles, err := findSchemaFiles()
	if err != nil {
		return err
	}
	files, err := parseAllFiles(schemaFiles)
	if err != nil {
		return err
	}
	result, err := analyzeFiles(files)
	if err != nil {
		return err
	}

	modulePath, err := goModulePath()
	if err != nil {
		return err
	}
	projectName := modulePath
	if idx := strings.LastIndex(projectName, "/"); idx >= 0 {
		projectName = projectName[idx+1:]
	}
	if projectName == "" {
		projectName = "luxo"
	}

	helm, err := codegen.GenerateHelmFilesWithOptions(result, projectName, codegen.HelmOptions{
		Backends:            backends,
		GatewayAPITransport: os.Getenv("LUXO_API_TRANSPORT"),
	})
	if err != nil {
		return err
	}
	if helm == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return reportNoDeployModules(findGeneratedHelmArtifact)
	}

	green := "\033[32m"
	reset := "\033[0m"

	paths, retired, err := publishHelmChart(ctx, helm.Files)
	if err != nil {
		return err
	}
	for _, path := range paths {
		fmt.Printf("  %s+%s %s/%s\n", green, reset, helmChartDirectory, filepath.ToSlash(path))
	}
	for _, path := range retired {
		fmt.Printf("  - %s/%s\n", helmChartDirectory, filepath.ToSlash(path))
	}

	fmt.Printf("\n%s✓ Helm chart generated%s\n", green, reset)
	fmt.Printf("  Run: helm install %s deploy/helm/\n\n", projectName)
	return nil
}

func reportNoDeployModules(find func(*os.Root) (string, error)) error {
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	path, findErr := find(root)
	if err := rejectStaleDeploymentArtifact(path, errors.Join(findErr, root.Close())); err != nil {
		return err
	}
	fmt.Println("No modules found / 未找到模块")
	return nil
}

func rejectStaleDeploymentArtifact(path string, err error) error {
	if err != nil {
		return fmt.Errorf("inspect existing deployment artifacts: %w", err)
	}
	if path != "" {
		return fmt.Errorf("no runtime modules found. Existing Luxo deployment artifact %q is stale. Review or retire the previous deployment before applying it", filepath.ToSlash(path))
	}
	return nil
}

func findGeneratedDeploymentFile(root *os.Root, names ...string) (string, error) {
	for _, name := range names {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if owned, err := observeDeploymentFile(root, name, info); err != nil || owned {
			return name, err
		}
	}
	return "", nil
}

func observeDeploymentFile(root *os.Root, name string, info os.FileInfo) (bool, error) {
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("deployment artifact must be a regular file: %s", filepath.Join(root.Name(), name))
	}
	file, _, err := filepublish.OpenExistingReadOnly(root, name, info)
	if err != nil {
		return false, err
	}
	if name == helmValuesSchema {
		return readDeploymentMarker(file, codegen.HelmValuesSchemaHeader)
	}
	return readDeploymentMarker(file, codegen.HelmGeneratedFileComment)
}
