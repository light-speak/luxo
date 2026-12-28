package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/light-speak/luxo/internal/filepublish"
)

// Use the generation plan and its destination checks, without creating a
// guard, recovering a journal, invoking a database or staging any output.
func checkGeneratedFilesWithOptions(ctx context.Context, options generationOptions) (err error) {
	root, err := openGenerationRoot()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return checkGeneratedFilesAtRootWithOptions(ctx, root, options)
}

func checkGeneratedFilesAtRootWithOptions(ctx context.Context, root *os.Root, options generationOptions) error {
	if _, err := root.Lstat(generationTransactionPath); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("unfinished generation in %s; run luxo gen before checking", generationTransactionPath)
	}
	plan := generationPlan{project: root}
	if _, _, err := planGenerationWithOptions(&plan, options); err != nil {
		return err
	}
	if err := checkGenerationProject(root); err != nil {
		return err
	}
	files, err := plan.inspectOutputs(ctx, root, nil)
	if err != nil {
		return err
	}
	var stale []string
	for _, item := range files {
		op := plan.files[item.operationIndex]
		if op.action == replaceGeneratedFile && item.previous != nil {
			matched, err := filepublish.ReadObservedContentsEqual(root, item.destination, item.previous, op.data)
			if err != nil {
				return fmt.Errorf("check %s: %w", op.path, err)
			}
			if matched {
				continue
			}
		}
		stale = append(stale, op.path)
	}
	if len(stale) != 0 {
		return fmt.Errorf("generated outputs differ / 生成产物与源码不一致: %s", strings.Join(stale, ", "))
	}
	return nil
}
