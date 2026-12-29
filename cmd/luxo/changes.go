package main

import (
	"errors"
	"strings"

	"github.com/light-speak/luxo/cmd/luxo/internal/changes"
	"github.com/spf13/cobra"
)

var changesCmd = newChangesCommand()

type changesFlags struct {
	from, to, baseDir, targetDir string
}

func newChangesCommand() *cobra.Command {
	var opts changesFlags
	cmd := &cobra.Command{
		Use:          "changes (--from <revision> [--to <revision>] | --base-dir <path> [--target-dir <path>])",
		Short:        "Compare local application snapshots as JSON / 导出本地应用快照差异",
		Long:         "Compare a protected local snapshot to a target and emit a Studio report. With no target, use the current project directory. Both snapshots need a v3 lock and a public Schema. Business results and deployment require separate verification.\n\n对照本地应用的基线与目标，输出可导入 Studio 的 JSON。未指定目标时使用当前项目目录。两份快照均须有 v3 锁和公开 Schema。业务结果及部署需另行验证。",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			baseline, target, err := opts.inputs(cmd)
			if err != nil {
				return err
			}
			report, err := changes.Compare(cmd.Context(), baseline, target)
			if err != nil {
				return err
			}
			return changes.Write(cmd.OutOrStdout(), report)
		},
	}
	flags := cmd.PersistentFlags()
	flags.StringVar(&opts.from, "from", "", "Baseline local Git revision / 基线本地 Git 修订")
	flags.StringVar(&opts.to, "to", "", "Target local Git revision / 目标本地 Git 修订")
	flags.StringVar(&opts.baseDir, "base-dir", "", "Baseline application directory / 基线应用目录")
	flags.StringVar(&opts.targetDir, "target-dir", "", "Target application directory / 目标应用目录")
	cmd.AddCommand(&cobra.Command{
		Use:   "tests",
		Short: "Explain a test plan using a JSON inventory on stdin / 从标准输入读取测试清单并解释测试范围",
		Long: "Compare local snapshots and propose a test plan. No test is executed or skipped. " +
			"Reuse candidates require baseline.results and baseline.suite from one fully passing run, including setup and teardown. " +
			"For a full comparison, supply target.results and target.suite from a fresh run of every test. " +
			"Check comparison.passed for the test outcome. A successful command only means a report was produced.\n\n" +
			"比较本地快照，生成计划供核对。命令不会执行或跳过测试。" +
			"仅当 baseline.results 和 baseline.suite 来自同一次完整通过的基线测试（含准备和清理）时，才会列出可复用候选。" +
			"要核对漏测，请用同一轮新全测的 target.results 和 target.suite。" +
			"命令成功只说明报告已生成，测试结果看 comparison.passed。",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			baseline, target, err := opts.inputs(cmd)
			if err != nil {
				return err
			}
			report, err := changes.PlanTests(cmd.Context(), baseline, target, cmd.InOrStdin())
			if err != nil {
				return err
			}
			return changes.WriteTestReport(cmd.OutOrStdout(), report)
		},
	})
	return cmd
}

func (opts changesFlags) inputs(cmd *cobra.Command) (changes.Input, changes.Input, error) {
	flags := cmd.Flags()
	for _, item := range []struct{ name, value string }{
		{"from", opts.from}, {"to", opts.to}, {"base-dir", opts.baseDir}, {"target-dir", opts.targetDir},
	} {
		if flags.Changed(item.name) && strings.TrimSpace(item.value) == "" {
			return changes.Input{}, changes.Input{}, errors.New("snapshot flags require non-empty values / 请提供非空快照参数")
		}
	}
	if flags.Changed("from") && !flags.Changed("base-dir") && !flags.Changed("target-dir") {
		return changes.Input{Directory: ".", Revision: opts.from}, changes.Input{Directory: ".", Revision: opts.to}, nil
	}
	if flags.Changed("base-dir") && !flags.Changed("from") && !flags.Changed("to") {
		target := opts.targetDir
		if !flags.Changed("target-dir") {
			target = "."
		}
		return changes.Input{Directory: opts.baseDir}, changes.Input{Directory: target}, nil
	}
	return changes.Input{}, changes.Input{}, errors.New("choose --from with optional --to, or --base-dir with optional --target-dir / 请选用 Git 修订或目录参数")
}
