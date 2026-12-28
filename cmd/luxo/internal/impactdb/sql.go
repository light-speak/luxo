package impactdb

import (
	"errors"
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/migrationfile"
	"github.com/light-speak/luxo/internal/sqllex"
)

type sqlKind uint8

const (
	symbol sqlKind = iota
	word
	quotedWord
	literal
	comment
	unclosed
)

type sqlToken struct {
	text string
	line int
	kind sqlKind
}

type sqlTokens []sqlToken

func (tokens sqlTokens) starts(words ...string) bool {
	if len(tokens) < len(words) {
		return false
	}
	for i, expected := range words {
		if tokens[i].kind != word || !strings.EqualFold(tokens[i].text, expected) {
			return false
		}
	}
	return true
}

func (tokens sqlTokens) skip(words ...string) sqlTokens {
	if tokens.starts(words...) {
		return tokens[len(words):]
	}
	return tokens
}

func (t sqlToken) identifier() string {
	switch t.kind {
	case word:
		// PostgreSQL folds ASCII in unquoted UTF-8 identifiers.
		return strings.Map(func(char rune) rune {
			if char >= 'A' && char <= 'Z' {
				return char + ('a' - 'A')
			}
			return char
		}, t.text)
	case quotedWord:
		return strings.ReplaceAll(t.text[1:len(t.text)-1], `""`, `"`)
	default:
		return ""
	}
}

func (t sqlToken) isSymbol(text string) bool { return t.kind == symbol && t.text == text }

type scanner struct {
	text string
	pos  int
	line int
}

func (s *scanner) next() (sqlToken, bool) {
	start := s.pos
	for start < len(s.text) && strings.ContainsRune(" \t\r\n\f\v", rune(s.text[start])) {
		start++
	}
	if start == len(s.text) {
		return sqlToken{}, false
	}
	s.advance(start)
	startLine := s.line
	kind, end := scanSQLToken(s.text, start)
	s.advance(end)
	return sqlToken{text: s.text[start:end], line: startLine, kind: kind}, true
}

func (s *scanner) advance(end int) {
	raw := s.text[s.pos:end]
	s.line += strings.Count(raw, "\n")
	if strings.ContainsRune(raw, '\r') {
		s.line += strings.Count(raw, "\r") - strings.Count(raw, "\r\n")
		if end < len(s.text) && s.text[end] == '\n' && raw[len(raw)-1] == '\r' {
			s.line--
		}
	}
	s.pos = end
}

func scanSQLToken(text string, start int) (sqlKind, int) {
	if end, closed := sqllex.ScanComment(text, start); end != start {
		return delimitedToken(comment, end, closed)
	}
	if end, closed := sqllex.ScanLiteral(text, start); end != start {
		return delimitedToken(literal, end, closed)
	}
	current := text[start]
	if current == '"' {
		end, closed := sqllex.ScanQuoted(text, start+1, '"', false)
		return delimitedToken(quotedWord, end, closed)
	}
	if !sqllex.IsIdentifierStart(current) {
		return symbol, start + 1
	}
	if (current == 'E' || current == 'e') && start+1 < len(text) && text[start+1] == '\'' {
		end, closed := sqllex.ScanLiteral(text, start+1)
		return delimitedToken(literal, end, closed)
	}
	end := start + 1
	for end < len(text) && sqllex.IsIdentifierByte(text[end]) {
		end++
	}
	return word, end
}

func delimitedToken(kind sqlKind, end int, closed bool) (sqlKind, int) {
	if !closed {
		return unclosed, end
	}
	return kind, end
}

const (
	sectionUp   = "up"
	sectionDown = "down"
)

type migrationSQL struct {
	index     *Index
	file      string
	module    string
	direction string
	opaque    bool
	reference bool
	rollback  map[*tableColumns]map[string]*columnHistory
}

func (index *Index) scanSQL(file, module, text string) {
	m := migrationSQL{index: index, file: file, module: module, reference: module != ""}
	up, err := migrationfile.LocateSection(text, "UP")
	if err != nil && !m.reference {
		m.unresolved(1, err.Error())
		return
	}
	down, downErr := migrationfile.LocateSection(text, "DOWN")
	if err == nil {
		m.scan(text, up, sectionUp)
	} else if downErr != nil && !errors.Is(downErr, migrationfile.ErrManualRollback) {
		// Module directories may contain unsectioned SQL used outside this runner.
		m.scan(text, migrationfile.Section{End: len(text)}, "")
	}
	if downErr == nil {
		m.scan(text, down, sectionDown)
	} else if errors.Is(downErr, migrationfile.ErrManualRollback) {
		s := scanner{text: text, line: 1}
		s.advance(down.Header)
		m.unresolved(s.line, downErr.Error())
	}
}

func (m *migrationSQL) scan(text string, section migrationfile.Section, direction string) {
	m.direction, m.opaque, m.rollback = direction, false, nil
	s := scanner{text: text[:section.End], line: 1}
	s.advance(section.Start)
	var statement sqlTokens
	depth := 0
	for token, ok := s.next(); ok; token, ok = s.next() {
		switch {
		case token.kind == comment:
		case token.kind == unclosed:
			m.incomplete(append(statement, token))
			return
		case token.isSymbol(";") && depth == 0:
			m.inspect(statement)
			statement = statement[:0]
		default:
			if token.isSymbol("(") {
				depth++
			} else if token.isSymbol(")") {
				depth--
			}
			statement = append(statement, token)
		}
	}
	// The runner also executes a balanced final statement at the end of a section.
	if depth != 0 {
		m.incomplete(statement)
		return
	}
	m.inspect(statement)
}

func (m migrationSQL) incomplete(statement sqlTokens) {
	if len(statement) != 0 {
		m.unresolved(statement[0].line, "incomplete migration statement")
	}
}

func (m migrationSQL) unresolved(line int, message string) {
	if m.index.unknown == nil {
		m.index.unknown = make(map[string][]string)
	}
	m.index.unknown[m.module] = append(m.index.unknown[m.module], fmt.Sprintf("%s:%d: %s", m.file, line, message))
}
