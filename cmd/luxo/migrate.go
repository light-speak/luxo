package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/env"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/pg/migrate"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/spf13/cobra"
)

var migrateCmd = &cobra.Command{
	Use:   "migrate",
	Short: "Database migration commands / 数据库迁移命令",
	Long: `Manage database migrations.
管理数据库迁移。

Commands / 子命令:
  diff [name]    Generate migration from origin changes / 从 origin 变更生成迁移
  up             Apply pending migrations / 执行未执行的迁移
  encrypt        Preview or apply offline field encryption / 预览或执行离线字段加密
  status         Show migration status / 查看迁移状态
  verify         Verify origin tables, columns, primary keys, unique constraints, declared indexes and migrations / 验证 origin 表、列、主键、唯一约束、声明的索引及迁移
  reconcile      Inspect or resolve a migration attempt / 查看或处理迁移尝试`,
}

var migrateDiffCmd = &cobra.Command{
	Use:   "diff [name]",
	Short: "Generate migration SQL from origin diff / 从 origin 差异生成迁移 SQL",
	Long: `Compare current .luxo origin with the last migration state and generate SQL.
对比当前 .luxo origin 和上次迁移状态，生成差异 SQL。

Dangerous operations (DROP TABLE, DROP COLUMN) are commented out by default.
破坏性操作（DROP TABLE、DROP COLUMN）默认注释掉。

Example / 示例:
  luxo migrate diff
  luxo migrate diff add_user_avatar`,
	Args: cobra.MaximumNArgs(1),
	RunE: runMigrateDiff,
}

var dryRun bool

var migrateUpCmd = &cobra.Command{
	Use:   "up",
	Short: "Apply pending migrations / 执行未执行的迁移",
	Args:  cobra.NoArgs,
	RunE:  runMigrateUp,
}

var migrateDownCmd = &cobra.Command{
	Use:   "down [N]",
	Short: "Rollback last N migrations (default 1) / 回滚最近 N 次迁移（默认 1）",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runMigrateDown,
}

var migrateStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show migration status / 查看迁移状态",
	Args:  cobra.NoArgs,
	RunE:  runMigrateStatus,
}

var migrateVerifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Verify origin tables, columns, primary keys, unique constraints, declared indexes and migrations / 验证 origin 表、列、主键、唯一约束、声明的索引及迁移",
	Long:  "Compare live table and column names, column types and nullability, primary keys, unique constraints and declared indexes with origin. Check migration history and report pending migrations.\n对照 origin 检查数据库表名、列名、列类型及可空性、主键、唯一约束和声明的索引。检查迁移记录并报告待执行迁移。",
	Args:  cobra.NoArgs,
	RunE:  runMigrateVerify,
}

var migrateSquashCmd = &cobra.Command{
	Use:   "squash",
	Short: "Squash all migrations into one / 合并所有迁移为一个",
	Args:  cobra.NoArgs,
	RunE:  runMigrateSquash,
}

func init() {
	migrateUpCmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show SQL without executing / 显示 SQL 但不执行")
	migrateCmd.AddCommand(migrateDiffCmd)
	migrateCmd.AddCommand(migrateUpCmd)
	migrateCmd.AddCommand(migrateDownCmd)
	migrateCmd.AddCommand(migrateStatusCmd)
	migrateCmd.AddCommand(newMigrateReconcileCmd())
	migrateCmd.AddCommand(newMigrateEncryptCmd())
	migrateCmd.AddCommand(migrateVerifyCmd)
	migrateCmd.AddCommand(migrateSquashCmd)
	rootCmd.AddCommand(migrateCmd)
}

