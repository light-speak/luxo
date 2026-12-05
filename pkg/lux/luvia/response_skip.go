package luvia

import (
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// Match the existing selection depth limit; cyclic schemas must not permit
// unbounded recursion while examining untrusted response frames.
const maxKeyResponseDepth = 32

func skipResponseField(dec *codec.Decoder, field *schema.Field, registry *schema.Schema, columnar bool, depth int) bool {
	if field.Relation {
		return skipNestedRowField(dec, field, registry, depth+1)
	}
	if field.IsList {
		if field.Nullable && !dec.ReadBool() {
			return dec.Err() == nil
		}
		if columnar {
			body := dec.ReadBytes()
			if dec.Err() != nil {
				return false
			}
			child := codec.NewDecoder(body)
			return skipScalarResponseList(child, field) && child.Finish() == nil
		}
		return skipScalarResponseList(dec, field)
	}
	if field.Type == schema.FieldInt && !field.Nullable {
		dec.SkipVarint()
	} else if field.Type == schema.FieldBool {
		if !field.Nullable || dec.ReadBool() {
			dec.ReadBool()
		}
	} else {
		dec.SkipValue(schemaFieldToSkipType(field))
	}
	return dec.Err() == nil
}

func skipScalarResponseList(dec *codec.Decoder, field *schema.Field) bool {
	element := *field
	element.Nullable, element.IsList = false, false
	if field.Type == schema.FieldBool {
		count := dec.ReadArrayLength()
		for range count {
			dec.ReadBool()
			if dec.Err() != nil {
				return false
			}
		}
	} else {
		dec.SkipArray(schemaFieldToSkipType(&element))
	}
	return dec.Err() == nil
}

func skipNestedRowField(dec *codec.Decoder, field *schema.Field, registry *schema.Schema, depth int) bool {
	if depth >= maxKeyResponseDepth {
		return false
	}
	fields, ok := nestedResponseFields(registry, field.TypeName)
	if !ok {
		return false
	}
	if field.Nullable && !dec.ReadBool() {
		return dec.Err() == nil
	}
	body := dec.ReadBytes()
	if dec.Err() != nil {
		return false
	}
	return skipModelResponse(body, fields, registry, field.IsList, depth)
}

func nestedResponseFields(registry *schema.Schema, name string) ([]schema.Field, bool) {
	if model := registry.Models[name]; model != nil {
		return model.Fields, true
	}
	if declaration := registry.Types[name]; declaration != nil {
		// A read-only field view avoids AsModel's per-request maps and copies.
		return declaration.Fields, true
	}
	return nil, false
}

func skipModelResponse(body []byte, fields []schema.Field, registry *schema.Schema, columnar bool, depth int) bool {
	if columnar {
		return skipColumnarResponse(body, fields, registry, depth)
	}
	dec := codec.NewDecoder(body)
	dec.ReadArenaSize()
	for dec.NextField() {
		field := responseFieldByID(fields, dec.FieldID())
		if field == nil {
			return false
		}
		if !skipResponseField(dec, field, registry, false, depth) {
			return false
		}
	}
	return dec.Finish() == nil
}

// Primitive columns use the codec's allocation-free bulk checks. Only nested
// values need recursive schema traversal; their outer bounds are checked first.
func skipColumnarResponse(body []byte, fields []schema.Field, registry *schema.Schema, depth int) bool {
	reader := codec.NewColumnarReader(body)
	if reader.Err() != nil {
		return false
	}
	for {
		columnStart := reader.Offset()
		if !reader.NextColumn() {
			end, size := codec.ReadVarint(body, columnStart)
			return reader.Err() == nil && size > 0 && end == 0 && columnStart+size == len(body)
		}
		field := responseFieldByID(fields, reader.FieldID())
		if field == nil {
			return false
		}
		start := reader.Offset()
		skipColumnarColumn(reader, field)
		if reader.Err() != nil {
			return false
		}
		if field.Relation || field.IsList {
			values := codec.NewDecoder(body[start:reader.Offset()])
			for range reader.Count() {
				if !skipResponseField(values, field, registry, true, depth) {
					return false
				}
			}
			// Both traversals consume the same presence/length framing for
			// exactly Count records; each nested body is checked independently.
		}
	}
}

func extractPrimaryKeyColumn(data []byte, keyField *schema.Field, model *schema.Model, page bool) (BinaryKeys, int, bool) {
	if len(data) == 0 || keyField == nil || model == nil || !isFederationKeyType(keyField.Type) || keyField.Nullable || keyField.IsList {
		return BinaryKeys{}, 0, false
	}
	r := codec.NewColumnarReader(data)
	count := r.Count()
	if r.Err() != nil || (!page && count == 0) {
		return BinaryKeys{}, 0, false
	}
	keyID := keyField.ID
	var keyFieldStart, keyValueStart, keyFieldEnd int
	for {
		columnStart := r.Offset()
		// A value error also stops NextColumn. Check it before using offsets.
		if !r.NextColumn() {
			end := r.Offset()
			if r.Err() != nil || (!page && end != len(data)) {
				return BinaryKeys{}, 0, false
			}
			if keyFieldEnd == 0 {
				if count != 0 {
					return BinaryKeys{}, 0, false
				}
				return BinaryKeys{}, end, true
			}
			return BinaryKeys{
				count:      count,
				values:     data[keyValueStart:keyFieldEnd:columnStart],
				fieldStart: keyFieldStart,
				fieldEnd:   keyFieldEnd,
			}, end, true
		}
		field := model.FieldByID(r.FieldID())
		if field == nil {
			return BinaryKeys{}, 0, false
		}
		start := r.Offset()
		skipColumnarColumn(r, field)
		if field.ID == keyID {
			// The field header advances the offset even when the column has no rows.
			if keyFieldEnd != 0 {
				return BinaryKeys{}, 0, false
			}
			keyFieldStart, keyValueStart, keyFieldEnd = columnStart, start, r.Offset()
		}
	}
}

// skipColumnarColumn advances past all values in a column without allocating.
func skipColumnarColumn(r *codec.ColumnarReader, f *schema.Field) {
	if f.IsList {
		if f.Nullable {
			r.SkipColumnBytesPtr()
		} else {
			r.SkipColumnBytes()
		}
		return
	}
	switch f.Type {
	case schema.FieldDateTime:
		if f.Nullable {
			r.SkipColumnDateTimePtr()
		} else {
			r.SkipColumnDateTime()
		}
	case schema.FieldInt, schema.FieldDuration:
		if f.Nullable {
			r.SkipColumnIntPtr()
		} else if r.Count() < 8 {
			r.SkipColumnInt()
		} else {
			r.SkipColumnIntBatched()
		}
	case schema.FieldFloat:
		if f.Nullable {
			r.SkipColumnFloatPtr()
		} else {
			r.SkipColumnFloat()
		}
	case schema.FieldString, schema.FieldEnum, schema.FieldDecimal:
		if f.Nullable {
			r.SkipColumnStringPtr()
		} else {
			r.SkipColumnString()
		}
	case schema.FieldBool:
		if f.Nullable {
			r.SkipColumnBoolPtr()
		} else {
			r.SkipColumnBool()
		}
	case schema.FieldUUID:
		if f.Nullable {
			r.SkipColumnUUIDPtr()
		} else {
			r.SkipColumnUUID()
		}
	default:
		if f.Nullable {
			r.SkipColumnBytesPtr()
		} else {
			r.SkipColumnBytes()
		}
	}
}

func responseFieldByID(fields []schema.Field, id int) *schema.Field {
	for i := range fields {
		if fields[i].ID == id {
			return &fields[i]
		}
	}
	return nil
}
