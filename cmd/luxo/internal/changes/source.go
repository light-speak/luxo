package changes

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

func (r *Report) annotateContract(change *Change, before, after snapshot, targetSource *snapshotSource) bool {
	compiled := targetSource.verify(after)
	if compiled == nil {
		return false
	}
	issues, err := compiled.Compare(before.lock, after.sources)
	if err != nil {
		return false
	}
	byBinding := make(map[binding][]compilerdiag.Issue, len(issues))
	for _, issue := range issues {
		key := binding{issue.Change.Path, issue.Code}
		byBinding[key] = append(byBinding[key], issue)
	}
	seen := make(map[binding]bool, len(issues))
	complete := len(issues) > 0
	for index := range change.Details {
		entry := &change.Details[index]
		group := byBinding[entry.binding]
		if len(group) != 1 {
			continue
		}
		issue := group[0]
		seen[entry.binding] = true
		complete = r.attachLocation(change, entry, issue, after.sources) && complete
	}
	return complete && len(seen) == len(issues)
}

func (r *Report) attachLocation(change *Change, entry *Detail, issue compilerdiag.Issue, sources map[string]string) bool {
	entry.Code = issue.Code
	for _, method := range issue.Change.Affected {
		entry.Affected = append(entry.Affected, safeName(method))
	}
	if _, found := sources[issue.File]; !found {
		return false
	}
	entry.Path = issue.File
	entry.Line = issue.Range.Start.Line + 1
	entry.Range = &issue.Range
	ref := r.record("target", "source_location", entry.Path, "候选声明", entry.Line)
	if !slices.Contains(change.Evidence, ref) {
		change.Evidence = append(change.Evidence, ref)
	}
	return !issue.Change.Incomplete
}

type snapshotSource struct {
	checked  bool
	result   *semantic.Result
	compiled *compilerdiag.CompiledSnapshot
	issue    error
}

func (s *snapshotSource) verify(current snapshot) *compilerdiag.CompiledSnapshot {
	if !s.checked {
		s.result, s.issue = analyzeSource(current)
		if s.issue == nil {
			s.compiled, s.issue = compilerdiag.CompileSnapshot(s.result, current.lock)
		}
		s.checked = true
	}
	return s.compiled
}

// Report the stage and source location without copying private code or
// configuration values into a shareable change report.
func analyzeSource(target snapshot) (*semantic.Result, error) {
	if len(target.sources) == 0 {
		return nil, errors.New("missing origin/*.luxo / 未找到 Luxo 源码")
	}
	policies, valid := sourceCachePolicy(target.cache)
	if !valid {
		return nil, errors.New("invalid " + cachepolicy.Filename + " / 缓存策略无效")
	}
	files := make([]*ast.File, 0, len(target.sources))
	for _, path := range slices.Sorted(maps.Keys(target.sources)) {
		tokens, lexErrors := lexer.New(target.sources[path], path).Tokenize()
		if len(lexErrors) != 0 {
			return nil, fmt.Errorf("lexer / 词法分析 %q", lexErrors[0].Pos.String())
		}
		file, parseErrors := parser.New(tokens).Parse(path)
		if len(parseErrors) != 0 {
			return nil, fmt.Errorf("parser / 语法分析 %q", parseErrors[0].Pos.String())
		}
		files = append(files, file)
	}
	analyzed := semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true, CachePolicies: policies})
	if len(analyzed.Errors) != 0 {
		issue := analyzed.Errors[0]
		return nil, fmt.Errorf("semantic / 语义分析 %q %s", issue.Pos.String(), issue.Code())
	}
	return analyzed, nil
}

func sourceCachePolicy(raw []byte) (*cachepolicy.Catalog, bool) {
	if raw == nil {
		return nil, true
	}
	policies, err := cachepolicy.Parse(raw)
	return policies, err == nil
}