func runMigrateDiff(cmd *cobra.Command, args []string) error {
	green := "\033[32m"
	bold := "\033[1m"
	reset := "\033[0m"

	result, err := parseAndAnalyze()
	if err != nil {
		return err
	}

	if err := loadGenerationEnvironment(".env"); err != nil {
		return err
	}
	dialect, err := loadDialect()
	if err != nil {
		return err
	}
	desired, err := computeMigrationState(result, dialect)
	if err != nil {
		return err
	}

	current, err := codegen.LoadState("migrations/.state.json")
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}

	ops, err := diffMigrationState(current, desired)
	if err != nil {
		return fmt.Errorf("diff migration state: %w", err)
	}
	if len(ops) == 0 {
		fmt.Printf("\n  %s✓ No changes detected / 无变更%s\n\n", green, reset)
		return nil
	}

	name := codegen.AutoMigrationName(ops)
	if len(args) > 0 {
		name = args[0]
	}
	if err := validateMigrationName(name); err != nil {
		return err
	}

	ctx := context.Background()
	if cmd != nil {
		ctx = cmd.Context()
	}
	var migrationPath string
	err = withMigrationDirectory(ctx, func(dir *os.Root) error {
		state, current, err := loadMigrationState(dir)
		if err != nil {
			return fmt.Errorf("load state: %w", err)
		}
		ops, err = diffMigrationState(current, desired)
		if err != nil {
			return fmt.Errorf("diff migration state: %w", err)
		}
		if len(ops) == 0 {
			return nil
		}
		if len(args) == 0 {
			name = codegen.AutoMigrationName(ops)
		}
		migrationPath, err = state.publish(desired, func() (string, error) {
			return writeMigrationFileAt(dir, ops, desired, name, dialect)
		})
		return err
	})
	if err != nil {
		return err
	}
	if len(ops) == 0 {
		fmt.Printf("\n  %s✓ No changes detected / 无变更%s\n\n", green, reset)
		return nil
	}

	fmt.Printf("\n  %s%s✓ Migration generated / 迁移已生成%s\n\n", bold, green, reset)
	fmt.Printf("  %s+%s %s\n", green, reset, migrationPath)
	printDiffOps(ops)
	fmt.Println()
	return nil
}

func parseAndAnalyze() (*semantic.Result, error) {
	originFiles, err := findSchemaFiles()
	if err != nil {
		return nil, err
	}
	files, err := parseAllFiles(originFiles)
	if err != nil {
		return nil, err
	}
	return analyzeFiles(files)
}

func computeMigrationState(result *semantic.Result, dialect lux.Dialect) (*codegen.SchemaState, error) {
	state, err := codegen.ComputeState(result, codegen.CollectEnumsFromResult(result), dialect)
	if err != nil {
		return nil, fmt.Errorf("compute migration state: %w", err)
	}
	return state, nil
}

type migrationOutput struct {
	fileName string
	header   string
}

func writeMigrationFileAt(dir *os.Root, ops []codegen.DiffOp, desired *codegen.SchemaState, name string, dialect lux.Dialect) (string, error) {
	output, err := numberedMigration(name, func() (int, error) {
		return migrationSequence(readMigrationDirectory(dir))
	})
	if err != nil {
		return "", err
	}
	return writeMigrationOutputAt(dir, ops, desired, dialect, output)
}

func numberedMigration(name string, next func() (int, error)) (migrationOutput, error) {
	if err := validateMigrationName(name); err != nil {
		return migrationOutput{}, err
	}
	sequence, err := next()
	if err != nil {
		return migrationOutput{}, err
	}
	return migrationOutput{
		fileName: fmt.Sprintf("%s_%03d_%s.sql", time.Now().Format("20060102"), sequence, name),
		header:   "-- Migration: " + name + "\n-- Generated by luxo migrate diff\n\n",
	}, nil
}

func validateMigrationName(name string) error {
	if name == "" || strings.ContainsAny(name, "/\\\x00\r\n") || !utf8.ValidString(name) {
		return fmt.Errorf("migration name must be one non-empty UTF-8 filename component without line breaks: %q / 迁移名称必须是非空UTF-8文件名片段且不能换行", name)
	}
	return nil
}

