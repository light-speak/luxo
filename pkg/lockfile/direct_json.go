package lockfile

import (
	"errors"
	"slices"
	"strconv"
	"unicode/utf8"
)

var errInvalidLockJSONString = errors.New("invalid UTF-8 in luxo.lock")

type lockJSONWriter struct {
	data        []byte
	invalidUTF8 bool
}

// The caller validates the semantic contract before writing. Match the field
// order and omissions in wire.Catalog and the lock types.
func encodeLockJSON(lf *LockFile) ([]byte, error) {
	w := lockJSONWriter{data: slices.Grow([]byte(nil), lockJSONSizeHint(lf))}
	w.literal("{\n  \"version\": ")
	w.number(int64(lf.Version))
	w.numberKey(1, "next_api_id", lf.NextAPIID)
	w = writeLockOptionalMapKey(w, 1, "retired_params", lf.RetiredParams, writeLockCounter)
	w = writeLockMapKey(w, 1, "models", lf.Models, writeLockObject)
	w = writeLockOptionalMapKey(w, 1, "types", lf.Types, writeLockObject)
	w = writeLockOptionalMapKey(w, 1, "events", lf.Events, writeLockObject)
	w = writeLockOptionalMapKey(w, 1, "enums", lf.Enums, writeLockNames)
	w = writeLockMapKey(w, 1, "apis", lf.APIs, writeLockMethod)
	if w.invalidUTF8 {
		return nil, errInvalidLockJSONString
	}
	return append(w.data, "\n}\n"...), nil
}

// Bound only the initial allocation. Larger locks can grow beyond this.
const maxLockJSONReservation = 16 << 20

type lockJSONReservation int

func (s *lockJSONReservation) add(bytes int, texts ...string) {
	remaining := maxLockJSONReservation - int(*s)
	remaining -= min(remaining, bytes)
	for _, text := range texts {
		remaining -= min(remaining, len(text))
		if remaining == 0 {
			break
		}
		remaining -= min(remaining, lockJSONEscapeSize(text))
	}
	*s = lockJSONReservation(maxLockJSONReservation - remaining)
}

var lockJSONEscapeSizeByByte = func() [256]uint8 {
	var sizes [256]uint8
	for i := range 32 {
		sizes[i] = 5 // Unicode escapes replace one byte with six.
	}
	for i, escape := range lockJSONEscapes {
		if escape != "" {
			sizes[i] = uint8(len(escape))
		}
	}
	return sizes
}()

// For valid text the size is exact. The writer separately rejects invalid
// UTF-8 before any output can be returned.
func lockJSONEscapeSize(text string) int {
	extra := 0
	for i := range len(text) {
		b := text[i]
		extra += int(lockJSONEscapeSizeByByte[b])
		if b == 0xe2 && i+2 < len(text) && text[i+1] == 0x80 && text[i+2]&0xfe == 0xa8 {
			extra += 3 // U+2028 and U+2029 grow from three bytes to six.
		}
	}
	return extra
}

func lockJSONDigits(value int64) int {
	if value < 10 {
		return 1
	}
	digits := 2
	for value >= 100 {
		digits++
		value /= 10
	}
	return digits
}

// Count the same indentation, punctuation and property names the writer
// emits. For each nonempty container the counts include one comma per
// member and compensate for its first member in the closing-line count.
func lockJSONSizeHint(lf *LockFile) int {
	size := lockJSONReservation(67 + lockJSONDigits(int64(lf.Version)) + lockJSONDigits(lf.NextAPIID))
	if len(lf.RetiredParams) != 0 {
		size.add(26)
		for name, counter := range lf.RetiredParams {
			size.add(10+lockJSONDigits(counter), name)
		}
	}
	if len(lf.Enums) != 0 {
		size.add(17)
		for name, members := range lf.Enums {
			size.add(16, name)
			size.addNames(members, 10)
		}
	}
	size.addObjects(lf.Models, 2)
	size.addObjects(lf.Types, 17)
	size.addObjects(lf.Events, 18)
	if len(lf.APIs) != 0 {
		size.add(2)
		for name, m := range lf.APIs {
			size.addMethod(name, m)
		}
	}
	return int(size)
}

func (s *lockJSONReservation) addObjects(objects map[string]*ModelLock, members int) {
	if len(objects) == 0 {
		return
	}
	s.add(members)
	for name, o := range objects {
		s.add(52+lockJSONDigits(o.NextID), name)
		if o.Service != "" {
			s.add(21, o.Service)
		}
		if o.Kind != "" {
			s.add(18, o.Kind)
		}
		s.addFields(o.Fields)
	}
}

