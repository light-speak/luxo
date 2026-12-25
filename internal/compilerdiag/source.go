package compilerdiag

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Span converts the compiler's byte offset and a byte width on the same line.
// The parser also synthesizes positions without a concrete token or offset.
func Span(content string, pos token.Position, width int) Range {
	if pos.Line < 1 || pos.Col < 1 {
		return Range{}
	}
	start := Position{Line: pos.Line - 1, Character: pos.Col - 1}
	if pos.Offset < 0 || pos.Offset > len(content) || (pos.Offset == 0 && pos.Col != 1) {
		return Range{Start: start, End: start}
	}
	prefix := content[:pos.Offset]
	line := prefix[strings.LastIndexByte(prefix, '\n')+1:]
	start.Character = UTF16Length(line)
	tail := content[pos.Offset:]
	tail = tail[:min(len(tail), max(0, width))]
	end := Position{Line: start.Line, Character: start.Character + UTF16Length(tail)}
	return Range{Start: start, End: end}
}

// UTF16Length counts the code units used for columns in the LSP and CLI.
func UTF16Length(text string) int {
	n := 0
	for _, r := range text {
		n += utf16.RuneLen(r)
	}
	return n
}

// ForFile only consumes existing analysis. No project pass, source read or
// allocation is necessary for a file without diagnostics.
func ForFile(content, filename string, tokens []token.Token, lexErrs []lexer.Error, parseErrs []parser.Error, result *semantic.Result) []Issue {
	var issues []Issue
	if n := len(lexErrs) + len(parseErrs); n > 0 {
		issues = make([]Issue, 0, n)
	}
	VisitFile(content, filename, tokens, lexErrs, parseErrs, result, func(issue Issue) {
		issues = append(issues, issue)
	})
	return issues
}

// VisitFile sends diagnostics directly to a frontend, avoiding an intermediate slice.
func VisitFile(content, filename string, tokens []token.Token, lexErrs []lexer.Error, parseErrs []parser.Error, result *semantic.Result, visit func(Issue)) {
	s := sourceFile{content, tokens}
	for _, problem := range lexErrs {
		issue := s.at(problem.Pos, 0, "luxo/lexer", "lexer.invalid", problem.Message)
		if fix := s.replacement(problem.Pos); fix != nil {
			issue.Code = "lexer.fullwidth"
			issue.Fix = fix
		}
		visit(issue)
	}
	for _, problem := range parseErrs {
		issue := s.at(problem.Pos, 0, "luxo/parser", problem.DiagnosticCode(), problem.Message)
		if problem.LegacyByModelField() {
			s.legacyByFix(problem.Pos, &issue)
		}
		visit(issue)
	}
	if result == nil {
		return
	}
	for _, problem := range result.Errors {
		if problem.Pos.File == "" || problem.Pos.File == filename {
			visit(s.semanticError(problem))
		}
	}
	for _, warning := range result.Warnings {
		if warning.Pos.File != "" && warning.Pos.File != filename {
			continue
		}
		d := s.at(warning.Pos, warning.NameLen, "luxo/semantic", "semantic.warning", warning.Message)
		if warning.NameLen > 0 {
			d.Code = "semantic.unused_variable"
		}
		d.Severity = "warning"
		visit(d)
	}
}

func (s sourceFile) semanticError(problem semantic.Error) Issue {
	code := cmp.Or(problem.Code(), "semantic.error")
	pos := problem.Pos
	if reference := problem.Reference(); reference != nil {
		pos = *reference
	}
	if code == semantic.UnknownFieldCode || code == semantic.UnknownTypeCode || code == semantic.ViaMemberCode {
		index, ok := s.tokenIndex(pos)
		if ok && index+1 < len(s.tokens) {
			t := s.tokens[index].Type
			if (code == semantic.UnknownFieldCode && (t == token.Dot || t == token.SafeDot)) ||
				(code == semantic.UnknownTypeCode && t == token.LBracket) || (code == semantic.ViaMemberCode && t == token.Dot) {
				if next := token.SkipComments(s.tokens, index+1); next < len(s.tokens) {
					pos = s.tokens[next].Pos
				}
			}
		}
	}
	issue := s.at(pos, 0, "luxo/semantic", code, problem.Message)
	issue.Suggestion = problem.Suggestion()
	return issue
}