func writeMigrationOutputAt(dir *os.Root, ops []codegen.DiffOp, desired *codegen.SchemaState, dialect lux.Dialect, output migrationOutput) (string, error) {
	if !filepath.IsLocal(output.fileName) || filepath.Base(output.fileName) != output.fileName {
		return "", fmt.Errorf("migration output must be one filename: %q", output.fileName)
	}
	up, down, err := codegen.GenerateMigrationSQL(ops, desired, dialect)
	if err != nil {
		return "", fmt.Errorf("generate migration SQL: %w", err)
	}
	const upHeader = "-- ====== UP ======\n\n"
	downHeader := "\n-- ====== DOWN ======\n\n"
	if codegen.RequiresEncryptionConversion(ops) {
		downHeader = "\n-- ====== MANUAL DOWN ======\n\n-- @encrypt requires an explicit data migration. Stop writers before UP.\n-- After UP, preview with luxo migrate encrypt and convert with luxo migrate encrypt --apply.\n"
		down = ""
	}
	content := make([]byte, 0, len(output.header)+len(upHeader)+len(up)+len(downHeader)+len(down))
	content = append(content, output.header...)
	content = append(content, upHeader...)
	content = append(content, up...)
	content = append(content, downHeader...)
	content = append(content, down...)
	if err := writeNewFileInDirectory(dir, output.fileName, content, 0644); err != nil {
		return "", err
	}
	return filepath.Join("migrations", output.fileName), nil
}

func writeInitialMigrationAt(dir *os.Root, desired *codegen.SchemaState, dialect lux.Dialect, output migrationOutput) (string, error) {
	empty := &codegen.SchemaState{Models: make(map[string]*codegen.ModelState)}
	ops, err := codegen.Diff(empty, desired, nil)
	if err != nil {
		return "", fmt.Errorf("diff migration state: %w", err)
	}
	return writeMigrationOutputAt(dir, ops, desired, dialect, output)
}

func (state migrationStateStage) publish(desired *codegen.SchemaState, writeSQL func() (string, error)) (path string, err error) {
	data, err := codegen.MarshalState(desired)
	if err != nil {
		return "", err
	}
	if err := state.prepare(data); err != nil {
		return "", err
	}
	defer func() {
		if state.temporary != "" {
			err = errors.Join(err, state.removeTemporary())
		}
	}()
	path, err = writeSQL()
	if err != nil {
		return "", err
	}
	// Update state
	if err := state.commit(); err != nil {
		return "", errors.Join(err, removeModuleFiles(state.root, []string{filepath.Base(path)}))
	}
	state.temporary = ""
	return path, nil
}

type migrationStateStage struct {
	root      *os.Root
	directory os.FileInfo
	info      os.FileInfo
	temporary string
	target    string
	linked    bool
}

func (state migrationStateStage) commit() error {
	if err := state.checkDirectory(); err != nil {
		return err
	}
	if err := state.checkDestination(); err != nil {
		return fmt.Errorf("cannot rename migration state: %w", err)
	}
	if state.linked {
		return os.Rename(state.temporary, state.target)
	}
	return state.root.Rename(state.temporary, state.target)
}

// A second generator cooperates via the lock. An editor or a file synchronizer
// can still replace the state or redirect a link between planning and commit.
func (state migrationStateStage) checkDestination() error {
	path := state.target
	var info os.FileInfo
	var err error
	if state.linked {
		path, info, err = linkedMigrationTarget(state.root)
	} else {
		info, err = state.root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			info, err = nil, nil
		}
	}
	if err != nil {
		return err
	}
	if path == state.target && (state.info == nil && info == nil ||
		state.info != nil && sameGenerationOutputObservation(state.info, info)) {
		return nil
	}
	return fmt.Errorf("migration state changed during generation: %s", state.target)
}

func (state migrationStateStage) removeTemporary() error {
	if state.linked {
		return os.Remove(state.temporary)
	}
	return removeModuleFiles(state.root, []string{state.temporary})
}

