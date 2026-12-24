package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
	"github.com/spf13/cobra"
)

type checkReport struct {
	FormatVersion int                  `json:"format_version"`
	OK            bool                 `json:"ok"`
	Contract      string               `json:"contract"`
	Protected     string               `json:"base_lock,omitempty"`
	Diagnostics   []compilerdiag.Issue `json:"diagnostics"`
}

func newCheckCommand() *cobra.Command {
	var asJSON bool
	var base string
	cmd := &cobra.Command{
		Use:     "check",
		Aliases: []string{"lint"},
		Short:   "Check source and wire contracts without writing / 只读检查源码与通信契约",
		Long: `Check all source files and compare wire declarations with available v3 locks.
JSON positions are zero-based UTF-16. Use gen --check to verify generated files.

检查全部源码并对照现有 v3 锁。JSON 行列从零开始，列按 UTF-16 计。
要核对生成产物是否一致，请运行 luxo gen --check。`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := checkProject(base, cmd.Flags().Changed("base-lock"))
			if err := report.write(cmd.OutOrStdout(), asJSON); err != nil {
				return err
			}
			if !report.OK {
				return errors.New("check failed / 检查未通过")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Write machine-readable diagnostics / 输出结构化诊断")
	cmd.Flags().StringVar(&base, "base-lock", "", "Also check a protected v3 lock / 同时核对指定的 v3 基线")
	return cmd
}

type sourceProject struct {
	tokens  map[string][]token.Token
	files   []*ast.File
	result  *semantic.Result
	sources map[string]string
}

func projectIssue(code, file string, err error) compilerdiag.Issue {
	return compilerdiag.Issue{Code: code, Source: "luxo/project", Severity: "error", File: file, Message: err.Error()}
}

// readSourceProject uses the same module rules and policies as generation.
// Only successful syntax across the project permits semantic analysis.
func readSourceProject() (*sourceProject, []compilerdiag.Issue) {
	paths, err := findSchemaFiles()
	if err != nil {
		return nil, []compilerdiag.Issue{projectIssue("project.source", "", err)}
	}
	project := &sourceProject{files: make([]*ast.File, 0, len(paths)), sources: make(map[string]string, len(paths))}
	project.tokens = make(map[string][]token.Token, len(paths))
	issues := make([]compilerdiag.Issue, 0)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			issues = append(issues, projectIssue("project.read", path, err))
			continue
		}
		text := string(data)
		project.sources[path] = text
		items, lexErrs := lexer.New(text, path).Tokenize()
		file, parseErrs := parser.New(items).Parse(path)
		if len(lexErrs)+len(parseErrs) > 0 {
			issues = append(issues, compilerdiag.ForFile(text, path, items, lexErrs, parseErrs, nil)...)
			continue
		}
		project.tokens[path] = items
		project.files = append(project.files, file)
	}
	policies, err := loadCachePolicies(cachepolicy.Filename)
	if err != nil {
		issues = append(issues, projectIssue("project.cache_policy", cachepolicy.Filename, err))
	}
	if len(issues) > 0 {
		return nil, issues
	}
	project.result = semantic.AnalyzeWithOptions(project.files, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
	if len(project.result.Errors)+len(project.result.Warnings) > 0 {
		for i, path := range paths {
			compilerdiag.VisitFile(project.sources[path], path, project.tokens[path], nil, nil, project.result, func(issue compilerdiag.Issue) {
				if issue.File != "" || i == 0 {
					issues = append(issues, issue)
				}
			})
		}
	}
	if len(project.result.Errors) > 0 {
		return nil, issues
	}
	return project, issues
}

func checkProject(base string, explicit bool) checkReport {
	project, issues := readSourceProject()
	report := checkReport{FormatVersion: 1, Contract: "skipped", Protected: base, Diagnostics: issues}
	if project != nil {
		report.compare(project, explicit)
	}
	report.OK = !slices.ContainsFunc(report.Diagnostics, func(d compilerdiag.Issue) bool { return d.Severity == "error" })
	slices.SortStableFunc(report.Diagnostics, func(a, b compilerdiag.Issue) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Range.Start.Line, b.Range.Start.Line), cmp.Compare(a.Range.Start.Character, b.Range.Start.Character), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Message, b.Message))
	})
	return report
}

func readBaseline(path string, explicit bool) (*lockfile.LockFile, error) {
	if explicit {
		if strings.TrimSpace(path) == "" {
			return nil, errors.New("--base-lock requires a file / --base-lock 需要文件路径")
		}
		return lockfile.LoadExisting(path)
	}
	local, data, err := lockfile.LoadSnapshot("luxo.lock")
	if err != nil || len(data) == 0 {
		return nil, err
	}
	return local, nil
}

func (r *checkReport) compare(project *sourceProject, explicit bool) {
	local, err := readBaseline("", false)
	if err != nil {
		r.Diagnostics = append(r.Diagnostics, projectIssue("contract.lock", "luxo.lock", err))
		return
	}
	var protected *lockfile.LockFile
	// Only collapse the literal local path. Cleaning an arbitrary path may
	// change its meaning in the presence of a symlink followed by "..".
	if explicit && local != nil && (r.Protected == "luxo.lock" || filepath.ToSlash(r.Protected) == "./luxo.lock") {
		protected = local
	} else if explicit {
		protected, err = readBaseline(r.Protected, true)
		if err != nil {
			r.Diagnostics = append(r.Diagnostics, projectIssue("contract.baseline", r.Protected, err))
			return
		}
	}
	issues, err := compilerdiag.CheckContracts(project.result, project.sources, local, protected)
	if err != nil {
		r.Diagnostics = append(r.Diagnostics, projectIssue("contract.compile", "", err))
		return
	}
	r.Diagnostics = append(r.Diagnostics, issues...)
	r.Contract = "checked"
	if local == nil && protected == nil {
		r.Contract = "absent"
	}
}

func (r checkReport) write(out io.Writer, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		return enc.Encode(r)
	}
	var b strings.Builder
	for _, issue := range r.Diagnostics {
		if issue.File != "" {
			fmt.Fprintf(&b, "%s:%d:%d: ", issue.File, issue.Range.Start.Line+1, issue.Range.Start.Character+1)
		}
		fmt.Fprintf(&b, "%s [%s] %s\n", issue.Severity, issue.Code, issue.Message)
		if c := issue.Change; c != nil {
			fmt.Fprintf(&b, "  %s · %s\n", c.Baseline, strings.Join(c.Affected, ", "))
		}
		if issue.Suggestion != "" {
			fmt.Fprintln(&b, "  "+issue.Suggestion)
		}
		if issue.Fix != nil {
			fmt.Fprintln(&b, "  "+issue.Fix.Title)
		}
	}
	switch r.Contract {
	case "absent":
		b.WriteString("Source checked, no baseline / 源码已检查，缺少契约基线\n")
	case "checked":
		b.WriteString("Source and contracts checked / 已检查源码和通信契约\n")
	case "skipped":
		b.WriteString("Contract check skipped / 未完成契约核对\n")
	}
	_, err := io.WriteString(out, b.String())
	return err
}