// legacyByFix requires both old arguments to be plain identifiers. Any extra
// token, comment, or source mismatch leaves the original comma diagnostic.
func (s sourceFile) legacyByFix(pos token.Position, issue *Issue) {
	index, found := s.tokenIndex(pos)
	if !found || index < 4 || index+2 >= len(s.tokens) {
		return
	}
	group := s.tokens[index-4 : index+3]
	expected := [7]token.Type{token.At, token.Ident, token.LParen, token.Ident, token.Comma, token.Ident, token.RParen}
	for i, typ := range expected {
		if group[i].Type != typ {
			return
		}
	}
	if group[1].Val != "by" || !s.onlyWhitespaceBetween(group) {
		return
	}
	target, local := group[3], group[5]
	issue.Range = Range{Start: Span(s.text, target.Pos, len(target.Val)).Start, End: Span(s.text, local.Pos, len(local.Val)).End}
	issue.Fix = &Edit{Title: "Rewrite @by as local -> target / 改用从本地到目标的 @by 映射", NewText: local.Val + " -> " + target.Val}
}

func (s sourceFile) onlyWhitespaceBetween(group []token.Token) bool {
	end := max(0, group[0].Pos.Offset)
	for _, item := range group {
		start := item.Pos.Offset
		if start < end || start > len(s.text) || strings.TrimSpace(s.text[end:start]) != "" ||
			!strings.HasPrefix(s.text[start:], item.Val) {
			return false
		}
		end = start + len(item.Val)
	}
	return true
}

type sourceFile struct {
	text   string
	tokens []token.Token
}

func (s sourceFile) tokenIndex(pos token.Position) (int, bool) {
	index, found := slices.BinarySearchFunc(s.tokens, pos.Offset, func(item token.Token, offset int) int { return cmp.Compare(item.Pos.Offset, offset) })
	return index, found && s.tokens[index].Pos == pos
}
func (s sourceFile) tokenAt(pos token.Position) token.Token {
	index, found := s.tokenIndex(pos)
	if !found {
		return token.Token{}
	}
	return s.tokens[index]
}

func (s sourceFile) at(pos token.Position, width int, source, code, msg string) Issue {
	if width == 0 && pos.Offset >= 0 && pos.Offset < len(s.text) {
		tok := s.tokenAt(pos)
		rest := s.text[pos.Offset:]
		if tok.Val != "" && strings.HasPrefix(rest, tok.Val) && !strings.ContainsAny(tok.Val, "\r\n") {
			width = len(tok.Val)
		} else {
			_, width = utf8.DecodeRuneInString(rest)
		}
	}
	return Issue{Code: code, Severity: "error", Source: source, File: pos.File, Range: Span(s.text, pos, width), Message: msg}
}

// Only substitute unambiguous punctuation that the lexer rejected as code.
// Never inspect a message, infer a user's intended identifier or edit literals.
func (s sourceFile) replacement(pos token.Position) *Edit {
	t := s.tokenAt(pos)
	if t.Type != token.Illegal || pos.Offset < 0 || pos.Offset >= len(s.text) || !strings.HasPrefix(s.text[pos.Offset:], t.Val) {
		return nil
	}
	switch t.Val {
	case "，":
		return &Edit{Title: "Replace ， with , / 替换为半角 ,", NewText: ","}
	case "：":
		return &Edit{Title: "Replace ： with : / 替换为半角 :", NewText: ":"}
	case "（":
		return &Edit{Title: "Replace （ with ( / 替换为半角 (", NewText: "("}
	case "）":
		return &Edit{Title: "Replace ） with ) / 替换为半角 )", NewText: ")"}
	case "｛":
		return &Edit{Title: "Replace ｛ with { / 替换为半角 {", NewText: "{"}
	case "｝":
		return &Edit{Title: "Replace ｝ with } / 替换为半角 }", NewText: "}"}
	case "［":
		return &Edit{Title: "Replace ［ with [ / 替换为半角 [", NewText: "["}
	case "］":
		return &Edit{Title: "Replace ］ with ] / 替换为半角 ]", NewText: "]"}
	case "＠":
		return &Edit{Title: "Replace ＠ with @ / 替换为半角 @", NewText: "@"}
	}
	return nil
}