func (s *lockJSONReservation) addMethod(name string, m *APILock) {
	s.add(145+lockJSONDigits(int64(m.ID))+lockJSONDigits(m.NextID), name, m.Service, m.Access, m.Mode, m.Result)
	s.addFields(m.Params)
	if len(m.Filters) != 0 {
		s.add(27)
		for field, operators := range m.Filters {
			s.add(24, field)
			s.addNames(operators, 14)
		}
	}
	if len(m.Sorters) != 0 {
		s.add(27)
		s.addNames(m.Sorters, 12)
	}
}

func (s *lockJSONReservation) addFields(fields map[string]Field) {
	if len(fields) == 0 {
		return
	}
	s.add(6)
	for name, f := range fields {
		s.add(64+lockJSONDigits(int64(f.ID)), name, f.Type)
		if f.FieldOptions != nil {
			s.addOptions(f.FieldOptions)
		}
	}
}

func (s *lockJSONReservation) addOptions(opt *FieldOptions) {
	if opt.Missing != (Missing{}) {
		s.add(35)
		if opt.Missing.Default != "" {
			s.add(27, opt.Missing.Default)
		}
		if opt.Missing.Policy != 0 {
			s.add(26, opt.Missing.Policy.String())
		}
	}
	if opt.Source != "" {
		s.add(24, opt.Source)
	}
	if opt.Access != 0 {
		s.add(24, opt.Access.String())
	}
	if opt.Role != 0 {
		s.add(22, opt.Role.String())
	}
}

func (s *lockJSONReservation) addNames(names []string, memberBytes int) {
	for _, name := range names {
		s.add(memberBytes, name)
	}
}

func (w *lockJSONWriter) literal(s string) { w.data = append(w.data, s...) }
func (w *lockJSONWriter) number(n int64)   { w.data = strconv.AppendInt(w.data, n, 10) }

func (w *lockJSONWriter) text(s string) {
	if !w.invalidUTF8 {
		var err error
		w.data, err = appendLockJSONString(w.data, s)
		w.invalidUTF8 = err != nil
	}
}

func (w *lockJSONWriter) line(depth int) {
	const indent = "            "
	w.data = append(w.data, '\n')
	w.literal(indent[:2*depth])
}

func (w *lockJSONWriter) member(depth int, open byte) {
	if w.data[len(w.data)-1] != open {
		w.data = append(w.data, ',')
	}
	w.line(depth)
}

// key is only used for the fixed member names declared by the wire format.
func (w *lockJSONWriter) key(depth int, key string) {
	w.member(depth, '{')
	w.data = append(w.data, '"')
	w.literal(key)
	w.literal("\": ")
}

func (w *lockJSONWriter) textKey(depth int, key, value string) {
	w.key(depth, key)
	w.text(value)
}

func (w *lockJSONWriter) numberKey(depth int, key string, value int64) {
	w.key(depth, key)
	w.number(value)
}

func (w *lockJSONWriter) optionalText(depth int, key, value string) {
	if value != "" {
		w.textKey(depth, key, value)
	}
}

func (w *lockJSONWriter) close(depth int, open, close byte) {
	if w.data[len(w.data)-1] != open {
		w.line(depth)
	}
	w.data = append(w.data, close)
}

// Pass the writer value through map callbacks so its slice header stays on the stack.
func writeLockMapKey[T any](w lockJSONWriter, depth int, key string, values map[string]T, write func(lockJSONWriter, int, T) lockJSONWriter) lockJSONWriter {
	w.key(depth, key)
	return writeLockMap(w, depth, values, write)
}

func writeLockOptionalMapKey[T any](w lockJSONWriter, depth int, key string, values map[string]T, write func(lockJSONWriter, int, T) lockJSONWriter) lockJSONWriter {
	if len(values) != 0 {
		return writeLockMapKey(w, depth, key, values, write)
	}
	return w
}