func loadMigrationState(dir *os.Root) (migrationStateStage, *codegen.SchemaState, error) {
	state, info, err := migrationStateTarget(dir)
	if err != nil {
		return state, nil, err
	}
	if info == nil {
		return state, &codegen.SchemaState{Models: make(map[string]*codegen.ModelState)}, nil
	}
	if !info.Mode().IsRegular() {
		return state, nil, fmt.Errorf("migration state must be a regular file")
	}
	state.info = info
	file, err := state.openExisting(os.O_RDONLY)
	if err != nil {
		return state, nil, err
	}
	current, err := readMigrationStateFile(file, info.Size())
	return state, current, err
}

func readMigrationStateFile(file *os.File, size int64) (*codegen.SchemaState, error) {
	// A shortened snapshot must not become a different, valid JSON document.
	data := make([]byte, size)
	_, readErr := io.ReadFull(file, data)
	if err := errors.Join(readErr, file.Close()); err != nil {
		return nil, err
	}
	return codegen.UnmarshalState(data)
}

func (state *migrationStateStage) prepare(data []byte) error {
	if err := state.checkDirectory(); err != nil {
		return err
	}
	mode, err := state.mode()
	if err != nil {
		return err
	}
	state.temporary = filepath.Join(filepath.Dir(state.target), ".state-"+rand.Text()+".tmp")
	if state.linked {
		return state.writeLinked(data, mode)
	}
	return writeNewFileInDirectory(state.root, state.temporary, data, mode)
}

func (state migrationStateStage) writeLinked(data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(state.temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err := writeProjectFileContent(file, data); err != nil {
		return errors.Join(err, state.removeTemporary())
	}
	return nil
}

func migrationStateTarget(root *os.Root) (state migrationStateStage, info os.FileInfo, err error) {
	state = migrationStateStage{root: root, target: ".state.json"}
	state.directory, err = root.Stat(".")
	if err != nil {
		return state, nil, err
	}
	info, err = root.Lstat(state.target)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil, nil
	}
	if err != nil {
		return state, nil, err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return state, info, nil
	}
	if err := state.checkDirectory(); err != nil {
		return state, nil, err
	}
	target, info, err := linkedMigrationTarget(root)
	if err != nil {
		return state, nil, err
	}
	state.linked, state.target = true, target
	return state, info, nil
}

func linkedMigrationTarget(root *os.Root) (string, os.FileInfo, error) {
	// Read the configured link from the pinned directory even if the
	// selected cache target is external to the project.
	link, err := root.Readlink(".state.json")
	if err != nil {
		return "", nil, err
	}
	return resolveMigrationStatePath(migrationLinkTarget(root.Name(), link))
}

func (state migrationStateStage) checkDirectory() error {
	current, err := captureGenerationPathIdentity(state.root.Name())
	if err != nil {
		return err
	}
	return requireMigrationDirectory(state.directory, current)
}

func requireMigrationDirectory(expected os.FileInfo, current generationFileIdentity) error {
	if !sameGenerationFileIdentity(current, expected) {
		return fmt.Errorf("migration directory changed while generating SQL")
	}
	return nil
}

func migrationLinkTarget(dir, link string) string {
	if filepath.IsAbs(link) {
		return link
	}
	return dir + string(filepath.Separator) + link
}

func resolveMigrationStatePath(path string) (string, os.FileInfo, error) {
	seen := make(map[string]bool)
	for {
		// Resolve directory links before interpreting "..". Dir and Join
		// would collapse it first and could target a different state file.
		parent, name := filepath.Split(path)
		if name == "" || name == "." || name == ".." {
			return "", nil, fmt.Errorf("migration state link must name a file: %s", path)
		}
		dir, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return "", nil, err
		}
		path = filepath.Join(dir, name)
		if seen[path] {
			return "", nil, fmt.Errorf("migration state symlink cycle: %s", path)
		}
		seen[path] = true
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			absolute, err := filepath.Abs(path)
			return absolute, nil, err
		}
		if err != nil {
			return "", nil, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			absolute, err := filepath.Abs(path)
			return absolute, info, err
		}
		link, err := os.Readlink(path)
		if err != nil {
			return "", nil, err
		}
		path = migrationLinkTarget(dir, link)
	}
}

