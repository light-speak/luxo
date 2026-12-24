package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lux/crypto"
	"github.com/light-speak/luxo/pkg/lux/pg/migrate"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/spf13/cobra"
)

func newMigrateEncryptCmd() *cobra.Command {
	var apply bool
	command := &cobra.Command{
		Use:   "encrypt",
		Short: "Preview or apply offline field encryption / 预览或执行离线字段加密",
		Long: `Inspect current origin @encrypt columns in a read-only transaction by default.
Stop old writers before running luxo migrate up. Apply schema migrations before
running --apply. Use the same key configured for the upgraded service.

默认在只读事务中检查当前 origin 的 @encrypt 列。
运行 luxo migrate up 前停止旧版写入方，完成结构迁移后再执行 --apply。
转换须使用升级后服务配置的同一个密钥。`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return errors.New("migrate encrypt takes no positional arguments / 此命令无需位置参数")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error { return runMigrateEncrypt(cmd, apply) },
	}
	command.Flags().BoolVar(&apply, "apply", false, "Commit the offline conversion / 提交离线转换")
	return command
}

func runMigrateEncrypt(cmd *cobra.Command, apply bool) error {
	if err := loadGenerationEnvironment(".env"); err != nil {
		return errors.New("could not load the migration environment / 无法读取迁移环境配置")
	}
	columns, err := migrationEncryptionColumns()
	if err != nil {
		return err
	}
	output := cmd.OutOrStdout()
	if len(columns) == 0 {
		_, err := fmt.Fprintln(output, "No @encrypt columns in origin / origin 没有 @encrypt 列")
		return err
	}
	key, err := crypto.LoadFieldCipher()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	runner, err := migrate.New(ctx, "migrations")
	if err != nil {
		return errors.New("could not connect to PostgreSQL for field encryption; check database configuration / 无法连接 PostgreSQL，请检查数据库配置")
	}
	defer runner.Close()
	counts, err := runner.EncryptColumns(ctx, columns, migrationFieldConverter(key), apply)
	if err != nil {
		return err
	}
	return printMigrationEncryption(output, counts, apply)
}

func migrationFieldConverter(key *crypto.FieldCipher) migrate.ConvertField {
	return func(binding, stored string, apply bool) (string, bool, error) {
		if crypto.IsFieldEnvelope(stored) {
			_, err := key.Open(binding, stored)
			return "", false, err
		}
		if !apply {
			return "", true, nil
		}
		converted, err := key.Seal(binding, stored)
		return converted, true, err
	}
}

func migrationEncryptionColumns() ([]migrate.EncryptionColumn, error) {
	dialect, err := loadDialect()
	if err != nil {
		return nil, errors.New("field encryption conversion requires the PostgreSQL dialect / 字段加密转换需要 PostgreSQL")
	}
	result, err := checkedEncryptionOrigin()
	if err != nil {
		return nil, err
	}
	state, err := computeMigrationState(result, dialect)
	if err != nil {
		return nil, errors.New("could not determine physical encrypted columns; verify origin with luxo gen --check")
	}
	previous, err := codegen.LoadState("migrations/.state.json")
	if err != nil {
		return nil, errors.New("could not read migrations/.state.json to verify historical @encrypt columns")
	}
	if err := previous.CheckEncryptedColumns(state); err != nil {
		return nil, errors.New("origin changes a column protected by @encrypt in migrations/.state.json; restore its binding or use an explicit data migration")
	}
	var columns []migrate.EncryptionColumn
	for _, model := range state.Models {
		for name, column := range model.Columns {
			if column.Encrypted {
				columns = append(columns, migrate.EncryptionColumn{Table: model.Table, Column: name, Nullable: column.Nullable})
			}
		}
	}
	return columns, nil
}

func checkedEncryptionOrigin() (*semantic.Result, error) {
	// Lexer and compiler diagnostics can contain literal values. Keep them out
	// of a conversion run that may be captured by operational logs.
	invalid := errors.New("could not verify origin for field encryption; run luxo gen --check separately for details")
	paths, err := findSchemaFiles()
	if err != nil {
		return nil, invalid
	}
	files := make([]*ast.File, 0, len(paths))
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, invalid
		}
		tokens, lexErrors := lexer.New(string(content), path).Tokenize()
		if len(lexErrors) != 0 {
			return nil, invalid
		}
		file, parseErrors := parser.New(tokens).Parse(path)
		if len(parseErrors) != 0 {
			return nil, invalid
		}
		files = append(files, file)
	}
	policies, err := loadCachePolicies(cachepolicy.Filename)
	if err != nil {
		return nil, invalid
	}
	result := semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
	if len(result.Errors) != 0 {
		return nil, invalid
	}
	result, err = semantic.CompilationView(result)
	if err != nil {
		return nil, invalid
	}
	return result, nil
}

func printMigrationEncryption(output io.Writer, counts []migrate.EncryptionCount, apply bool) error {
	status := "Preview only / 仅预览"
	if apply {
		status = "Conversion committed / 转换已提交"
	}
	if _, err := fmt.Fprintln(output, status); err != nil {
		return err
	}
	for _, count := range counts {
		if _, err := fmt.Fprintf(output, "%q.%q  legacy=%d encrypted=%d null=%d\n",
			count.Column.Table, count.Column.Column, count.Plaintext, count.Encrypted, count.Null); err != nil {
			return err
		}
	}
	return nil
}
