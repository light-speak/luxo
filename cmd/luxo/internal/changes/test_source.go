package changes

import (
	"cmp"
	"maps"
	"slices"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
	"github.com/light-speak/luxo/cmd/luxo/internal/testplan"
	"github.com/light-speak/luxo/internal/projectfiles"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func changedSourceReasons(a, b *snapshot, left, right *semantic.Result, changes []behavior.Change) []testplan.Reason {
	attributed := make(map[string]bool, len(changes))
	for _, change := range changes {
		if len(change.Entries) != 0 {
			attributed[change.ID] = true
		}
	}
	baseFiles, targetFiles := checkedSourceFiles(left), checkedSourceFiles(right)
	var reasons []testplan.Reason
	for _, path := range sourceSnapshotPaths(a, b) {
		before, hasBefore := a.sources[path]
		after, hasAfter := b.sources[path]
		if hasBefore && hasAfter && before == after {
			continue
		}
		var code string
		switch {
		case missingSnapshotSource(a, path, hasBefore) || missingSnapshotSource(b, path, hasAfter):
			code = "source-unattributed"
		case !hasBefore || !hasAfter:
			code = "declarations-changed"
		default:
			code = changedSourceFile(path, before, after, baseFiles[path], targetFiles[path], attributed)
		}
		if code != "" {
			reasons = append(reasons, testplan.Reason{Code: code, Subject: path})
		}
	}
	return reasons
}

func checkedSourceFiles(result *semantic.Result) map[string]*ast.File {
	if result == nil || len(result.Errors) != 0 {
		return nil
	}
	files := make(map[string]*ast.File, len(result.Files))
	for _, file := range result.Files {
		if _, duplicate := files[file.Name]; duplicate {
			files[file.Name] = nil
		} else {
			files[file.Name] = file
		}
	}
	return files
}

func sourceSnapshotPaths(a, b *snapshot) []string {
	paths := make(map[string]struct{}, max(len(a.sources), len(b.sources)))
	for _, current := range []*snapshot{a, b} {
		for path := range current.sources {
			if projectfiles.IsSource(path) {
				paths[path] = struct{}{}
			}
		}
		for path := range current.files {
			if projectfiles.IsSource(path) {
				paths[path] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(paths))
}

func missingSnapshotSource(snapshot *snapshot, path string, hasSource bool) bool {
	_, hasDigest := snapshot.files[path]
	return hasDigest && !hasSource
}

func changedSourceFile(path, before, after string, baseFile, targetFile *ast.File, attributed map[string]bool) string {
	old, oldOK := partitionSource(path, before, baseFile)
	next, nextOK := partitionSource(path, after, targetFile)
	if !oldOK || !nextOK {
		return "source-unattributed"
	}
	if len(old.bodies) != len(next.bodies) || !sameSourceTokens(old.tail, next.tail) {
		return "declarations-changed"
	}
	unattributed := false
	for i, body := range old.bodies {
		current := next.bodies[i]
		if body.id != current.id || !sameSourceTokens(body.prefix, current.prefix) {
			return "declarations-changed"
		}
		if !sameSourceTokens(body.tokens, current.tokens) && !attributed[body.id] {
			unattributed = true
		}
	}
	if unattributed {
		return "source-unattributed"
	}
	return ""
}

type sourcePartition struct {
	bodies []sourceBodyTokens
	tail   []token.Token
}

type sourceBodyTokens struct {
	id     string
	prefix []token.Token
	tokens []token.Token
}

type sourceBlock struct {
	id    string
	block *ast.Block
}

func sourceBlocks(file *ast.File) []sourceBlock {
	module := semantic.FileToModule(file.Name).Name
	blocks := make([]sourceBlock, 0, len(file.APIs)+len(file.Functions))
	for _, api := range file.APIs {
		if api.Body != nil {
			blocks = append(blocks, sourceBlock{"api:" + module + "/" + api.Name, api.Body})
		}
	}
	for _, fn := range file.Functions {
		if fn.Body == nil {
			continue
		}
		kind := "fn:"
		for _, directive := range fn.Directives {
			if directive.Name == "service" {
				kind = "service:"
				break
			}
		}
		blocks = append(blocks, sourceBlock{kind + module + "/" + fn.Name, fn.Body})
	}
	slices.SortFunc(blocks, func(a, b sourceBlock) int { return cmp.Compare(a.block.Pos.Offset, b.block.Pos.Offset) })
	return blocks
}

// Keep both braces in the declaration stream. Adding or removing an otherwise
// empty body is still a declaration change.
func partitionSource(path, source string, file *ast.File) (sourcePartition, bool) {
	if file == nil || file.Name != path {
		return sourcePartition{}, false
	}
	tokens, diagnostics := lexer.New(source, path).Tokenize()
	if len(diagnostics) != 0 || tokens[len(tokens)-1].Pos.Offset != len(source) {
		return sourcePartition{}, false
	}
	tokens = tokens[:len(tokens)-1]
	blocks := sourceBlocks(file)
	partition := sourcePartition{bodies: make([]sourceBodyTokens, 0, len(blocks))}
	for _, body := range blocks {
		start, starts := sourceBrace(tokens, body.block.Pos, path, token.LBrace)
		if !starts {
			return sourcePartition{}, false
		}
		end, ends := sourceBrace(tokens[start+1:], body.block.EndPos, path, token.RBrace)
		if !ends {
			return sourcePartition{}, false
		}
		end += start + 1
		partition.bodies = append(partition.bodies, sourceBodyTokens{body.id, tokens[:start+1], tokens[start+1 : end]})
		tokens = tokens[end:]
	}
	partition.tail = tokens
	return partition, true
}

func sourceBrace(tokens []token.Token, pos token.Position, path string, kind token.Type) (int, bool) {
	i, found := slices.BinarySearchFunc(tokens, pos.Offset, func(t token.Token, offset int) int {
		return cmp.Compare(t.Pos.Offset, offset)
	})
	return i, found && pos.File == path && tokens[i].Type == kind
}

func sameSourceTokens(a, b []token.Token) bool {
	whenSeen := false
	for i, j := token.SkipComments(a, 0), token.SkipComments(b, 0); ; {
		if i == len(a) || j == len(b) {
			return i == len(a) && j == len(b)
		}
		first, second := a[i], b[j]
		if first.Type != second.Type || first.Val != second.Val {
			return false
		}
		switch first.Type {
		case token.When:
			whenSeen = true
		case token.LParen, token.Minus:
			// The parser can use a line break before these tokens to split
			// the arms of a when expression. Treat it as source evidence.
			if whenSeen && whenBoundary(a, i) != whenBoundary(b, j) {
				return false
			}
		}
		i, j = token.SkipComments(a, i+1), token.SkipComments(b, j+1)
	}
}

func whenBoundary(tokens []token.Token, i int) bool {
	prev := tokens[i-1]
	return prev.Type != token.Comment && prev.Type != token.DocComment && tokens[i].Pos.Line > prev.Pos.Line
}