func (state migrationStateStage) mode() (os.FileMode, error) {
	if state.info == nil {
		return 0644, nil
	}
	file, err := state.openExisting(os.O_WRONLY)
	if err != nil {
		return 0, err
	}
	return state.info.Mode().Perm(), file.Close()
}

// A regular file may be replaced by a pipe after lookup. Open without waiting
// for a peer, then check the descriptor before reading or staging any output.
func (state migrationStateStage) openExisting(access int) (*os.File, error) {
	var file *os.File
	var err error
	if state.linked {
		file, err = os.OpenFile(state.target, access|migrationStateOpenFlags, 0)
	} else {
		file, err = state.root.OpenFile(state.target, access|migrationStateOpenFlags, 0)
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !sameGenerationOutputObservation(state.info, info) {
		return nil, errors.Join(fmt.Errorf("migration state changed during generation: %s", state.target), err, file.Close())
	}
	return file, nil
}

func printDiffOps(ops []codegen.DiffOp) {
	green := "\033[32m"
	cyan := "\033[36m"
	yellow := "\033[33m"
	red := "\033[31m"
	dim := "\033[2m"
	reset := "\033[0m"

	for _, op := range ops {
		switch op.Kind {
		case codegen.CreateTable:
			fmt.Printf("    %sCREATE TABLE%s  %s\n", green, reset, op.Table)
		case codegen.DropTable:
			fmt.Printf("    %sDROP TABLE%s    %s %s(commented out)%s\n", red, reset, op.Table, dim, reset)
		case codegen.AddColumn:
			fmt.Printf("    %sADD COLUMN%s    %s.%s\n", green, reset, op.Table, op.Column)
		case codegen.DropColumn:
			fmt.Printf("    %sDROP COLUMN%s   %s.%s %s(commented out)%s\n", red, reset, op.Table, op.Column, dim, reset)
		case codegen.RenameColumn:
			fmt.Printf("    %sRENAME COLUMN%s %s.%s → %s\n", cyan, reset, op.Table, op.OldName, op.Column)
		case codegen.AlterColumn:
			fmt.Printf("    %sALTER COLUMN%s  %s.%s\n", yellow, reset, op.Table, op.Column)
		case codegen.AddIndex:
			printIndexDiff("ADD", green, reset, op)
		case codegen.DropIndex:
			printIndexDiff("DROP", yellow, reset, op)
		}
		if op.Warning != "" {
			fmt.Printf("      %s⚠ %s%s\n", yellow, op.Warning, reset)
		}
	}
}

func printIndexDiff(action, color, reset string, op codegen.DiffOp) {
	if op.Index.Kind == lux.CompositeUnique {
		fmt.Printf("    %s%s UNIQUE%s  %s (%s)  %s\n", color, action, reset, op.Table, strings.Join(op.Index.Columns, ", "), op.Index.Name)
		return
	}
	fmt.Printf("    %s%s INDEX%s%*s%s\n", color, action, reset, 8-len(action), "", op.Index.Name)
}

func runMigrateUp(cmd *cobra.Command, args []string) error {
	green := "\033[32m"
	cyan := "\033[36m"
	bold := "\033[1m"
	dim := "\033[2m"
	reset := "\033[0m"

	if err := loadGenerationEnvironment(".env"); err != nil {
		return err
	}
	ctx := cmd.Context()

	runner, err := migrate.New(ctx, "migrations")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer runner.Close()

	if dryRun {
		names, sqls, err := runner.DryRun(ctx)
		if err != nil {
			return fmt.Errorf("dry run: %w", err)
		}
		if len(names) == 0 {
			fmt.Printf("\n  %s✓ No pending migrations / 无待执行的迁移%s\n\n", green, reset)
			return nil
		}
		fmt.Printf("\n  %s%s== DRY RUN ==%s\n\n", bold, cyan, reset)
		for i, name := range names {
			fmt.Printf("  %s--%s %s%s%s\n", cyan, reset, dim, name, reset)
			fmt.Printf("  %s\n\n", sqls[i])
		}
		return nil
	}

	executed, err := runner.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}

	if len(executed) == 0 {
		fmt.Printf("\n  %s✓ No pending migrations / 无待执行的迁移%s\n\n", green, reset)
		return nil
	}

	fmt.Printf("\n  %s%s✓ %d migration(s) applied / 已执行 %d 个迁移%s\n\n", bold, green, len(executed), len(executed), reset)
	for _, name := range executed {
		fmt.Printf("  %s✓%s %s%s%s\n", green, reset, dim, name, reset)
	}
	fmt.Println()
	return nil
}

