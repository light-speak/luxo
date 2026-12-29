package changes

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

const MaxReportBytes = 4 << 20

var ErrReportTooLarge = errors.New("report exceeds Studio's 4 MiB import limit / 报告超过 Studio 的 4 MiB 导入上限")

type Report struct {
	FormatVersion     int                    `json:"format_version"`
	Title             string                 `json:"title"`
	Status            string                 `json:"status"`
	Sources           map[string]VersionPair `json:"sources"`
	Changes           []Change               `json:"changes"`
	Unknowns          []Unknown              `json:"unknowns"`
	Evidence          map[string]Evidence    `json:"evidence"`
	VerificationScope string                 `json:"verification_scope"`
}

type VersionPair struct {
	Baseline Revision `json:"baseline"`
	Target   Revision `json:"target"`
}

type Change struct {
	ID       string   `json:"id"`
	Area     string   `json:"area"`
	Impact   string   `json:"impact"`
	Summary  string   `json:"summary"`
	Action   string   `json:"action"`
	Details  []Detail `json:"details"`
	Evidence []string `json:"evidence"`
}

type Detail struct {
	Subject  string              `json:"subject"`
	Before   string              `json:"before"`
	After    string              `json:"after"`
	Code     string              `json:"code,omitempty"`
	Path     string              `json:"path,omitempty"`
	Line     int                 `json:"line,omitzero"`
	Range    *compilerdiag.Range `json:"range,omitempty"`
	Affected []string            `json:"affected,omitempty"`
	binding  binding
}

type Unknown struct {
	ID       string   `json:"id"`
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
}

type Evidence struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Path  string `json:"path"`
	Side  string `json:"side"`
	Line  int    `json:"line,omitzero"`
}

// Compare reads the specified local inputs exactly once, then compares their
// recorded contracts, checked source locations and selected implementation files.
func Compare(ctx context.Context, base, target Input) (Report, error) {
	before, err := readSnapshot(ctx, base, true)
	if err != nil {
		return Report{}, fmt.Errorf("read baseline / 读取基线: %w", err)
	}
	after, err := readSnapshotAgainst(ctx, target, collector{withSources: true}, &before)
	if err != nil {
		return Report{}, fmt.Errorf("read target / 读取目标: %w", err)
	}
	report := compare(before, after)
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	return report, nil
}

func compare(before, after snapshot) Report {
	report := Report{
		FormatVersion: 1, Title: "Luxo 应用两版变更", Status: "application_source_preview",
		Sources: map[string]VersionPair{"application": {before.revision, after.revision}},
		Changes: make([]Change, 0, 4), Unknowns: make([]Unknown, 0, 4), Evidence: make(map[string]Evidence),
		VerificationScope: "离线比较两份本地应用快照。摘要覆盖 v3 锁、公开 Schema、Luxo 声明、约定引用、缓存策略、手写服务 Go、SQL 迁移及 Go 模块清单。文件差异不能证明调用结果。",
	}
	lockEvidence := report.recordArtifacts("wire_lock", lockPath, "v3 通信契约")
	schemaEvidence := report.recordArtifacts("public_schema", schemaPath, "公开 Schema")
	var baseSource, targetSource snapshotSource
	if before.files[lockPath] != after.files[lockPath] {
		report.compareLocks(before, after, lockEvidence, &targetSource)
	}
	if before.files[schemaPath] != after.files[schemaPath] {
		report.compareSchemas(before.schema, after.schema, schemaEvidence)
	}
	report.compareRelations(before, after, schemaEvidence, &baseSource, &targetSource)
	storageOnly := report.compareStorage(before, after, lockEvidence, &baseSource, &targetSource)
	implementationEvidence := report.compareImplementation(before, after, storageOnly)
	report.compareBehavior(before, after, &baseSource, &targetSource, evidenceOr(implementationEvidence, lockEvidence))
	report.Unknowns = append(report.Unknowns,
		Unknown{"build-and-routing", "已按各版锁核对公开 API、查询条件、模型字段、类型和枚举。实际路由、二进制注册和新旧调用组合需构建与实调。", append(lockEvidence, schemaEvidence...)},
		Unknown{"business-behavior", "业务结果、权限、SQL 读写、事件及存量客户端依赖独立验收。", evidenceOr(implementationEvidence, lockEvidence)},
		Unknown{"deployment", "部署顺序、存量数据与回退需核对环境和受支持的调用方。", schemaEvidence},
	)
	return report
}

func evidenceOr(value, fallback []string) []string {
	if len(value) > 0 {
		return value
	}
	return fallback
}

func (r *Report) recordArtifacts(kind, path, label string) []string {
	return []string{
		r.record("baseline", kind, path, label, 0),
		r.record("target", kind, path, label, 0),
	}
}

func (r *Report) record(side, kind, path, label string, line int) string {
	id := side + ":" + path
	if line > 0 {
		id = fmt.Sprintf("%s:%d", id, line)
	}
	r.Evidence[id] = Evidence{Kind: kind, Label: label, Path: path, Side: side, Line: line}
	return id
}