func writeLockMap[T any](w lockJSONWriter, depth int, values map[string]T, write func(lockJSONWriter, int, T) lockJSONWriter) lockJSONWriter {
	if w.invalidUTF8 {
		return w
	}
	w.data = append(w.data, '{')
	var local [32]string
	names := local[:0]
	if len(values) > cap(names) {
		names = make([]string, 0, len(values))
	}
	for key := range values {
		names = append(names, key)
	}
	slices.Sort(names)
	for _, key := range names {
		w.member(depth+1, '{')
		w.text(key)
		w.literal(": ")
		w = write(w, depth+1, values[key])
		if w.invalidUTF8 {
			return w
		}
	}
	w.close(depth, '{', '}')
	return w
}

func writeLockCounter(w lockJSONWriter, _ int, value int64) lockJSONWriter {
	w.number(value)
	return w
}

func writeLockNames(w lockJSONWriter, depth int, names []string) lockJSONWriter {
	w.data = append(w.data, '[')
	for _, name := range names {
		w.member(depth+1, '[')
		w.text(name)
	}
	w.close(depth, '[', ']')
	return w
}

func writeLockObject(w lockJSONWriter, depth int, o *ModelLock) lockJSONWriter {
	w.data = append(w.data, '{')
	w.optionalText(depth+1, "service", o.Service)
	w.optionalText(depth+1, "kind", o.Kind)
	w.numberKey(depth+1, "next", o.NextID)
	w = writeLockMapKey(w, depth+1, "fields", o.Fields, writeLockField)
	w.close(depth, '{', '}')
	return w
}

func writeLockMethod(w lockJSONWriter, depth int, m *APILock) lockJSONWriter {
	w.data = append(w.data, '{')
	w.numberKey(depth+1, "id", int64(m.ID))
	w.textKey(depth+1, "service", m.Service)
	w.textKey(depth+1, "access", m.Access)
	w.textKey(depth+1, "mode", m.Mode)
	w.numberKey(depth+1, "next", m.NextID)
	w = writeLockMapKey(w, depth+1, "params", m.Params, writeLockField)
	w.textKey(depth+1, "result", m.Result)
	w = writeLockOptionalMapKey(w, depth+1, "filters", m.Filters, writeLockNames)
	if len(m.Sorters) != 0 {
		w.key(depth+1, "sorters")
		w = writeLockNames(w, depth+1, m.Sorters)
	}
	w.close(depth, '{', '}')
	return w
}

func writeLockField(w lockJSONWriter, depth int, f Field) lockJSONWriter {
	w.data = append(w.data, '{')
	w.numberKey(depth+1, "id", int64(f.ID))
	w.textKey(depth+1, "type", f.Type)
	if f.FieldOptions != nil {
		writeLockFieldOptions(&w, depth+1, f.Options())
	}
	w.close(depth, '{', '}')
	return w
}

func writeLockFieldOptions(w *lockJSONWriter, depth int, opt FieldOptions) {
	if opt.Missing != (Missing{}) {
		w.key(depth, "missing")
		w.data = append(w.data, '{')
		w.optionalText(depth+1, "default", opt.Missing.Default)
		if opt.Missing.Policy != 0 {
			w.textKey(depth+1, "policy", opt.Missing.Policy.String())
		}
		w.close(depth, '{', '}')
	}
	w.optionalText(depth, "source", opt.Source)
	if opt.Access != 0 {
		w.textKey(depth, "access", opt.Access.String())
	}
	if opt.Role != 0 {
		w.textKey(depth, "role", opt.Role.String())
	}
}

var lockJSONEscapes = [128]string{
	'"': "\"", '\\': "\\", '\b': "b", '\f': "f", '\n': "n", '\r': "r", '\t': "t",
	'<': "u003c", '>': "u003e", '&': "u0026",
}

func appendLockJSONString(dst []byte, value string) ([]byte, error) {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i, r := range value {
		if r < utf8.RuneSelf {
			escape := lockJSONEscapes[r]
			if escape == "" && r >= ' ' {
				continue
			}
			dst = append(dst, value[start:i]...)
			dst = append(dst, '\\')
			if escape != "" {
				dst = append(dst, escape...)
			} else {
				dst = append(dst, 'u', '0', '0', hex[r>>4], hex[r&15])
			}
			start = i + 1
			continue
		}
		switch r {
		case '\u2028', '\u2029':
			dst = append(dst, value[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', hex[r&15])
			start = i + 3
		case utf8.RuneError:
			if _, width := utf8.DecodeRuneInString(value[i:]); width == 1 {
				return dst, errInvalidLockJSONString
			}
		}
	}
	dst = append(dst, value[start:]...)
	return append(dst, '"'), nil
}