func runMigrateDown(cmd *cobra.Command, args []string) error {
	yellow := "\033[33m"
	bold := "\033[1m"
	dim := "\033[2m"
	reset := "\033[0m"

	n := 1
	if len(args) > 0 {
		count, err := strconv.Atoi(args[0])
		if err != nil || count <= 0 {
			return fmt.Errorf("invalid rollback count %q: expected a positive decimal integer / 回滚数量必须为正十进制整数", args[0])
		}
		n = count
	}

	if err := loadGenerationEnvironment(".env"); err != nil {
		return err
	}
	ctx := cmd.Context()

	runner, err := migrate.New(ctx, "migrations")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer runner.Close()

	rolledBack, receipt, err := runner.DownWithReceipt(ctx, n)
	if err != nil {
		return fmt.Errorf("migrate down: %w", err)
	}

	if len(rolledBack) == 0 {
		fmt.Printf("\n  %s✓ No migrations to rollback / 无可回滚的迁移%s\n\n", yellow, reset)
		return nil
	}

	fmt.Printf("\n  %s%s✓ %d migration(s) rolled back / 已回滚 %d 个迁移%s\n\n", bold, yellow, len(rolledBack), len(rolledBack), reset)
	for _, name := range rolledBack {
		fmt.Printf("  %s↩%s %s%s%s\n", yellow, reset, dim, name, reset)
	}
	if receipt != "" {
		fmt.Printf("  Rollback receipt / 回滚回执 %q\n", receipt)
		fmt.Printf("  luxo migrate reconcile %s --acknowledge\n", receipt)
	}
	fmt.Println()
	return nil
}

func runMigrateStatus(cmd *cobra.Command, args []string) error {
	green := "\033[32m"
	dim := "\033[2m"
	yellow := "\033[33m"
	reset := "\033[0m"

	if err := loadGenerationEnvironment(".env"); err != nil {
		return err
	}
	ctx := cmd.Context()

	runner, err := migrate.New(ctx, "migrations")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer runner.Close()

	statuses, err := runner.Status(ctx)
	if err != nil {
		return err
	}

	if len(statuses) == 0 {
		fmt.Println("  No migrations found / 未找到迁移文件")
		return nil
	}

	fmt.Println()
	for _, s := range statuses {
		if s.Applied {
			fmt.Printf("  %s✓%s %s %s%s%s\n", green, reset, s.Name, dim, s.AppliedAt.Format("2006-01-02 15:04:05"), reset)
		} else {
			fmt.Printf("  %s○%s %s %s(pending)%s\n", yellow, reset, s.Name, dim, reset)
		}
	}
	fmt.Println()
	return nil
}

// loadDialect returns the SQL dialect based on DATABASE_DRIVER env.
func loadDialect() (lux.Dialect, error) {
	driver, _ := env.Get("DATABASE_DRIVER")
	return dialectForDriver(driver)
}

func dialectForDriver(driver string) (lux.Dialect, error) {
	switch driver {
	case "", "pg", "postgres", "postgresql":
		return pg.Dialect{}, nil
	case "mysql", "sqlite", "mongo", "mongodb":
		return nil, fmt.Errorf("DATABASE_DRIVER %q is not implemented; currently supported: pg / 数据库驱动 %q 尚未实现；当前仅支持 pg", driver, driver)
	default:
		return nil, fmt.Errorf("unknown DATABASE_DRIVER %q; currently supported: pg / 未知数据库驱动 %q；当前仅支持 pg", driver, driver)
	}
}

