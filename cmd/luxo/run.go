package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

var runCmd = &cobra.Command{
	Use:   "run",
	Short: "Build and start the service / 编译并启动服务",
	Long: `Build and run the embedded entry point (lucis/app/).
编译并运行 embedded 入口（lucis/app/）。

Run 'luxo gen' first to generate lucis/app/main.gen.go.
请先运行 'luxo gen' 生成 lucis/app/main.gen.go。

Example / 示例:
  luxo gen && go mod tidy && luxo run`,
	Args: cobra.NoArgs,
	RunE: runServer,
}

func init() {
	rootCmd.AddCommand(runCmd)
}

func runServer(cmd *cobra.Command, args []string) error {
	entryDir := filepath.Join("lucis", "app")

	// Check entry point exists
	if _, err := os.Stat(filepath.Join(entryDir, "main.gen.go")); err != nil {
		return fmt.Errorf("lucis/app/main.gen.go not found — run 'luxo gen' first\n未找到 lucis/app/main.gen.go — 请先运行 'luxo gen'")
	}

	// go run ./lucis/app/
	goCmd := exec.Command("go", "run", "./"+entryDir+"/")
	stderr := runDiagnostics{Writer: os.Stderr}
	goCmd.Stdout = os.Stdout
	goCmd.Stderr = &stderr
	goCmd.Stdin = os.Stdin
	goCmd.WaitDelay = time.Second

	err := goCmd.Run()
	if err == exec.ErrWaitDelay {
		// Go exited successfully, but a descendant kept the stderr pipe open.
		return nil
	}
	if err != nil && stderr.matched == len(goSumDiagnostic) {
		return fmt.Errorf("%w\nRun 'go mod tidy' in the project directory, then retry 'luxo run'.\n请在项目目录执行 'go mod tidy'，然后重试 'luxo run'。", err)
	}
	return err
}

const goSumDiagnostic = ": missing go.sum entry"

type runDiagnostics struct {
	io.Writer
	matched int
}

func (d *runDiagnostics) Write(p []byte) (int, error) {
	// Match across writes without buffering the server's stderr.
	for _, b := range p {
		if d.matched == len(goSumDiagnostic) {
			break
		}
		switch b {
		case goSumDiagnostic[d.matched]:
			d.matched++
		case goSumDiagnostic[0]:
			d.matched = 1
		default:
			d.matched = 0
		}
	}
	return d.Writer.Write(p)
}