func (r *Report) compareLocks(before, after snapshot, refs []string, targetSource *snapshotSource) {
	oldWire, oldNumbers := lockFacts(before.lock)
	newWire, newNumbers := lockFacts(after.lock)
	if details := compareFacts(oldWire, newWire); len(details) != 0 {
		change := Change{
			"wire-contract", "通信契约", "通信声明变化", "v3 锁中记录的通信声明发生变化。",
			"核对相关调用方和待部署的产物。", details, refs,
		}
		if len(before.lock.BreakingChanges(after.lock.Catalog)) > 0 {
			change.Impact = "锁检查判为破坏性变化"
			if !r.annotateContract(&change, before, after, targetSource) {
				r.Unknowns = append(r.Unknowns, Unknown{"source-unverified", "部分契约差异无法绑定到候选源码或完整入口，保留锁文件证据。", refs})
			}
		}
		r.Changes = append(r.Changes, change)
	}
	if details := compareFacts(oldNumbers, newNumbers); len(details) != 0 {
		impact := "编号或分配历史变化"
		if after.lock.ValidateAgainst(before.lock) != nil {
			impact = "编号历史与基线冲突"
		}
		r.Changes = append(r.Changes, Change{
			"numbering", "编号", impact, "方法、参数、字段或分配历史发生变化。",
			"使用受保护的基线锁核对编号继承。", details, refs,
		})
	}
}

func (r *Report) compareSchemas(before, after *schema.Schema, refs []string) {
	// A byte difference can come from formatting, reordering or metadata
	// outside the structured comparison. Keep the evidence in mixed diffs too.
	r.Unknowns = append(r.Unknowns, Unknown{
		"schema-artifact", "公开 Schema 文件内容不同。排版、声明顺序或未列入明细的元数据也会造成差异。请在两版分别运行 luxo gen --check。", refs,
	})
	old, next := schemaFacts(before), schemaFacts(after)
	compareSchemaDeclarations(before, after, old, next)
	details := compareFacts(old, next)
	if len(details) != 0 {
		r.Changes = append(r.Changes, Change{
			"sdk-contract", "公开 Schema", "客户端生成元数据变化", "类型用途、公开主键、查询构建器、默认页大小或弃用标记发生变化。",
			"重新生成受影响的客户端并验证调用。", details, refs,
		})
	}
}

func (r *Report) compareImplementation(before, after snapshot, storageOnly map[string]bool) []string {
	details := make([]Detail, 0)
	refs := make([]string, 0)
	for _, path := range sortedUnion(before.files, after.files) {
		if path == lockPath || path == schemaPath || storageOnly[path] {
			continue
		}
		a, aExists := before.files[path]
		b, bExists := after.files[path]
		if aExists && bExists && a == b {
			continue
		}
		old, next := "缺少", "缺少"
		if aExists {
			old = "有文件"
			refs = append(refs, r.record("baseline", "implementation_file", path, "基线文件", 0))
		}
		if bExists {
			next = "有文件"
			refs = append(refs, r.record("target", "implementation_file", path, "目标文件", 0))
		}
		if aExists && bExists {
			next = "内容有变"
		}
		details = append(details, Detail{Subject: path, Before: old, After: next})
	}
	if len(details) > 0 {
		r.Changes = append(r.Changes, Change{
			"implementation", "实现", "文件内容变化", fmt.Sprintf("%d 个实现或输入文件新增、移除或修改。", len(details)),
			"使用独立业务样例核对结果、权限和副作用。", details, refs,
		})
	}
	return refs
}

func sortedUnion[V any](before, after map[string]V) []string {
	names := make(map[string]struct{}, len(before)+len(after))
	for key := range before {
		names[key] = struct{}{}
	}
	for key := range after {
		names[key] = struct{}{}
	}
	return slices.Sorted(maps.Keys(names))
}

type reportBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *reportBuffer) Write(data []byte) (int, error) {
	if len(data) > MaxReportBytes-b.Len() {
		b.overflow = true
		return 0, ErrReportTooLarge
	}
	return b.Buffer.Write(data)
}

// Write encodes one Studio-compatible document. A size rejection occurs before
// the destination is written.
func Write(dst io.Writer, report Report) error {
	return writeReport(dst, report)
}

func writeReport[T Report | TestReport](dst io.Writer, report T) error {
	var buffer reportBuffer
	if err := json.MarshalWrite(&buffer, report, json.Deterministic(true), jsontext.EscapeForHTML(true)); err != nil {
		if buffer.overflow {
			return ErrReportTooLarge
		}
		return err
	}
	if _, err := buffer.Write([]byte{'\n'}); err != nil {
		return err
	}
	written, err := dst.Write(buffer.Bytes())
	if err == nil && written != buffer.Len() {
		return io.ErrShortWrite
	}
	return err
}
