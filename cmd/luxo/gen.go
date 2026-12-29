package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/light-speak/luxo/internal/projectfiles"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	luxenv "github.com/light-speak/luxo/pkg/lux/env"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/spf13/cobra"
)

var genCmd = &cobra.Command{
	Use:   "gen",
	Short: "Generate Go code from origin/*.luxo / 从 origin/*.luxo 生成 Go 代码",
	Long: `Parse all .luxo files in origin/ and generate Go code for each service module.
解析 origin/ 下的所有 .luxo 文件，为每个服务模块生成 Go 代码。

Generated files (*.gen.go) are written to service/<module>/luxo/.
生成的文件 (*.gen.go) 写入 service/<module>/luxo/。

Generation can retain unchanged files. Do not edit generated files.
生成时可以保留未变化的文件。请勿编辑生成文件。

Example / 示例:
  luxo gen`,
	Args: cobra.NoArgs,
	RunE: runGen,
}

var (
	allowBreaking   bool
	checkGeneration bool
	baseLockPath    string
)

func init() {
	genCmd.Flags().BoolVar(&allowBreaking, "allow-breaking", false, "Accept breaking wire-contract changes / 接受破坏性协议变更")
	genCmd.Flags().BoolVar(&checkGeneration, "check", false, "Check all generated outputs without writing / 只读检查所有生成产物")
	genCmd.Flags().StringVar(&baseLockPath, "base-lock", "", "Check IDs and contracts against a protected v3 lock / 按受保护的 v3 锁核对编号与契约")
	rootCmd.AddCommand(genCmd)
}

func runGen(cmd *cobra.Command, _ []string) error {
	if cmd != nil && baseLockPath == "" && cmd.Flags().Changed("base-lock") {
		return errors.New("--base-lock requires a non-empty path / 请指定受保护的基线锁路径")
	}
	ctx := context.Background()
	if cmd != nil && cmd.Context() != nil {
		ctx = cmd.Context()
	}
	options := generationOptions{allowBreaking: allowBreaking, baseLockPath: baseLockPath}
	if checkGeneration {
		if err := checkGeneratedFilesWithOptions(ctx, options); err != nil {
			return err
		}
		fmt.Println("Generated outputs match / 生成产物与源码一致")
		return nil
	}
	total, origins, err := generateProject(ctx, os.Stdout, options)
	if err != nil {
		return err
	}
	green := "\033[32m"
	dim := "\033[2m"
	bold := "\033[1m"
	reset := "\033[0m"
	fmt.Printf("\n%s%s✓ %d file(s) generated from %d origin(s)%s\n", bold, green, total, origins, reset)
	fmt.Printf("  %s%d 个 origin 生成了 %d 个文件%s\n\n", dim, origins, total, reset)
	return nil
}

type generationOptions struct {
	allowBreaking bool
	baseLockPath  string
}

func generateProject(ctx context.Context, output io.Writer, options generationOptions) (total, origins int, err error) {
	err = executeGenerationPlanWithOutput(ctx, output, func(root *os.Root, plan *generationPlan) error {
		var planErr error
		total, origins, planErr = planGenerationWithOptions(root, plan, options)
		return planErr
	})
	return total, origins, err
}

