package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/spf13/cobra"
)

const projectFirstRun = `  luxo add todo
  cp .env.example .env
  # Set PostgreSQL options in .env / 在 .env 配置 PostgreSQL
  # Edit origin/todo.luxo / 编辑 origin/todo.luxo
  luxo gen
  luxo migrate diff initial
  go mod tidy
  # Review the SQL before startup / 启动前检查迁移 SQL
  luxo run`

var initCmd = &cobra.Command{
	Use:   "init <project-name>",
	Short: "Create a new Luxo project / 创建新项目",
	Long: `Create a new Luxo project with the standard directory structure.
创建一个标准目录结构的 Luxo 项目。

Generated files / 生成的文件:
  origin/         Schema directory / Schema 目录
  .env.example    Environment config template / 环境配置模板
  .gitignore      Git ignore rules / Git 忽略规则
  go.mod          Go module file / Go 模块文件

Example / 示例:
  luxo init demo
  cd demo
` + projectFirstRun,
	Args: cobra.ExactArgs(1),
	RunE: runInit,
}

func init() {
	rootCmd.AddCommand(initCmd)
}

func runInit(cmd *cobra.Command, args []string) error {
	projectName := args[0]
	projectDir, err := filepath.Abs(projectName)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}

	// Check if directory already exists and is not empty
	entries, readErr := os.ReadDir(projectDir)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read project directory %s: %w", projectName, readErr)
	}
	if len(entries) > 0 {
		return fmt.Errorf("directory %s already exists and is not empty\n目录 %s 已存在且不为空", projectName, projectName)
	}

	// Use project name as module path (user can change go.mod later)
	modulePath := projectName

	sr := codegen.InitProject(modulePath)

	if err := createProjectScaffold(projectDir, sr.Files, readErr != nil); err != nil {
		return err
	}
	printInitializedProject(projectName)
	return nil
}

func createProjectScaffold(projectDir string, files map[string][]byte, createRoot bool) (err error) {
	// Create project directory and origin/
	if createRoot {
		if err := os.MkdirAll(filepath.Dir(projectDir), 0755); err != nil {
			return fmt.Errorf("create project parent directory: %w", err)
		}
		if err := os.Mkdir(projectDir, 0755); err != nil {
			return fmt.Errorf("create project directory: %w", err)
		}
		defer func() {
			if err != nil {
				if removeErr := os.Remove(projectDir); removeErr != nil {
					err = errors.Join(err, fmt.Errorf("remove incomplete project directory: %w", removeErr))
				}
			}
		}()
	}
	root, err := os.OpenRoot(projectDir)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeProjectScaffold(root, files)
}

func writeProjectScaffold(root *os.Root, files map[string][]byte) (err error) {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if _, err := root.Lstat(path); err == nil {
			return fmt.Errorf("project target already exists: %s: %w", path, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := root.Mkdir("origin", 0755); err != nil {
		return fmt.Errorf("create origin directory: %w", err)
	}
	defer func() {
		if err != nil {
			if removeErr := root.Remove("origin"); removeErr != nil {
				err = errors.Join(err, fmt.Errorf("remove incomplete origin directory: %w", removeErr))
			}
		}
	}()
	// Write files
	for index, path := range paths {
		if err := writeNewModuleFile(root, path, files[path]); err != nil {
			return errors.Join(err, removeModuleFiles(root, paths[:index]))
		}
	}
	return nil
}

func printInitializedProject(projectName string) {
	green := "\033[32m"
	dim := "\033[2m"
	bold := "\033[1m"
	reset := "\033[0m"

	fmt.Printf("\n%s%s✓ Project %s created / 项目已创建%s\n\n", bold, green, projectName, reset)
	fmt.Printf("  %sGet started / 开始使用:%s\n\n", dim, reset)
	fmt.Printf("  cd %s\n%s\n\n", projectName, projectFirstRun)
}
