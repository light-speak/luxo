package selection

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/lux/str"
)

// Format returns the canonical compact representation of a selection tree.
func Format(fields []*Field) string {
	if len(fields) == 0 {
		return ""
	}
	var builder strings.Builder
	writeSelection(&builder, fields)
	return builder.String()
}

func writeSelection(builder *strings.Builder, fields []*Field) {
	for index, field := range fields {
		if index > 0 {
			builder.WriteByte(',')
		}
		builder.WriteString(field.Name)
		if len(field.Children) == 0 {
			continue
		}
		builder.WriteByte('{')
		writeSelection(builder, field.Children)
		builder.WriteByte('}')
	}
}

// Field represents a selected field, optionally with nested sub-selections.
type Field struct {
	Name     string
	Children []*Field // nil = leaf field
}

// ReadProjection describes the stored keys needed to compute response fields
// after a write. Generated handlers share the immutable plan across requests.
type ReadProjection struct {
	Stored   []*Field
	Keys     map[string]*Field
	Children map[string]ReadProjection
}

// Select borrows unchanged subtrees. Callers merge business fields afterwards
// so a value read before the write still reflects that earlier snapshot.
func (p ReadProjection) Select(fields []*Field) []*Field {
	result, _ := p.SelectWithChanges(fields)
	return result
}

// SelectWithChanges also reports whether the read substituted keys or
// expanded a default. A caller can skip follow-up work on unchanged trees.
func (p ReadProjection) SelectWithChanges(fields []*Field) ([]*Field, bool) {
	all := fields == nil
	if all {
		fields = p.Stored
	}
	var out []*Field
	for i, f := range fields {
		next := f
		if f != nil {
			if key := p.Keys[f.Name]; key != nil {
				next = key
				if hasField(fields, key.Name) || hasField(out, key.Name) {
					next = nil
				}
			} else if child, ok := p.Children[f.Name]; ok {
				if sub, changed := child.SelectWithChanges(f.Children); changed {
					next = &Field{Name: f.Name, Children: sub}
				}
			}
		}
		if next != f && out == nil {
			out = make([]*Field, i, len(fields))
			copy(out, fields)
		}
		if out != nil && (next != nil || f == nil) {
			out = append(out, next)
		}
	}
	if out == nil {
		return fields, all
	}
	return out, true
}

func hasField(fields []*Field, name string) bool {
	for _, field := range fields {
		if field != nil && field.Name == name {
			return true
		}
	}
	return false
}

// At borrows a selected subtree without copying it. Nil retains the all-fields
// contract; an absent path returns an explicit empty selection.
func At(fields []*Field, path ...string) []*Field {
	for _, name := range path {
		if fields == nil {
			return nil
		}
		found := false
		for _, field := range fields {
			if field != nil && field.Name == name {
				fields, found = field.Children, true
				break
			}
		}
		if !found {
			return []*Field{}
		}
	}
	return fields
}

// IncludesAny reports whether the selection requests a field with one of the
// given names. A nil selection requests all fields.
func IncludesAny(fields []*Field, names ...string) bool {
	if fields == nil {
		return len(names) != 0
	}
	for _, field := range fields {
		if field != nil && slices.Contains(names, field.Name) {
			return true
		}
	}
	return false
}

// WithoutLoadedRelation leaves a response relation out of resolution when
// the same receiver already has its complete selection, or its key found no
// row. The caller retains the original response selection for serialization.
func WithoutLoadedRelation(fields, loaded []*Field, name string, absent bool) []*Field {
	for index, field := range fields {
		if field.Name != name || field.Children == nil {
			continue
		}
		if !absent && !coversField(loaded, field) {
			return fields
		}
		if index == 0 {
			return fields[1:]
		}
		if index == len(fields)-1 {
			return fields[:index]
		}
		remaining := make([]*Field, len(fields)-1)
		copy(remaining, fields[:index])
		copy(remaining[index:], fields[index+1:])
		return remaining
	}
	return fields
}

func coversField(fields []*Field, want *Field) bool {
	for _, field := range fields {
		if field.Name != want.Name {
			continue
		}
		// A bare node has no explicit column list. A narrower, loaded
		// subtree does not prove that all requested columns are present.
		if (want.Children == nil) != (field.Children == nil) {
			return false
		}
		for _, child := range want.Children {
			if !coversField(field.Children, child) {
				return false
			}
		}
		return true
	}
	return false
}