func planGenerationWithOptions(root *os.Root, plan *generationPlan, options generationOptions) (int, int, error) {
	// Generation can run before application tests in the same process. Do not
	// export the application's credentials or tool settings to child processes.
	values, err := luxenv.ReadFile(".env")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 0, fmt.Errorf("load generation environment: %w", err)
	}
	get := func(key string) string { return luxenv.GetOrDefault(key, values[key]) }
	driver := get("DATABASE_DRIVER")
	backends, err := selectGenerationBackends(get)
	if err != nil {
		return 0, 0, err
	}
	schemaFiles, err := findSchemaFiles()
	if err != nil {
		return 0, 0, err
	}

	files, err := parseAllFiles(schemaFiles)
	if err != nil {
		return 0, 0, err
	}

	result, err := analyzeFiles(files)
	if err != nil {
		return 0, 0, err
	}
	files = result.Files
	if err := backends.Validate(result); err != nil {
		return 0, 0, err
	}

	if err := checkStoredEncryption(result, driver); err != nil {
		return 0, 0, err
	}
	modulePath, err := goModulePath()
	if err != nil {
		return 0, 0, err
	}

	lf, contract, err := plan.prepareUpdatedLockFileWithOptions(files, options)
	if err != nil {
		return 0, 0, err
	}

	ids := lf.IDs()
	generator, err := contract.NewGenerator(ids, codegen.DBDriver(driver), modulePath)
	if err != nil {
		return 0, 0, err
	}

	// Group files by module — directory name or file name without .luxo.
	modules := groupByModule(files)
	layout, err := projectServiceLayout(root, modules)
	if err != nil {
		return 0, 0, err
	}
	generator = generator.WithServiceLayout(layout)
	backends = backends.WithServiceLayout(layout)
	totalFiles, err := planModules(plan, result, generator, modulePath, modules)
	if err != nil {
		return 0, 0, err
	}
	if err := contract.CheckModules(plan.modules, ids); err != nil {
		return 0, 0, err
	}
	if modulePath != "" {
		entries, err := planEntryPoints(plan, result, modulePath, backends)
		if err != nil {
			return 0, 0, err
		}
		totalFiles += entries
	}
	if err := planSchemaJSON(plan, result, generator); err != nil {
		return 0, 0, fmt.Errorf("export schema: %w", err)
	}
	totalFiles++
	lockData, err := lf.Encode()
	if err != nil {
		return 0, 0, fmt.Errorf("encode luxo.lock: %w", err)
	}
	plan.write("luxo.lock", lockData, replaceGeneratedFile, "save luxo.lock / 保存 luxo.lock 失败", generatedFileReady)
	return totalFiles, len(schemaFiles), nil
}

