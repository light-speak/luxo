package lsp

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/token"
)

// Keep the cursor and its identifier in byte offsets. Only the protocol
// boundary counts UTF-16 units. Reject positions inside a surrogate pair.
type editorCursor struct {
	source             string
	offset, start, end int
}

func cursorAt(src string, pos Position) (editorCursor, bool) {
	if pos.Line < 0 || pos.Character < 0 {
		return editorCursor{}, false
	}
	line := 0
	for range pos.Line {
		delta := strings.IndexByte(src[line:], '\n')
		if delta < 0 {
			return editorCursor{}, false
		}
		line += delta + 1
	}
	i := line
	for left := pos.Character; left > 0; {
		if i == len(src) || src[i] == '\n' {
			return editorCursor{}, false
		}
		if src[i] < utf8.RuneSelf {
			i++
			left--
			continue
		}
		r, size := utf8.DecodeRuneInString(src[i:])
		left -= utf16.RuneLen(r)
		if left < 0 {
			return editorCursor{}, false
		}
		i += size
	}
	start, end := identifierStart(src, i), i
	for end < len(src) {
		r, size := utf8.DecodeRuneInString(src[end:])
		if !identifierRune(r) {
			break
		}
		end += size
	}
	return editorCursor{source: src, offset: i, start: start, end: end}, true
}

func identifierRune(r rune) bool          { return r == '_' || r >= '0' && r <= '9' || unicode.IsLetter(r) }
func (c editorCursor) after(ch byte) bool { return c.start > 0 && c.source[c.start-1] == ch }
func (c editorCursor) memberDot() int {
	for i := c.start - 1; i >= 0; i-- {
		switch c.source[i] {
		case ' ', '\t', '\r', '\n':
			continue
		case '.':
			if i > 0 && c.source[i-1] == '?' {
				return i - 1
			}
			return i
		default:
			return -1
		}
	}
	return -1
}

func (c editorCursor) previous() byte {
	if c.offset == 0 || c.source[c.offset-1] == '\n' {
		return 0
	}
	return c.source[c.offset-1]
}
func (c editorCursor) prefix() string { return c.source[c.start:c.offset] }
func (c editorCursor) word() string   { return c.source[c.start:c.end] }

func identifierStart(text string, end int) int {
	for end > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:end])
		if !identifierRune(r) {
			break
		}
		end -= size
	}
	return end
}

func (c editorCursor) receiver() string {
	if !c.after('.') {
		return ""
	}
	end := c.start - 1
	if end > 0 && c.source[end-1] == '?' {
		end--
	}
	return c.source[identifierStart(c.source, end):end]
}

func tokenIndex(tokens []token.Token, offset int) (int, bool) {
	return slices.BinarySearchFunc(tokens, offset, func(t token.Token, offset int) int { return cmp.Compare(t.Pos.Offset, offset) })
}

func (d *Document) tokenAtOffset(offset int) *token.Token {
	idx, exact := tokenIndex(d.Tokens, offset)
	if !exact {
		idx--
	}
	if idx >= 0 {
		t := &d.Tokens[idx]
		if offset-t.Pos.Offset < len(t.Val) && t.Type != token.EOF {
			return t
		}
	}
	return nil
}
