package changes

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
	"github.com/light-speak/luxo/cmd/luxo/internal/impactdb"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/semantic"
)

// BehaviorInspection is one source-grounded query from a local application snapshot.
type BehaviorInspection struct {
	Format      int               `json:"format"`
	Scope       string            `json:"scope"`
	Source      Revision          `json:"source"`
	LockPresent bool              `json:"lockPresent,omitzero"`
	Behavior    *behavior.Report  `json:"behavior"`
	Storage     []StorageEvidence `json:"storage,omitempty"`
	Limitations []string          `json:"limitations"`
}

type StorageEvidence struct {
	Field string `json:"field"`
	impactdb.Column
}

// InspectBehavior analyzes exactly the selected local source and migration snapshot.
func InspectBehavior(ctx context.Context, input Input, selector string) (BehaviorInspection, error) {
	target, err := readApplicationSnapshot(ctx, input, collector{withSources: true, behavior: true})
	if err != nil {
		return BehaviorInspection{}, fmt.Errorf("read behavior snapshot / 读取行为快照: %w", err)
	}
	result, err := analyzeSource(target)
	if err != nil {
		rev := target.revision
		id := cmp.Or(rev.Commit, rev.GitObject, rev.Digest)
		hint := "Run luxo check --json in the selected directory / 请在所选项目目录运行 luxo check --json"
		if rev.Commit != "" || rev.GitObject != "" {
			hint = "Run luxo check --json in a separate checkout of this revision / 请单独检出所选修订，在其中的项目目录运行 luxo check --json"
		}
		return BehaviorInspection{}, fmt.Errorf("source analysis failed for %q (%s) with the current compiler / 当前编译器无法分析所选快照的源码: %w\n%s", rev.Ref, id, err, hint)
	}
	view, err := semantic.CompilationView(result)
	if err != nil {
		return BehaviorInspection{}, fmt.Errorf("prepare source compilation / 准备源码编译: %w", err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		return BehaviorInspection{}, fmt.Errorf("compile source declarations / 编译源码声明: %w", err)
	}
	graph, err := inspectBehavior(target, result, plan.Catalog, selector)
	if err != nil {
		return BehaviorInspection{}, err
	}
	storage := behaviorStorage(result, target.migrations, graph)
	if err := ctx.Err(); err != nil {
		return BehaviorInspection{}, err
	}
	_, lockPresent := target.files[lockPath]
	return BehaviorInspection{
		Format: 1, Scope: "static-source", Source: target.revision, LockPresent: lockPresent,
		Behavior: graph, Storage: storage,
		Limitations: []string{
			"行为依据所选快照的源码。锁和生成的 Schema 仅参与快照摘要。",
			"路径表示静态可能性。权限结果、事务提交、外部调用、事件送达和数据库现状需运行验证。",
		},
	}, nil
}

func behaviorStorage(result *semantic.Result, migrations map[string]string, report *behavior.Report) []StorageEvidence {
	var index *impactdb.Index
	var found []StorageEvidence
	for _, node := range report.Nodes {
		module, model, field, isField := node.Field()
		if !isField {
			continue
		}
		if index == nil {
			index = impactdb.New(result, migrations)
		}
		if column, stored := index.Lookup(module, model, field); stored {
			found = append(found, StorageEvidence{Field: node.ID, Column: column})
		}
	}
	return found
}

// WriteBehavior emits compact deterministic JSON after checking the report size.
func WriteBehavior(dst io.Writer, report BehaviorInspection) error {
	var buffer reportBuffer
	if err := json.MarshalWrite(&buffer, report, json.Deterministic(true)); err != nil {
		if buffer.overflow {
			return ErrReportTooLarge
		}
		return err
	}
	if _, err := buffer.Write([]byte{'\n'}); err != nil {
		return err
	}
	_, err := buffer.WriteTo(dst)
	return err
}