func checkStoredEncryption(result *semantic.Result, driver string) error {
	const path = "migrations/.state.json"
	state, err := codegen.LoadState(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if !state.HasEncryptedColumns() {
		return nil
	}
	dialect, err := dialectForDriver(driver)
	if err != nil {
		return err
	}
	next, err := computeMigrationState(result, dialect)
	if err != nil {
		return err
	}
	return state.CheckEncryptedColumns(next)
}

func planEntryPoints(plan *generationPlan, result *semantic.Result, modulePath string, backends codegen.EntryBackends) (int, error) {
	if err := planEmbeddedEntry(plan, result, modulePath, backends); err != nil {
		return 0, err
	}
	backends = backends.WithRPCModules(plan.modules)
	moduleEntries, err := codegen.GenerateModuleEntryFilesChecked(result, modulePath, backends)
	if err != nil {
		return 0, err
	}
	for module, source := range moduleEntries {
		if err := planEntryFile(plan, filepath.FromSlash(codegen.ModuleEntryDirectory(module)), source); err != nil {
			return 0, err
		}
	}
	gateway, err := codegen.GenerateGatewayEntryChecked(result, modulePath, backends)
	if err != nil {
		return 0, err
	}
	total := 1 + len(moduleEntries)
	if gateway != nil {
		if err := planEntryFile(plan, filepath.Join("lucis", "gateway"), gateway); err != nil {
			return 0, err
		}
		total++
	}
	return total, planStaleEntries(plan, moduleEntries, gateway != nil)
}

func planEntryFile(plan *generationPlan, directory string, source []byte) error {
	if _, err := inspectGenerationDirectory(directory); err != nil {
		return fmt.Errorf("create %s: %w", directory, err)
	}
	path := filepath.Join(directory, "main.gen.go")
	plan.writeGenerated(path, source, replaceGeneratedFile, generatedFileAdded)
	return nil
}

func loadGenerationEnvironment(path string) error {
	if err := luxenv.Load(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("load generation environment: %w", err)
	}
	return nil
}

func generationBackends() (codegen.EntryBackends, error) {
	if err := loadGenerationEnvironment(".env"); err != nil {
		return codegen.EntryBackends{}, err
	}
	return selectGenerationBackends(os.Getenv)
}

func selectGenerationBackends(get func(string) string) (codegen.EntryBackends, error) {
	selected := codegen.EntryBackends{
		Events: get("LUXO_EVENT_BACKEND"),
		Queue:  get("LUXO_QUEUE_BACKEND"),
		Cache:  get("LUXO_CACHE_BACKEND"),
	}
	if backend := get("LUXO_RATE_LIMIT_BACKEND"); backend != "" {
		return selectRateLimit(selected, backend)
	}
	return selected, nil
}

// An independently built CLI can still be linked against the previous core.
// Never let it emit process-local quotas for an explicit Redis selection.
func selectRateLimit(selection any, backend string) (codegen.EntryBackends, error) {
	selector, ok := selection.(interface {
		WithRateLimit(string) (codegen.EntryBackends, error)
	})
	if !ok {
		return codegen.EntryBackends{}, errors.New("LUXO_RATE_LIMIT_BACKEND requires matching Luxo CLI and core versions with rate limit backend support")
	}
	return selector.WithRateLimit(backend)
}

func findSchemaFiles() ([]string, error) {
	entries, err := os.ReadDir("origin")
	if err != nil {
		return nil, fmt.Errorf("read origin/: %w\n读取 origin/ 失败: %w", err, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && projectfiles.IsSourceName(e.Name()) {
			// AST file names use slash-delimited origin paths on every platform.
			files = append(files, filepath.ToSlash(filepath.Join("origin", e.Name())))
		} else if e.IsDir() {
			if e.Name() == "origin" && projectfiles.HasMarker("origin", os.Lstat) {
				continue
			}
			// Directory module: origin/user/*.luxo
			moduleDir := filepath.Join("origin", e.Name())
			subEntries, err := os.ReadDir(moduleDir)
			if err != nil {
				return nil, err
			}
			for _, se := range subEntries {
				if !se.IsDir() && projectfiles.IsSourceName(se.Name()) {
					files = append(files, filepath.ToSlash(filepath.Join(moduleDir, se.Name())))
				}
			}
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .luxo files found in origin/\norigin/ 下没有 .luxo 文件")
	}
	return files, nil
}

// groupByModule groups parsed files by module name.
// origin/user.luxo → module "user" with 1 file
// origin/user/model.luxo + origin/user/auth.luxo → module "user" with 2 merged files
func groupByModule(files []*ast.File) map[string][]*ast.File {
	modules := make(map[string][]*ast.File)
	for _, file := range files {
		// file.Name is the path like "origin/user/model.luxo" or "origin/user.luxo"
		rel := strings.TrimPrefix(file.Name, "origin/")
		parts := strings.Split(rel, "/")
		var moduleName string
		if len(parts) == 1 {
			// Single file: origin/user.luxo → module "user"
			moduleName = strings.TrimSuffix(parts[0], ".luxo")
		} else {
			// Directory: origin/user/model.luxo → module "user"
			moduleName = parts[0]
		}
		modules[moduleName] = append(modules[moduleName], file)
	}
	return modules
}

func parseAllFiles(paths []string) ([]*ast.File, error) {
	var files []*ast.File
	for _, path := range paths {
		file, err := parseFile(path)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func analyzeFiles(files []*ast.File) (*semantic.Result, error) {
	policies, err := loadCachePolicies(cachepolicy.Filename)
	if err != nil {
		return nil, err
	}
	result := semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
	if len(result.Errors) > 0 {
		for _, e := range result.Errors {
			fmt.Fprintf(os.Stderr, "error: %s:%d: %s\n", e.Pos.File, e.Pos.Line, e.Message)
		}
		return nil, fmt.Errorf("%d error(s) / %d 个错误", len(result.Errors), len(result.Errors))
	}
	for _, w := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s:%d: %s\n", w.Pos.File, w.Pos.Line, w.Message)
	}
	return semantic.CompilationView(result)
}

func loadCachePolicies(path string) (*cachepolicy.Catalog, error) {
	return cachepolicy.Load(path)
}

func (p *generationPlan) prepareUpdatedLockFileWithOptions(files []*ast.File, options generationOptions) (*lockfile.LockFile, *codegen.WirePlan, error) {
	lf, input, err := lockfile.LoadSnapshot("luxo.lock")
	if err != nil {
		return nil, nil, fmt.Errorf("load luxo.lock: %w", err)
	}
	plan, err := codegen.CompileWire(files)
	if err != nil {
		return nil, nil, fmt.Errorf("compile wire contract: %w", err)
	}
	if err := validateWireCompatibility(lf, plan.Catalog, options.allowBreaking); err != nil {
		return nil, nil, err
	}
	var base *lockfile.LockFile
	if options.baseLockPath != "" {
		base, err = lockfile.LoadExisting(options.baseLockPath)
		if err != nil {
			return nil, nil, fmt.Errorf("load baseline %s: %w", options.baseLockPath, err)
		}
		if err := validateWireCompatibility(base, plan.Catalog, options.allowBreaking); err != nil {
			return nil, nil, err
		}
	}
	if err := lf.UpdateAgainst(plan.Catalog, base); err != nil {
		return nil, nil, fmt.Errorf("update luxo.lock: %w", err)
	}
	p.lockInput = input
	return lf, plan, nil
}

func validateWireCompatibility(lf *lockfile.LockFile, contract lockfile.Contract, allow bool) error {
	changes := lf.BreakingChanges(contract)
	if len(changes) == 0 || allow {
		return nil
	}
	var message strings.Builder
	message.WriteString("breaking binary contract changes detected / 检测到破坏性二进制协议变更:\n")
	for _, change := range changes {
		fmt.Fprintf(&message, "  - %s\n", change)
	}
	message.WriteString("rerun with --allow-breaking only after coordinating every consumer / 仅在所有消费端协调升级后使用 --allow-breaking")
	return fmt.Errorf("%s", message.String())
}

func generateModules(result *semantic.Result, generator *codegen.GeneratorContext) (int, error) {
	modulePath, err := goModulePath()
	if err != nil {
		return 0, err
	}
	var total int
	err = executeGenerationPlan(context.Background(), func(plan *generationPlan) error {
		var err error
		total, err = planModules(plan, result, generator, modulePath, groupByModule(result.Files))
		return err
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

func planModules(plan *generationPlan, result *semantic.Result, generator *codegen.GeneratorContext, modulePath string, modules map[string][]*ast.File) (int, error) {
	files := result.Files
	if err := planSharedEnums(plan, generator); err != nil {
		return 0, err
	}

	// Collect @soft model names across ALL modules (for cross-module DataLoader filtering)
	softModels := make(map[string]bool)
	for _, file := range files {
		for _, m := range file.Models {
			if codegen.IsSoftDelete(m) {
				softModels[m.Name] = true
			}
		}
	}
	plan.modules = make(map[string]*codegen.GenerateResult, len(modules))
	commonGlobals := commonModuleGlobals(modules["common"])

	total := 0
	for moduleName, moduleFiles := range modules {
		sharedGlobals := commonGlobals
		if moduleName == "common" {
			sharedGlobals = nil
		}
		singleResult := moduleCompilationResult(result, moduleFiles, sharedGlobals)
		count, err := planServiceModule(plan, generator, singleResult, moduleName, modulePath, softModels)
		if err != nil {
			return 0, err
		}
		total += count
	}
	return total, nil
}

func planServiceModule(plan *generationPlan, generator *codegen.GeneratorContext, result *semantic.Result, moduleName, modulePath string, softModels map[string]bool) (int, error) {
	directory := generator.ServiceDirectory(moduleName)
	outDir := filepath.Join("service", directory, "luxo")
	exists, err := inspectGenerationDirectory(outDir)
	if err != nil {
		return 0, fmt.Errorf("create %s: %w", outDir, err)
	}
	generated, err := generator.Generate(result, "luxo", softModels)
	if err != nil {
		return 0, fmt.Errorf("generate module %s: %w", moduleName, err)
	}
	plan.modules[moduleName] = generated
	plan.reserveInitialWrites(len(generated.Files))
	for name, source := range generated.Files {
		path := filepath.Join(outDir, name)
		plan.writeGenerated(path, source, replaceGeneratedFile, generatedFileAdded)
	}
	// A first run has no stale files to remove.
	if exists {
		if _, err := visitStaleGenFiles(outDir, generated.Files, func(path string) error {
			plan.remove(path, "remove stale "+filepath.Base(path), generatedFileRemoved)
			return nil
		}); err != nil {
			return 0, err
		}
	}
	// Data-only modules have no App and cannot host a native resolver.
	if _, hasApp := generated.Files["app.gen.go"]; hasApp {
		if err := planResolver(plan, directory, modulePath); err != nil {
			return 0, err
		}
	}
	return len(generated.Files), nil
}

func planResolver(plan *generationPlan, moduleName, modulePath string) error {
	dir := filepath.Join("service", moduleName, "resolver")
	path := filepath.Join(dir, "resolver.go")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return err
	}
	if _, err := inspectGenerationDirectory(dir); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	source := fmt.Sprintf("package resolver\n\nimport luxo %q\n\n// Setup registers @native resolvers.\nfunc Setup(app *luxo.App) {}\n",
		modulePath+"/service/"+moduleName+"/luxo")
	plan.writeGenerated(path, []byte(source), createGeneratedFile, generatedFileAdded)
	return nil
}

// visitStaleGenFiles visits obsolete *.gen.go files carrying Luxo's generated
// header and returns the names passed to remove.
func visitStaleGenFiles(dir string, written map[string][]byte, remove func(string) error) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var removed []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".gen.go") {
			continue
		}
		if _, ok := written[name]; ok {
			continue
		}
		removedFile, err := visitMarkedEntry(filepath.Join(dir, name), remove)
		if err != nil {
			return nil, fmt.Errorf("remove stale %s: %w", name, err)
		}
		if removedFile {
			removed = append(removed, name)
		}
	}
	return removed, nil
}

func planStaleEntries(plan *generationPlan, expected map[string][]byte, hasRuntime bool) error {
	return visitStaleEntryFiles(expected, hasRuntime, func(path string) error {
		plan.remove(path, "clean stale entry "+path, "-")
		return nil
	})
}

func visitStaleEntryFiles(expected map[string][]byte, hasRuntime bool, remove func(string) error) error {
	const root = "lucis"
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("lucis must be a real directory for generated entry cleanup")
	}
	keep := make(map[string][]string, len(expected)+2)
	remember := func(dir string) {
		key := strings.ToLower(dir)
		keep[key] = append(keep[key], dir)
	}
	for name := range expected {
		remember(filepath.FromSlash(codegen.ModuleEntryDirectory(name)))
	}
	if hasRuntime {
		remember(filepath.Join(root, "app"))
		remember(filepath.Join(root, "gateway"))
	}
	if err := cleanEntryDirectories(root, keep, false, remove); err != nil {
		return err
	}
	modules := filepath.Join(root, "modules")
	info, err = os.Lstat(modules)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return err
	}
	return cleanEntryDirectories(modules, keep, true, remove)
}

func cleanEntryDirectories(parent string, keep map[string][]string, aliasesOnly bool, remove func(string) error) error {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		dir := filepath.Join(parent, name)
		if aliasesOnly && codegen.ModuleEntryDirectory(name) != filepath.ToSlash(dir) {
			continue
		}
		expected, err := matchesEntryDirectory(dir, keep[strings.ToLower(dir)], entry)
		if err != nil {
			return err
		}
		if expected {
			continue
		}
		path := filepath.Join(dir, "main.gen.go")
		_, err = visitMarkedEntry(path, remove)
		if err != nil {
			return fmt.Errorf("clean stale entry %s: %w", path, err)
		}
	}
	return nil
}