func diffMigrationState(current, desired *codegen.SchemaState) ([]codegen.DiffOp, error) {
	lf, err := lockfile.Load("luxo.lock")
	if err != nil {
		return nil, fmt.Errorf("load luxo.lock: %w", err)
	}
	return codegen.Diff(current, desired, buildFieldIDMaps(current, lf))
}

// Only give IDs to names present in the exact schema snapshot being diffed.
// A missing or renamed column is not evidence of its previous identity.
func buildFieldIDMaps(current *codegen.SchemaState, lf *lockfile.LockFile) map[string]*codegen.FieldIDMap {
	oldLock := make(map[string]map[string]int)
	newLock := make(map[string]map[string]int, len(lf.Models))
	for model, object := range lf.Models {
		if object.Service == "" {
			continue
		}
		newLock[model] = object.IDs()
		if stored := current.Models[model]; stored != nil {
			fields := make(map[string]int)
			for name, field := range object.Fields {
				if _, exists := stored.Columns[str.ToSnakeCase(name)]; exists {
					fields[name] = field.ID
				}
			}
			oldLock[model] = fields
		}
	}
	return codegen.BuildFieldIDMaps(oldLock, newLock)
}

func readMigrationDirectory(dir *os.Root) ([]os.DirEntry, error) {
	// Root.FS().ReadDir eagerly stats every entry. Check the ordinary
	// directory descriptor once and scan it without sorting the filenames.
	handle, err := os.Open(dir.Name())
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	expected, rootErr := dir.Stat(".")
	actual, fileErr := captureGenerationFileIdentity(handle)
	if err := errors.Join(rootErr, fileErr); err != nil {
		return nil, err
	}
	if err := requireMigrationDirectory(expected, actual); err != nil {
		return nil, err
	}
	return handle.ReadDir(-1)
}

func migrationSequence(entries []os.DirEntry, err error) (int, error) {
	if err != nil {
		return 0, fmt.Errorf("read migration directory: %w", err)
	}
	highest, count := 0, 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		count++
		ordinal, err := migrationFileOrdinal(entry.Name())
		if err != nil {
			return 0, fmt.Errorf("migration sequence in %q: %w", entry.Name(), err)
		}
		highest = max(highest, ordinal)
	}
	highest = max(highest, count)
	if highest == int(^uint(0)>>1) {
		return 0, fmt.Errorf("migration sequence exhausted")
	}
	return highest + 1, nil
}

func migrationFileOrdinal(name string) (int, error) {
	first, rest, found := strings.Cut(strings.TrimSuffix(name, ".sql"), "_")
	if !found || !migrationOrdinalDigits(first) {
		return 0, nil
	}
	if len(first) == 8 {
		second, _, found := strings.Cut(rest, "_")
		if found && migrationOrdinalDigits(second) {
			first = second
		}
	}
	return strconv.Atoi(first)
}

func migrationOrdinalDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func runMigrateVerify(cmd *cobra.Command, args []string) error {
	green := "\033[32m"
	red := "\033[31m"
	bold := "\033[1m"
	reset := "\033[0m"

	if err := loadGenerationEnvironment(".env"); err != nil {
		return err
	}
	dialect, err := loadDialect()
	if err != nil {
		return err
	}
	ctx := cmd.Context()

	runner, err := migrate.New(ctx, "migrations")
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer runner.Close()

	result, err := parseAndAnalyze()
	if err != nil {
		return err
	}
	expected, err := computeMigrationState(result, dialect)
	if err != nil {
		return err
	}
	tables, keys := migrationSchema(expected)
	drifts, err := runner.VerifySchema(ctx, tables, keys)
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}

	if len(drifts) == 0 {
		fmt.Printf("\n  %s%s✓ Tables, columns, primary keys, unique constraints and declared indexes match origin, with no pending migrations / 表、列、主键、唯一约束及声明的索引与 origin 一致，无待执行迁移%s\n\n", bold, green, reset)
		return nil
	}

	fmt.Printf("\n  %s%s✗ Schema drift detected / 检测到 origin 漂移%s\n\n", bold, red, reset)
	for _, d := range drifts {
		fmt.Printf("  %s•%s %s\n", red, reset, d)
	}
	fmt.Println()
	return fmt.Errorf("%d drift(s) found", len(drifts))
}

