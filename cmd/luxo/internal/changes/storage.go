package changes

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/pkg/token"
)

type storageColumn struct{ module, model, field string }

type annotations map[string]map[int]struct{}

func (r *Report) compareStorage(before, after snapshot, refs []string, baseSource, targetSource *snapshotSource) map[string]bool {
	if before.revision.Digest != "" && before.revision.Digest == after.revision.Digest {
		return nil
	}
	if !snapshotSourcesChanged(before, after) || (!mayDeclareEncryption(before) && !mayDeclareEncryption(after)) {
		return nil
	}
	old, next := baseSource.verify(before), targetSource.verify(after)
	if old == nil || next == nil {
		var unverified []string
		if old == nil {
			unverified = append(unverified, refs[0])
		}
		if next == nil {
			unverified = append(unverified, refs[1])
		}
		r.Unknowns = append(r.Unknowns, Unknown{"storage-source-unverified", "两版存储声明无法由各自源码和锁共同核实。", unverified})
		return nil
	}
	change := Change{ID: "field-storage", Area: "字段存储", Impact: "目标存储编码变化",
		Summary: "已有 String 列的 @encrypt 声明发生变化。声明仅说明目标存储格式。",
		Action:  "暂停写入并备份。上线前离线转换仍采用旧格式的值，核验数据后再恢复写入。"}
	baseAnnotations, targetAnnotations := make(annotations), make(annotations)
	oldFields := indexedStorage(old.StoredStrings())
	newFields := indexedStorage(next.StoredStrings())
	for _, name := range slices.SortedFunc(maps.Keys(oldFields), compareStorageColumn) {
		previous := oldFields[name]
		current, found := newFields[name]
		if !found || (previous.Encrypt.Line > 0) == (current.Encrypt.Line > 0) {
			continue
		}
		baseAnnotations.add(previous.Encrypt)
		targetAnnotations.add(current.Encrypt)
		r.addStorageDetail(&change, previous, current, after.sources)
	}
	if len(change.Details) == 0 {
		return nil
	}
	r.Changes = append(r.Changes, change)
	return storageOnlyFiles(before.sources, after.sources, baseAnnotations, targetAnnotations)
}

func mayDeclareEncryption(value snapshot) bool {
	for _, content := range value.sources {
		// Allow lexer whitespace between @ and the name. Only the checked AST
		// can establish that this is a directive rather than text in a literal.
		if strings.Contains(content, "encrypt") && strings.ContainsRune(content, '@') {
			return true
		}
	}
	return false
}

func indexedStorage(fields []compilerdiag.StoredString) map[storageColumn]compilerdiag.StoredString {
	result := make(map[storageColumn]compilerdiag.StoredString, len(fields))
	for _, field := range fields {
		result[storageColumn{field.Module, field.Model, field.Field}] = field
	}
	return result
}

func compareStorageColumn(a, b storageColumn) int {
	return cmp.Or(cmp.Compare(a.model, b.model), cmp.Compare(a.field, b.field), cmp.Compare(a.module, b.module))
}

func (r *Report) addStorageDetail(change *Change, before, after compilerdiag.StoredString, sources map[string]string) {
	old, next := "未声明 @encrypt", "声明 @encrypt"
	if before.Encrypt.Line > 0 {
		old, next = next, old
	}
	pos := after.Declaration
	span := compilerdiag.Span(sources[pos.File], pos, len(after.Field))
	change.Details = append(change.Details, Detail{
		Subject: safeName(after.Model) + "." + safeName(after.Field), Before: old, After: next,
		Code: "storage.encryption_changed", Path: pos.File, Line: pos.Line, Range: &span,
	})
	for _, ref := range []string{
		r.record("baseline", "source_location", before.Declaration.File, "基线声明", before.Declaration.Line),
		r.record("target", "source_location", pos.File, "候选声明", pos.Line),
	} {
		if !slices.Contains(change.Evidence, ref) {
			change.Evidence = append(change.Evidence, ref)
		}
	}
}

func (a annotations) add(pos token.Position) {
	if pos.Line == 0 {
		return
	}
	if a[pos.File] == nil {
		a[pos.File] = make(map[int]struct{})
	}
	a[pos.File][pos.Offset] = struct{}{}
}

func storageOnlyFiles(before, after map[string]string, old, next annotations) map[string]bool {
	result := make(map[string]bool)
	for _, path := range sortedUnion(old, next) {
		first, hasFirst := before[path]
		second, hasSecond := after[path]
		if hasFirst && hasSecond && omitEncryption(first, old[path]) == omitEncryption(second, next[path]) {
			result[path] = true
		}
	}
	return result
}

func omitEncryption(source string, offsets map[int]struct{}) string {
	if len(offsets) == 0 {
		return source
	}
	var output strings.Builder
	output.Grow(len(source))
	previous := 0
	for _, offset := range slices.Sorted(maps.Keys(offsets)) {
		start, end, valid := encryptionSpan(source, offset)
		if !valid || start < previous {
			return source
		}
		output.WriteString(source[previous:start])
		previous = end
	}
	output.WriteString(source[previous:])
	return output.String()
}

// Identical surrounding bytes prove that the directive edit already accounts
// for the file change. Comments, expressions and unrelated formatting stay visible.
func encryptionSpan(source string, offset int) (int, int, bool) {
	if offset < 0 || offset >= len(source) || source[offset] != '@' {
		return 0, 0, false
	}
	suffix := strings.TrimLeft(source[offset+1:], " \t")
	rest, found := strings.CutPrefix(suffix, "encrypt")
	if !found {
		return 0, 0, false
	}
	if following, emptyArgs := strings.CutPrefix(rest, "()"); emptyArgs {
		rest = following
	}
	start, end := offset, len(source)-len(rest)
	line := strings.LastIndexByte(source[:start], '\n') + 1
	if strings.Trim(source[line:start], " \t") == "" {
		if following, standalone := strings.CutPrefix(strings.TrimLeft(rest, " \t\r"), "\n"); standalone {
			return line, len(source) - len(following), true
		}
	}
	if start > 0 && (source[start-1] == ' ' || source[start-1] == '\t') {
		start--
	}
	return start, end, true
}