func matchesEntryDirectory(dir string, expected []string, entry os.DirEntry) (bool, error) {
	for _, name := range expected {
		if dir == name {
			return true, nil
		}
		// The directory may retain its old spelling on a case-insensitive filesystem.
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		actual, err := entry.Info()
		if err != nil {
			return false, err
		}
		if os.SameFile(info, actual) {
			return true, nil
		}
	}
	return false, nil
}

func visitMarkedEntry(path string, remove func(string) error) (bool, error) {
	marked, err := isMarkedGeneratedFile(path)
	if err != nil || !marked {
		return false, err
	}
	if err := remove(path); err != nil {
		return false, err
	}
	return true, nil
}

func isMarkedGeneratedFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	return readGeneratedFileMarker(file)
}

func readGeneratedFileMarker(file *os.File) (bool, error) {
	const marker = "// Code generated by luxo. DO NOT EDIT."
	var header [len(marker) + 2]byte
	line := header[:len(marker)+1]
	_, readErr := io.ReadFull(file, line)
	if readErr == nil && string(line) == marker+"\r" {
		_, readErr = io.ReadFull(file, header[len(line):])
	}
	if err := file.Close(); err != nil {
		return false, err
	}
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return false, readErr
	}
	return string(line) == marker+"\n" || string(header[:]) == marker+"\r\n", nil
}