// EnsureField returns fields with name selected. It preserves nil because nil
// means all fields, and never mutates the caller-owned selection slice.
func EnsureField(fields []*Field, name string) []*Field {
	if fields == nil || hasField(fields, name) {
		return fields
	}
	result := make([]*Field, len(fields), len(fields)+1)
	copy(result, fields)
	return append(result, &Field{Name: name})
}

// Merge combines two partial selection trees without mutating either input.
// A nil tree means all fields and therefore dominates a partial selection.
func Merge(left, right []*Field) []*Field {
	if left == nil || right == nil {
		return nil
	}
	result := cloneFields(left)
	positions := make(map[string]int, len(result))
	for index, field := range result {
		positions[field.Name] = index
	}
	for _, field := range right {
		index, exists := positions[field.Name]
		if !exists {
			positions[field.Name] = len(result)
			result = append(result, cloneField(field))
			continue
		}
		result[index].Children = mergeChildren(result[index].Children, field.Children)
	}
	return result
}

// MergeReadOnly combines selections using the same rules as Merge. The result
// may share either input's fields or child slices. Treat all three trees as
// immutable while the result is in use.
//
// Keep the merge table on its own stack frame. Inlining it into batch.add
// forces stack growth even for callers that pass identical selections.
//
//go:noinline
func MergeReadOnly(left, right []*Field) []*Field {
	if left == nil || right == nil {
		return nil
	}
	if len(right) == 0 {
		return left
	}
	return make(readOnlyMerge).merge(left, right)
}

type selectionSliceKey struct {
	first **Field
	size  int
}

func selectionKey(fields []*Field) selectionSliceKey {
	if len(fields) == 0 {
		return selectionSliceKey{}
	}
	return selectionSliceKey{first: &fields[0], size: len(fields)}
}

type readOnlyMerge map[[2]selectionSliceKey][]*Field

func (memo readOnlyMerge) children(left, right []*Field) []*Field {
	if left == nil || right == nil {
		return nil
	}
	if len(right) == 0 {
		return left
	}
	// A shared pair needs one merge even when several parents reference it.
	key := [2]selectionSliceKey{selectionKey(left), selectionKey(right)}
	if saved := memo[key]; saved != nil {
		return saved
	}
	result := memo.merge(left, right)
	memo[key] = result
	return result
}

func (memo readOnlyMerge) merge(left, right []*Field) []*Field {
	result := left
	copied := false
	positions := make(map[string]int, len(left))
	for index, field := range left {
		positions[field.Name] = index
	}
	for _, field := range right {
		index, exists := positions[field.Name]
		if exists {
			previous := result[index].Children
			if previous == nil {
				continue
			}
			children := memo.children(previous, field.Children)
			if children != nil && selectionKey(children) == selectionKey(previous) {
				continue
			}
			field = &Field{Name: field.Name, Children: children}
		}
		if !copied {
			// Retain the original slice identity for an unchanged merge so
			// overlapping duplicates can reuse their earlier result.
			result = make([]*Field, len(left), len(left)+len(right))
			copy(result, left)
			copied = true
		}
		if exists {
			result[index] = field
		} else {
			positions[field.Name] = len(result)
			result = append(result, field)
		}
	}
	return result
}

func mergeChildren(left, right []*Field) []*Field {
	if left == nil || right == nil {
		return nil
	}
	return Merge(left, right)
}

func cloneFields(fields []*Field) []*Field {
	if fields == nil {
		return nil
	}
	result := make([]*Field, len(fields))
	for index, field := range fields {
		result[index] = cloneField(field)
	}
	return result
}

func cloneField(field *Field) *Field {
	if field == nil {
		return nil
	}
	return &Field{Name: field.Name, Children: cloneFields(field.Children)}
}

// ForRead isolates the column selection of one synchronous read on a
// reusable query. The builder header is copied, its filters stay shared.
func ForRead[Q any](query *Q) *Q {
	read := *query
	return &read
}

// WithColumn adds a compiler-resolved SQL identifier once, preserving
// the order of client fields followed by required backend columns.
func WithColumn(columns []string, name string) []string {
	for _, column := range columns {
		if column == name {
			return columns
		}
	}
	return append(columns, name)
}

// SQLColumns extracts leaf field names as snake_case SQL column names.
// Relation fields (with Children) are excluded — they're not DB columns.
// Always includes "id" if not already selected (needed for DataLoader FK resolution).
func SQLColumns(fields []*Field) []string {
	if len(fields) == 0 {
		return nil // nil = SELECT *
	}
	cols := make([]string, 0, len(fields)+1)
	cols = append(cols, "id") // always include id
	for _, f := range fields {
		if f.Children != nil {
			continue
		}
		col := str.ToSnakeCase(f.Name)
		if col == "id" {
			continue // already added
		}
		cols = append(cols, col)
	}
	if len(cols) == 1 { // only "id", no user fields → SELECT *
		return nil
	}
	return cols
}

