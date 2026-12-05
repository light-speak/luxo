package luvia

import (
	"bytes"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestPrimaryKeysRequireCompleteParent(t *testing.T) {
	registry, model := primaryKeysTestSchema()
	for _, columnar := range []bool{false, true} {
		t.Run(map[bool]string{false: "row", true: "column"}[columnar], func(t *testing.T) {
			valid := primaryKeysTestMessage(columnar, false)
			cases := map[string][]byte{
				"missing end": valid[:len(valid)-1],
				"trailing":    append(bytes.Clone(valid), 0),
				"bad tail":    append(bytes.Clone(valid[:len(valid)-1]), 2, 0x80),
				"unknown":     append(bytes.Clone(valid[:len(valid)-1]), 99, 0),
				"duplicate":   append(bytes.Clone(valid[:len(valid)-1]), 1, 2, 0),
			}
			for name, data := range cases {
				t.Run(name, func(t *testing.T) {
					if _, ok := primaryKeysTestExtract(data, columnar, model, registry); ok {
						t.Fatal("incomplete or ambiguous parent accepted after finding its key")
					}
				})
			}
			keys, ok := primaryKeysTestExtract(valid, columnar, model, registry)
			if !ok || !bytes.Equal(keys.values, codec.AppendSvarint(nil, 9223372036854775807)) {
				t.Fatal("valid key bytes changed")
			}
		})
	}
}

func TestAppendMergedSelectedWithResolvedRow(t *testing.T) {
	registry, model := primaryKeysTestSchema()
	canonical := primaryKeysTestMessage(false, false)
	child := []byte{0, 1, 14, 0}
	extends := []ExtendColumnResult{{FieldID: 3, Blobs: [][]byte{codec.AppendBytes(nil, child)}}}
	want := []byte{0x77, 0, 2, 0, 3, 4, 0, 1, 14, 0, 0}
	for _, tc := range []struct {
		name   string
		marker []byte
	}{
		{"canonical", []byte{0}},
		{"two bytes", []byte{0x80, 0}},
		{"ten bytes", append(bytes.Repeat([]byte{0x80}, 9), 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := append(bytes.Clone(canonical[:len(canonical)-1]), tc.marker...)
			original := bytes.Clone(primary)
			keys, ok := ExtractPrimaryKeys(primary, model.PrimaryKeyField(), model, registry)
			if !ok {
				t.Fatal("primary row did not yield its key")
			}
			// Preserve the destination prefix and tail field, omit the fetched key,
			// and append the complete child before the final marker.
			got := AppendMergedSelected([]byte{0x77}, primary, extends, keys, false)
			if !bytes.Equal(got, want) || !bytes.Equal(primary, original) {
				t.Fatalf("merged = %x, want %x; source = %x, want %x", got, want, primary, original)
			}
		})
	}
}

func TestAppendMergedSelectedPageBoundaries(t *testing.T) {
	_, model := primaryKeysTestSchema()
	header := []byte{1, 0}
	key := codec.AppendSvarint([]byte{1}, 1<<63-1)
	tail := []byte{2, 0}
	metadata := []byte{0, 2, 20}
	extends := []ExtendColumnResult{{FieldID: 3, Blobs: [][]byte{{2, 0, 0}}}}
	resolved := []byte{3, 2, 0, 0, 0}
	for _, keyLast := range []bool{false, true} {
		fields := [][]byte{key, tail}
		if keyLast {
			fields = [][]byte{tail, key}
		}
		body := bytes.Join(append([][]byte{header}, fields...), nil)
		for _, marker := range [][]byte{{0}, {0x80, 0}, append(bytes.Repeat([]byte{0x80}, 9), 0)} {
			page := bytes.Join([][]byte{body, marker, metadata, {0xaa}}, nil)
			original := bytes.Clone(page)
			data := page[:len(page)-1]
			keys, end, ok := ExtractPrimaryKeyPage(data, model.PrimaryKeyField(), model)
			if !ok || keys.Len() != 1 || end != len(body)+len(marker) {
				t.Fatalf("page extraction failed: keys=%+v end=%d ok=%t", keys, end, ok)
			}
			if got, want := keys.EncodeParam(9), bytes.Join([][]byte{{9, 1}, key[1:], {0}}, nil); !bytes.Equal(got, want) {
				t.Fatalf("key parameter = %x, want %x", got, want)
			}
			for _, includeKey := range []bool{false, true} {
				wantBody := bytes.Join([][]byte{header, tail}, nil)
				if includeKey {
					wantBody = body
				}
				want := bytes.Join([][]byte{{0x77}, wantBody, resolved, metadata}, nil)
				got := AppendMergedSelected([]byte{0x77}, data[:end], extends, keys, includeKey)
				got = append(got, data[end:]...)
				if !bytes.Equal(got, want) || !bytes.Equal(page, original) {
					t.Fatalf("merge keyLast=%t includeKey=%t marker=%x: %x, want %x; source %x", keyLast, includeKey, marker, got, want, page)
				}
			}
			if got, want := keys.fieldEnd-len(keys.values)+cap(keys.values), len(body); got != want {
				t.Fatalf("key values reach byte %d, want verified marker at %d", got, want)
			}
		}
	}
}

func TestConvenienceKeysRequireCompleteParent(t *testing.T) {
	_, model := primaryKeysTestSchema()
	for _, columnar := range []bool{false, true} {
		valid := primaryKeysTestMessage(columnar, false)
		for name, data := range map[string][]byte{
			"missing_end": valid[:len(valid)-1],
			"trailing":    append(bytes.Clone(valid), 0),
			"bad_tail":    append(bytes.Clone(valid[:len(valid)-1]), 2, 0x80),
			"unknown":     append(bytes.Clone(valid[:len(valid)-1]), 99, 0),
			"duplicate":   append(bytes.Clone(valid[:len(valid)-1]), 1, 2, 0),
		} {
			t.Run(map[bool]string{false: "row/", true: "column/"}[columnar]+name, func(t *testing.T) {
				if columnar {
					if ids := ExtractIDColumn(data, 1, model); ids != nil {
						t.Fatal("invalid parent returned IDs", ids)
					}
				} else if id, ok := ExtractID(data, 1, map[int]codec.FieldSkipType{2: codec.SkipVarint}); ok || id != 0 {
					t.Fatal("invalid parent returned ID", id, ok)
				}
			})
		}
	}
}

func TestConvenienceKeyColumnRequiresIntScalar(t *testing.T) {
	data := []byte{1, 0, 1, 0, 0}
	for _, field := range []schema.Field{
		{ID: 1, Name: "key", Type: schema.FieldString},
		{ID: 1, Name: "key", Type: schema.FieldInt, Nullable: true},
		{ID: 1, Name: "key", Type: schema.FieldInt, IsList: true},
	} {
		registry := schema.New()
		if err := registry.RegisterModel(&schema.Model{Name: "Parent", Fields: []schema.Field{field}}); err != nil {
			t.Fatal(err)
		}
		if ids := ExtractIDColumn(data, 1, registry.Models["Parent"]); ids != nil {
			t.Fatal("non-Int scalar column returned integer IDs", field, ids)
		}
	}
	if ids := ExtractIDColumn(data, 1, nil); ids != nil {
		t.Fatal("nil model returned IDs", ids)
	}
}

func TestConvenienceKeysPreserveInt64Boundaries(t *testing.T) {
	_, model := primaryKeysTestSchema()
	for _, value := range []int64{0, -1, 1, -1 << 63, 1<<63 - 1} {
		for _, keyLast := range []bool{false, true} {
			row := []byte{0}
			if keyLast {
				row = append(row, 2, 0)
			}
			row = codec.AppendSvarint(append(row, 1), value)
			if !keyLast {
				row = append(row, 2, 0)
			}
			row = append(row, 0)
			if id, ok := ExtractID(row, 1, map[int]codec.FieldSkipType{2: codec.SkipVarint}); !ok || id != value {
				t.Fatal("valid Int64 changed", value, id, ok)
			}
			if ids := ExtractIDColumn(append([]byte{1}, row...), 1, model); len(ids) != 1 || ids[0] != value {
				t.Fatal("valid Int64 column changed", value, ids)
			}
		}
	}
}

func TestPrimaryKeysReferenceRequiresArenaPayload(t *testing.T) {
	for _, columnar := range []bool{false, true} {
		data := []byte{32, 1, 2, 0}
		if columnar {
			data = append([]byte{1}, data...)
		}
		if _, valid := primaryKeysReference(data, columnar); valid {
			t.Fatal("independent oracle accepted arena larger than remaining payload")
		}
	}
}

func TestPrimaryKeysRejectNullableOrListKey(t *testing.T) {
	for _, key := range []schema.Field{
		{ID: 1, Type: schema.FieldInt, Nullable: true},
		{ID: 1, Type: schema.FieldInt, IsList: true},
	} {
		registry, model := primaryKeysTestSchema()
		if _, ok := ExtractPrimaryKeys(primaryKeysTestMessage(false, false), &key, model, registry); ok {
			t.Fatal("invalid row key cardinality accepted")
		}
		if _, ok := ExtractPrimaryKeyColumn(primaryKeysTestMessage(true, false), &key, model); ok {
			t.Fatal("invalid column key cardinality accepted")
		}
	}
}

func TestPrimaryKeyColumnSkipsNullableCells(t *testing.T) {
	for _, field := range []schema.Field{
		{Type: schema.FieldModel}, {Type: schema.FieldBytes},
		{Type: schema.FieldInt, IsList: true}, {Type: schema.FieldUUID},
	} {
		field.ID, field.Nullable = 2, true
		registry, model := primaryKeysTestSchema()
		model.Fields[1] = field
		registry.RegisterModel(model)
		data := []byte{2, 0, 2, 0, 1}
		if field.Type == schema.FieldUUID {
			data = append(data, make([]byte, 16)...)
		} else {
			data = codec.AppendBytes(data, []byte{0, 0})
		}
		data = codec.AppendSvarint(append(data, 1), 9223372036854775807)
		data = codec.AppendSvarint(data, 9223372036854775806)
		data = append(data, 0)
		keys, ok := ExtractPrimaryKeyColumn(data, model.PrimaryKeyField(), model)
		if !ok || keys.count != 2 {
			t.Fatalf("nullable column before key rejected: %v", field)
		}
		bad := bytes.Clone(data)
		bad[3] = 2
		if _, ok := ExtractPrimaryKeyColumn(bad, model.PrimaryKeyField(), model); ok {
			t.Fatal("invalid nullable marker accepted")
		}
	}
}

func TestPrimaryKeyPageRejectsColumnErrorAfterValidKey(t *testing.T) {
	_, model := primaryKeysTestSchema()
	key := model.PrimaryKeyField()
	prefix := []byte{1, 0, 1, 2, 2} // One row, key 1, followed by column 2.
	metadata := []byte{0, 2, 20}
	valid := append(append(bytes.Clone(prefix), 0, 0), metadata...)
	if keys, end, ok := ExtractPrimaryKeyPage(valid, key, model); !ok || keys.Len() != 1 || end != len(prefix)+2 {
		t.Fatalf("valid page: keys=%v end=%d ok=%t", keys, end, ok)
	}
	bad := append(bytes.Clone(prefix), bytes.Repeat([]byte{0x80}, 10)...)
	bad = append(bad, 0)
	if keys, ok := ExtractPrimaryKeyColumn(bad, key, model); ok || keys.Len() != 0 {
		t.Fatalf("malformed column list: keys=%v ok=%t", keys, ok)
	}
	if keys, end, ok := ExtractPrimaryKeyPage(append(bad, metadata...), key, model); ok || keys.Len() != 0 || end != 0 {
		t.Fatalf("malformed page: keys=%v end=%d ok=%t", keys, end, ok)
	}
}

func TestPrimaryKeyPageEmptyKeyColumn(t *testing.T) {
	_, model := primaryKeysTestSchema()
	key := model.PrimaryKeyField()
	marker := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0}
	metadata := []byte{0, 2, 20}
	for _, tc := range []struct {
		name    string
		columns []byte
		hasKey  bool
	}{
		{name: "absent", columns: []byte{0, 0}},
		{name: "absent with tail column", columns: []byte{0, 0, 2}},
		{name: "present", columns: []byte{0, 0, 1}, hasKey: true},
		{name: "present with tail column", columns: []byte{0, 0, 1, 2}, hasKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodyEnd := len(tc.columns)
			page := append(append(tc.columns, marker...), metadata...)
			keys, end, ok := ExtractPrimaryKeyPage(page, key, model)
			if !ok || end != bodyEnd+len(marker) || keys.Len() != 0 || len(keys.values) != 0 {
				t.Fatalf("empty page: keys=%+v end=%d ok=%t", keys, end, ok)
			}
			if tc.hasKey {
				if keys.fieldStart != 2 || keys.fieldEnd != 3 || keys.values == nil || keys.bodyEnd() != bodyEnd {
					t.Fatalf("key column did not retain its span and bounded empty values: %+v", keys)
				}
			} else if keys.fieldStart != 0 || keys.fieldEnd != 0 || keys.values != nil {
				t.Fatalf("absent key column got a span or backing buffer: %+v", keys)
			}
			if got := keys.EncodeParam(9); !bytes.Equal(got, []byte{9, 0, 0}) {
				t.Fatalf("empty list parameter = %x", got)
			}
			for _, includeKey := range []bool{false, true} {
				got := AppendMergedSelected([]byte{0x77}, page[:end], nil, keys, includeKey)
				got = append(got, page[end:]...)
				if want := append([]byte{0x77}, page...); !bytes.Equal(got, want) {
					t.Fatalf("empty page changed: %x, want %x", got, want)
				}
			}
		})
	}
	duplicate := append(append([]byte{0, 0, 1, 1}, marker...), metadata...)
	if keys, end, ok := ExtractPrimaryKeyPage(duplicate, key, model); ok || end != 0 || keys.values != nil {
		t.Fatalf("duplicate empty key columns: keys=%+v end=%d ok=%t", keys, end, ok)
	}
}

func primaryKeysTestSchema() (*schema.Schema, *schema.Model) {
	registry := schema.New()
	model := &schema.Model{Name: "Parent", Fields: []schema.Field{
		{ID: 1, Name: "key", Type: schema.FieldInt, PrimaryKey: true},
		{ID: 2, Name: "tail", Type: schema.FieldInt},
	}}
	registry.RegisterModel(model)
	return registry, model
}

func primaryKeysTestMessage(columnar, keyLast bool) []byte {
	var result []byte
	if columnar {
		result = append(result, 1)
	}
	result = append(result, 0)
	if keyLast {
		result = codec.AppendSvarint(append(result, 2), 0)
	}
	result = codec.AppendSvarint(append(result, 1), 9223372036854775807)
	if !keyLast {
		result = codec.AppendSvarint(append(result, 2), 0)
	}
	return append(result, 0)
}

func primaryKeysTestExtract(data []byte, columnar bool, model *schema.Model, registry *schema.Schema) (BinaryKeys, bool) {
	if columnar {
		return ExtractPrimaryKeyColumn(data, model.PrimaryKeyField(), model)
	}
	return ExtractPrimaryKeys(data, model.PrimaryKeyField(), model, registry)
}
