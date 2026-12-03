package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
		deploy, err = planComposeDeployment()
		if err != nil {
			return err
		}
		if err := checkGenerationProject(root); err != nil {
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

func planComposeDeployment() (*codegen.DeployFiles, error) {
	if err := loadGenerationEnvironment(".env"); err != nil {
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

	return codegen.GenerateDeployFilesChecked(result, projectName, generationBackends())
}

const (
	composePublicationScope      generationPublicationScope = "compose"
	composeDockerfile                                       = "Dockerfile"
	composeYAML                                             = "docker-compose.yml"
	composeDockerIgnore                                     = ".dockerignore"
	composeDockerfileIgnore                                 = "Dockerfile.dockerignore"
	composeEnvironmentRules                                 = ".env\n.env.local\n"
	composeEnvironmentRuleSuffix                            = "\n" + composeEnvironmentRules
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
	}
	operations := composePublicationOperations(deploy, ignore.path, data)
	return prepareScopedGenerationPublication(ctx, root, operations, composePublicationScope, func(ctx context.Context, publishing bool) error {
		return ignore.revalidatePublication(ctx, root, data, publishing)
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
	for _, output := range outputs {
		if err := output.revalidate(root); err != nil {
			return false, err
		}
	}
	if err := ignore.syncRetained(ctx, root); err != nil {
		return false, err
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
		// Protect the build context before the new Dockerfile is visible.
		operations = append(operations, generationFile{
			path: ignore, data: data, action: replaceGeneratedFile,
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
	if err := snapshot.revalidate(root); err != nil || snapshot.info == nil {
		return err
	}
	if update == nil {
		if publishing {
			// New outputs depend on the existing rules surviving a crash.
			return snapshot.syncRetained(ctx, root)
		}
		return snapshot.revalidateRetained(root)
	}
	// For an existing ignore, the update consists of the original bytes
	// followed by the protective suffix. Compare that original in place.
	original := update[:len(update)-len(composeEnvironmentRuleSuffix)]
	same, err := filepublish.ReadObservedContentsEqual(root, snapshot.path, snapshot.info, original)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("Docker ignore contents changed during generation (%s)", snapshot.path)
	}
	return snapshot.revalidate(root)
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
	if !present || !sameComposeFileObservation(snapshot.info, opened) {
		return fmt.Errorf("%w (%s)", errComposeIgnoreChanged, snapshot.path)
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
	opened, data, err := readComposeIgnoreUpdate(root, snapshot.path, snapshot.info)
	if err != nil {
		return snapshot, nil, fmt.Errorf("protect Docker build context in %s: %w", snapshot.path, err)
	}
	snapshot.info = opened
	return snapshot, data, nil
}

func readComposeIgnoreUpdate(root *os.Root, path string, expected os.FileInfo) (opened os.FileInfo, data []byte, err error) {
	reader, opened, err := filepublish.OpenExistingReadOnly(root, path, expected)
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	present, err := composeEnvironmentRulesPresent(reader, opened.Size())
	if err != nil {
		return nil, nil, err
	}
	if !present {
		data, err = io.ReadAll(reader)
		if err != nil {
			return nil, nil, err
		}
		// A separator handles an existing final line without a newline.
		data = append(data, composeEnvironmentRuleSuffix...)
	}
	current, err := root.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !sameComposeFileObservation(opened, current) {
		return nil, nil, fmt.Errorf("ignore file changed during generation")
	}
	return opened, data, nil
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
	if err := loadGenerationEnvironment(".env"); err != nil {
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

	helm, err := codegen.GenerateHelmFilesChecked(result, projectName, generationBackends())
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
	return readDeploymentMarker(file)
}