// SQLColumnsOr returns SQLColumns if $select is provided, otherwise returns fallback.
// Used to exclude @hidden fields when no $select is given.
func SQLColumnsOr(fields []*Field, fallback []string) []string {
	cols := SQLColumns(fields)
	if cols != nil {
		return cols
	}
	return fallback
}

// Parse parses a $select string into a field selection tree.
//
// Grammar:
//
//	selection_list = selection (',' selection)*
//	selection      = IDENT ('{' selection_list '}')?
//	IDENT          = (UnicodeLetter | _) (UnicodeLetter | _ | ASCIIDigit)*
//
// Example: "name,email,posts{title,comments{content}}"
func Parse(input string) ([]*Field, error) {
	p := &parser{input: input}
	fields, err := p.parseList()
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.input) {
		return nil, fmt.Errorf("unexpected character '%c' at position %d", p.input[p.pos], p.pos)
	}
	return fields, nil
}

type parser struct {
	input string
	pos   int
}

// parseList parses: selection (',' selection)*
func (p *parser) parseList() ([]*Field, error) {
	var fields []*Field
	field, err := p.parseField()
	if err != nil {
		return nil, err
	}
	if field == nil {
		return nil, nil
	}
	fields = append(fields, field)
	for p.pos < len(p.input) && p.input[p.pos] == ',' {
		p.pos++
		field, err := p.parseField()
		if err != nil {
			return nil, err
		}
		if field == nil {
			return nil, fmt.Errorf("expected field name after ',' at position %d", p.pos)
		}
		fields = append(fields, field)
	}

	return fields, nil
}

// parseField parses: IDENT ('{' selection_list '}')?
func (p *parser) parseField() (*Field, error) {
	p.skipSpaces()
	name, err := p.readIdent()
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, nil
	}

	f := &Field{Name: name}

	p.skipSpaces()
	if p.pos < len(p.input) && p.input[p.pos] == '{' {
		p.pos++ // skip '{'
		children, err := p.parseList()
		if err != nil {
			return nil, err
		}
		if len(children) == 0 {
			return nil, fmt.Errorf("empty selection block for '%s' at position %d", name, p.pos)
		}
		if p.pos >= len(p.input) || p.input[p.pos] != '}' {
			return nil, fmt.Errorf("expected '}' for '%s' at position %d", name, p.pos)
		}
		p.pos++ // skip '}'
		p.skipSpaces()
		f.Children = children
	}

	return f, nil
}

// readIdent preserves the DSL's Unicode letters and ASCII digits without normalizing names.
func (p *parser) readIdent() (string, error) {
	start := p.pos
	if start >= len(p.input) {
		return "", nil
	}
	first := p.input[start]
	if first >= utf8.RuneSelf {
		return p.readUnicodeIdent(start)
	}
	if !isIdentStart(first) {
		return "", nil
	}
	for offset, c := range []byte(p.input[start+1:]) {
		if isIdentStart(c) || c-'0' <= 9 {
			continue
		}
		p.pos = start + offset + 1
		if c >= utf8.RuneSelf {
			return p.readUnicodeIdent(start)
		}
		return p.input[start:p.pos], nil
	}
	p.pos = len(p.input)
	return p.input[start:], nil
}

func (p *parser) readUnicodeIdent(start int) (string, error) {
	for p.pos < len(p.input) {
		c := p.input[p.pos]
		if c < utf8.RuneSelf {
			if !isIdentStart(c) && !(p.pos > start && c >= '0' && c <= '9') {
				break
			}
			p.pos++
			continue
		}
		r, width := utf8.DecodeRuneInString(p.input[p.pos:])
		if r == utf8.RuneError && width == 1 {
			return "", fmt.Errorf("invalid UTF-8 at position %d", p.pos)
		}
		if !unicode.IsLetter(r) {
			break
		}
		p.pos += width
	}
	return p.input[start:p.pos], nil
}

func (p *parser) skipSpaces() {
	for p.pos < len(p.input) && p.input[p.pos] == ' ' {
		p.pos++
	}
}

func isIdentStart(c byte) bool {
	return (c|0x20)-'a' <= 'z'-'a' || c == '_'
}