func generateSharedEnums(generator *codegen.GeneratorContext) error {
	return executeGenerationPlan(context.Background(), func(plan *generationPlan) error {
		return planSharedEnums(plan, generator)
	})
}

func planSharedEnums(plan *generationPlan, generator *codegen.GeneratorContext) error {
	source, err := generator.GenerateSharedEnums()
	if err != nil {
		return err
	}
	directory := filepath.Join("internal", "luxotypes")
	for _, path := range []string{"internal", directory} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("shared enum directory must be a real directory: %s", path)
		}
	}
	path := filepath.Join(directory, "enum.gen.go")
	if source == nil {
		_, err := visitMarkedEntry(path, func(path string) error {
			plan.remove(path, "clean stale shared enum "+path, "")
			return nil
		})
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		marked, err := isMarkedGeneratedFile(path)
		if err != nil {
			return err
		}
		if !marked {
			return fmt.Errorf("refusing to overwrite unowned shared enum file: %s", path)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	plan.writeGenerated(path, source, replaceGeneratedFile, "")
	return nil
}

// A missing module file preserves service-only generation and deploy defaults.
func goModulePath() (string, error) {
	path, err := readModulePath()
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read go.mod module path: %w", err)
	}
	return path, nil
}

func generateEntry(result *semantic.Result, modulePath string, backends ...codegen.EntryBackends) error {
	return executeGenerationPlan(context.Background(), func(plan *generationPlan) error {
		return planEmbeddedEntry(plan, result, modulePath, backends...)
	})
}

