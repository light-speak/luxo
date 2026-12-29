package changes

import (
	"crypto/sha256"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
	"github.com/light-speak/luxo/cmd/luxo/internal/testplan"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestChangedSourceReasonsRequireEvidenceForEveryBody(t *testing.T) {
	const path = "origin/shop/库存.luxo"
	const source = `// 中文源码的位置按字节计数
fn 标签(数量: Int): String {
  if 数量 > 0 { return "件数 ${数量 + 1}，{已确认}" }
  return "暂无"
}
fn estimate(quantity: Int): Int @service { return quantity + 1 }
fn pending(): Result<Int> @native
api describe(): String { return 标签(2) }
`
	edited := strings.NewReplacer("数量 + 1", "数量 + 2", "quantity + 1", "quantity + 2",
		"标签(2)", "标签(3)").Replace(source)
	before, after := snapshot{sources: map[string]string{path: source}}, snapshot{sources: map[string]string{path: edited}}
	left, err := analyzeSource(before)
	if err != nil {
		t.Fatal(err)
	}
	right, err := analyzeSource(after)
	if err != nil {
		t.Fatal(err)
	}
	changes := []behavior.Change{
		{ID: "fn:shop/标签", Entries: []string{"api:shop/describe"}},
		{ID: "service:shop/estimate", Entries: []string{"service:shop/estimate"}},
		{ID: "api:shop/describe", Entries: []string{"api:shop/describe"}},
	}
	if got := changedSourceReasons(&before, &after, left, right, changes); len(got) != 0 {
		t.Fatalf("all changed bodies are attributable: %+v", got)
	}
	want := []testplan.Reason{{Code: "source-unattributed", Subject: path}}
	for i, change := range changes {
		t.Run(change.ID, func(t *testing.T) {
			partial := slices.Clone(changes)
			partial[i].Entries = nil
			if got := changedSourceReasons(&before, &after, left, right, partial); !slices.Equal(got, want) {
				t.Fatalf("missing entry attribution for %s gave %+v, want %+v", change.ID, got, want)
			}
		})
	}
}

func TestChangedSourceReasonsRejectChangesOutsideCallableBodies(t *testing.T) {
	const path = "origin/shop.luxo"
	const source = `event Updated(id: Int)
on Updated { val affected = 2 }
fn adjust(score: Int = 3): Int { return score + 1 }
api next(): Int { return adjust() }
`
	const unchanged = "origin/other.luxo"
	for _, tc := range []struct{ name, old, revised, code string }{
		{"default", "Int = 3", "Int = 4", "declarations-changed"},
		{"listener", "affected = 2", "affected = 3", "declarations-changed"},
		{"callable name", "api next()", "api renamed()", "declarations-changed"},
		{"comment and whitespace", "return score + 1 }", "return score  +   1\n/* 正常注释 */\n}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := snapshot{sources: map[string]string{path: source, unchanged: "// unchanged\n"}}
			revised := strings.Replace(source, tc.old, tc.revised, 1)
			after := snapshot{sources: map[string]string{path: revised, unchanged: "// unchanged\n"}}
			left, err := analyzeSource(before)
			if err != nil {
				t.Fatal(err)
			}
			right, err := analyzeSource(after)
			if err != nil {
				t.Fatal(err)
			}
			var want []testplan.Reason
			if tc.code != "" {
				want = []testplan.Reason{{Code: tc.code, Subject: path}}
			}
			if got := changedSourceReasons(&before, &after, left, right, nil); !slices.Equal(got, want) {
				t.Fatalf("reason = %+v, want %+v", got, want)
			}
		})
	}
}