func migrationSchema(state *codegen.SchemaState) (migrate.TableColumns, map[string]migrate.TableKeys) {
	tables := make(migrate.TableColumns, len(state.Models))
	keys := make(map[string]migrate.TableKeys, len(state.Models))
	for _, table := range state.Models {
		columns := make(map[string]migrate.ColumnDefinition, len(table.Columns))
		tableKeys := migrate.TableKeys{Indexes: table.Indexes}
		for name, column := range table.Columns {
			columns[name] = migrate.ColumnDefinition{Type: column.Type, Nullable: column.Nullable && !column.PK}
			if column.PK {
				// PostgreSQL folds a same-column UNIQUE into the PRIMARY KEY on CREATE TABLE.
				tableKeys.PrimaryKey = name
			} else if column.Unique {
				tableKeys.UniqueColumns = append(tableKeys.UniqueColumns, name)
			}
		}
		tables[table.Table] = columns
		keys[table.Table] = tableKeys
	}
	return tables, keys
}

func runMigrateSquash(cmd *cobra.Command, args []string) error {
	green := "\033[32m"
	bold := "\033[1m"
	dim := "\033[2m"
	reset := "\033[0m"

	if err := loadGenerationEnvironment(".env"); err != nil {
		return err
	}
	dialect, err := loadDialect()
	if err != nil {
		return err
	}

	result, err := parseAndAnalyze()
	if err != nil {
		return err
	}

	desired, err := computeMigrationState(result, dialect)
	if err != nil {
		return err
	}

	output := migrationOutput{
		fileName: fmt.Sprintf("%s_001_initial.sql", time.Now().Format("20060102")),
		header:   "-- Squashed migration: all tables from scratch\n-- Generated by luxo migrate squash\n\n",
	}
	path := filepath.Join("migrations", output.fileName)
	if err := checkMigrationOutputAvailable(path); err != nil {
		return err
	}
	ctx := context.Background()
	if cmd != nil {
		ctx = cmd.Context()
	}
	err = withMigrationDirectory(ctx, func(dir *os.Root) error {
		if err := migrationOutputAvailable(path, dir.Lstat, output.fileName); err != nil {
			return err
		}
		state, current, err := loadMigrationState(dir)
		if err != nil {
			return fmt.Errorf("load state: %w", err)
		}
		// The initial SQL targets an empty database, but publishing its state
		// must preserve existing encrypted column bindings.
		if err := current.CheckEncryptedColumns(desired); err != nil {
			return err
		}
		path, err = state.publish(desired, func() (string, error) {
			return writeInitialMigrationAt(dir, desired, dialect, output)
		})
		return err
	})
	if err != nil {
		return err
	}

	fmt.Printf("\n  %s%s✓ Migrations squashed / 迁移已合并%s\n\n", bold, green, reset)
	fmt.Printf("  %s+%s %s\n", green, reset, path)
	fmt.Printf("  %sRemove old migration files manually if desired%s\n", dim, reset)
	fmt.Printf("  %s如需删除旧迁移文件请手动操作%s\n\n", dim, reset)
	return nil
}

func checkMigrationOutputAvailable(path string) error {
	return migrationOutputAvailable(path, os.Lstat, path)
}

func migrationOutputAvailable(path string, lstat func(string) (os.FileInfo, error), name string) error {
	if _, err := lstat(name); err == nil {
		return fmt.Errorf("migration output already exists: %s: %w", path, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
