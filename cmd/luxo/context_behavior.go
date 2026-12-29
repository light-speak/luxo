package main

import (
	"errors"
	"strings"

	"github.com/light-speak/luxo/cmd/luxo/internal/changes"
	"github.com/spf13/cobra"
)

func contextBehaviorInput(cmd *cobra.Command) (changes.Input, bool, error) {
	flags := cmd.Flags()
	behavior := false
	if flags.Changed("behavior") {
		behavior, _ = flags.GetBool("behavior")
	}
	from, baseDir := flags.Changed("from"), flags.Changed("base-dir")
	switch {
	case !behavior && (from || baseDir):
		return changes.Input{}, false, errors.New("--from or --base-dir requires --behavior / 快照参数须与 --behavior 一起使用")
	case !behavior:
		return changes.Input{}, false, nil
	case flags.Changed("base-lock"):
		return changes.Input{}, false, errors.New("--behavior cannot be combined with --base-lock / 行为查询和字段锁基线不能同时使用")
	case from && baseDir:
		return changes.Input{}, false, errors.New("choose --from or --base-dir / 请选择一个行为快照参数")
	}

	input := changes.Input{Directory: "."}
	if from {
		input.Revision = flags.Lookup("from").Value.String()
	}
	if baseDir {
		input.Directory = flags.Lookup("base-dir").Value.String()
	}
	if from && strings.TrimSpace(input.Revision) == "" || strings.TrimSpace(input.Directory) == "" {
		return changes.Input{}, false, errors.New("snapshot flags require non-empty values / 请提供非空快照参数")
	}
	return input, true, nil
}

func runContextBehavior(cmd *cobra.Command, input changes.Input, args []string) error {
	var selector string
	if len(args) != 0 {
		selector = args[0]
	}
	report, err := changes.InspectBehavior(cmd.Context(), input, selector)
	if err != nil {
		return err
	}
	return changes.WriteBehavior(cmd.OutOrStdout(), report)
}