func TestChangedSourceReasonsTreatAddedRemovedFilesAsDeclarations(t *testing.T) {
	before := snapshot{sources: map[string]string{"origin/old.luxo": "// removed"}}
	after := snapshot{sources: map[string]string{"origin/new.luxo": "// added"}}
	want := []testplan.Reason{
		{Code: "declarations-changed", Subject: "origin/new.luxo"},
		{Code: "declarations-changed", Subject: "origin/old.luxo"},
	}
	if got := changedSourceReasons(&before, &after, nil, nil, nil); !slices.Equal(got, want) {
		t.Fatalf("reason = %+v, want %+v", got, want)
	}
}

func TestChangedSourceReasonsRejectMissingSourceAnalysis(t *testing.T) {
	const path = "origin/shop.luxo"
	before := snapshot{sources: map[string]string{path: "fn adjust(): Int { return 1 }"}}
	after := snapshot{sources: map[string]string{path: "fn adjust(): Int { return 2 }"}}
	want := []testplan.Reason{{Code: "source-unattributed", Subject: path}}
	if got := changedSourceReasons(&before, &after, nil, nil, nil); !slices.Equal(got, want) {
		t.Fatalf("reason = %+v, want %+v", got, want)
	}
}

func TestChangedSourceReasonsRejectDigestWithoutSource(t *testing.T) {
	const path = "origin/shop.luxo"
	before := snapshot{files: map[string][sha256.Size]byte{path: sha256.Sum256([]byte("fn available(): Int { return 1 }"))}}
	after := snapshot{sources: map[string]string{path: "fn available(): Int { return 2 }"}}
	want := []testplan.Reason{{Code: "source-unattributed", Subject: path}}
	if got := changedSourceReasons(&before, &after, nil, nil, nil); !slices.Equal(got, want) {
		t.Fatalf("reason = %+v, want %+v", got, want)
	}
}

func TestChangedSourceReasonsRejectUnusableBoundaries(t *testing.T) {
	const path = "origin/shop.luxo"
	const source = "api available(): Int { return 1 }"
	for _, sample := range []struct {
		name   string
		change func(*snapshot, *semantic.Result)
	}{
		{"duplicate analyzed file", func(_ *snapshot, result *semantic.Result) {
			result.Files = append(result.Files, result.Files[0])
		}},
		{"lexer error", func(snapshot *snapshot, _ *semantic.Result) {
			snapshot.sources[path] += " #"
		}},
		{"truncated token stream", func(snapshot *snapshot, _ *semantic.Result) {
			snapshot.sources[path] += "\x00suffix"
		}},
		{"wrong opening brace", func(_ *snapshot, result *semantic.Result) {
			result.Files[0].APIs[0].Body.Pos.Offset++
		}},
		{"wrong closing brace", func(_ *snapshot, result *semantic.Result) {
			result.Files[0].APIs[0].Body.EndPos.Offset++
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			before := snapshot{sources: map[string]string{path: source}}
			after := snapshot{sources: map[string]string{path: strings.Replace(source, "1", "2", 1)}}
			left, err := analyzeSource(before)
			if err != nil {
				t.Fatal(err)
			}
			right, err := analyzeSource(after)
			if err != nil {
				t.Fatal(err)
			}
			sample.change(&after, right)
			changes := []behavior.Change{{ID: "api:shop/available", Entries: []string{"api:shop/available"}}}
			want := []testplan.Reason{{Code: "source-unattributed", Subject: path}}
			if got := changedSourceReasons(&before, &after, left, right, changes); !slices.Equal(got, want) {
				t.Fatalf("reason = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSourceTokenComparisonPreservesWhenArmBoundaries(t *testing.T) {
	before, bad := lexer.New("when x { 0 -> x\n -1 -> 2 }", "origin/shop.luxo").Tokenize()
	after, otherBad := lexer.New("when x { 0 -> x -1 -> 2 }", "origin/shop.luxo").Tokenize()
	if len(bad)+len(otherBad) != 0 {
		t.Fatalf("unexpected lexical errors: %+v %+v", bad, otherBad)
	}
	if sameSourceTokens(before, after) {
		t.Fatal("a possible when arm boundary was ignored")
	}
}