func planEmbeddedEntry(plan *generationPlan, result *semantic.Result, modulePath string, backends ...codegen.EntryBackends) error {
	src, err := codegen.GenerateEntryFileChecked(result, modulePath, backends...)
	if err != nil {
		return fmt.Errorf("generate embedded entry: %w", err)
	}
	if src == nil {
		return nil
	}
	return planEntryFile(plan, filepath.Join("lucis", "app"), src)
}

func exportSchemaJSON(result *semantic.Result, generator *codegen.GeneratorContext) error {
	return executeGenerationPlan(context.Background(), func(plan *generationPlan) error {
		return planSchemaJSON(plan, result, generator)
	})
}

func planSchemaJSON(plan *generationPlan, result *semantic.Result, generator *codegen.GeneratorContext) error {
	enums := codegen.CollectEnumsFromResult(result)
	data, err := generator.BuildSchemaJSON(result, enums)
	if err != nil {
		return err
	}
	plan.write("luxo.schema.json", data, replaceGeneratedFile, "export schema", generatedFileReady)
	return nil
}

func parseFile(path string) (*ast.File, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	// Schema module names use slash-separated paths across platforms.
	path = filepath.ToSlash(path)
	l := lexer.New(string(content), path)
	tokens, lexErrs := l.Tokenize()
	if len(lexErrs) > 0 {
		for _, e := range lexErrs {
			fmt.Fprintf(os.Stderr, "error: %s\n", e)
		}
		return nil, fmt.Errorf("%d lexer error(s) in %s", len(lexErrs), path)
	}

	p := parser.New(tokens)
	file, parseErrs := p.Parse(path)
	if len(parseErrs) > 0 {
		for _, e := range parseErrs {
			fmt.Fprintf(os.Stderr, "error: %s\n", e)
		}
		return nil, fmt.Errorf("%d parser error(s) in %s", len(parseErrs), path)
	}

	return file, nil
}
