package luvia

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func validGroupReference(raw []byte, n int, step ExtendStep, s *schema.Schema) ([][]byte, bool) {
	values := ParseGroupedResponse(raw, step.Nullable)
	return values, values != nil && len(values) == n && ValidateResolvedFields(values, step, s)
}

func checkGroupView(t *testing.T, raw []byte, n int, step ExtendStep, s *schema.Schema) {
	t.Helper()
	want, accepted := validGroupReference(raw, n, step, s)
	copyOf := bytes.Clone(raw)
	direct, ok := ReadResolvedColumn(raw, n, step, s)
	if ok != accepted || !bytes.Equal(copyOf, raw) {
		t.Fatalf("accepted=%v, want %v or source mutated: %x", ok, accepted, raw)
	}
	if !ok {
		if direct != nil {
			t.Fatal("published partial output")
		}
		return
	}
	if !bytes.Equal(direct, bytes.Join(want, nil)) || cap(direct) != len(direct) {
		t.Fatal("bad column slice")
	}
	if n > 0 && &direct[0] != &raw[len(raw)-len(direct)] {
		t.Fatal("materialized column")
	}
}

func TestResolvedColumnView(t *testing.T) {
	for _, fixture := range []resolvedValidationCase{{"object", 1, 3, false}, {"list", 3, 2, true}, {"empty", 0, 1, true}} {
		values, step, s := resolvedValidationFixture(t, fixture)
		for _, nullable := range []bool{false, true} {
			step.Nullable = nullable
			payload := groupViewMessage(3, values[0], nullable)
			checkGroupView(t, []byte{0}, 0, step, s)
			checkGroupView(t, payload, 3, step, s)
			checkGroupView(t, payload, 2, step, s)
			checkGroupView(t, payload, -1, step, s)
			checkGroupView(t, payload, 3, step, nil)
			bad := step
			bad.ModelName = "Missing"
			checkGroupView(t, payload, 3, bad, s)
			for i := range payload {
				checkGroupView(t, payload[:i], 3, step, s)
				for _, change := range []byte{0, 1, 2, 0x80, 0xff} {
					trial := bytes.Clone(payload)
					trial[i] = change
					checkGroupView(t, trial, 3, step, s)
				}
			}
			checkGroupView(t, append(bytes.Clone(payload), 0), 3, step, s)
			checkGroupView(t, codec.AppendVarint(nil, codec.MaxArrayElements+1), codec.MaxArrayElements+1, step, s)
		}
	}
}

func groupViewMessage(n int, item []byte, nullable bool) []byte {
	group := codec.AppendVarint(nil, uint64(n))
	for i := range n {
		if nullable {
			keep := i%3 != 1
			group = codec.AppendBool(group, keep)
			if !keep {
				continue
			}
		}
		group = append(group, item...)
	}
	return group
}

type groupPair struct {
	primary  []byte
	keys     BinaryKeys
	response []byte
	step     ExtendStep
	registry *schema.Schema
}

func newGroupPair(tb testing.TB, n, width int, nullable bool) groupPair {
	tb.Helper()
	_, m := primaryKeysTestSchema()
	rows := make([]int64, n)
	for i := range rows {
		rows[i] = 1_000_000 + int64(i)
	}
	var w codec.ColumnarWriter
	w.SetCount(n)
	w.WriteColumnInt(1, rows)
	w.WriteColumnInt(2, rows)
	p, err := w.Bytes()
	if err != nil {
		tb.Fatal(err)
	}
	keys, ok := ExtractPrimaryKeyColumn(p, m.PrimaryKeyField(), m)
	if !ok || keys.Len() != n {
		tb.Fatal("missing key column")
	}
	records, step, s := resolvedValidationFixture(tb, resolvedValidationCase{"item", 1, width, false})
	step.FieldID, step.Nullable = 3, nullable
	return groupPair{p, keys, groupViewMessage(n, records[0], nullable), step, s}
}

func (c groupPair) indexed(dst []byte, visible bool) []byte {
	blobs, ok := validGroupReference(c.response, c.keys.Len(), c.step, c.registry)
	if !ok {
		return nil
	}
	return AppendMergedSelected(dst, c.primary, []ExtendColumnResult{{FieldID: c.step.FieldID, Blobs: blobs}}, c.keys, visible)
}

func (c groupPair) contiguous(dst []byte, visible bool) []byte {
	column, ok := ReadResolvedColumn(c.response, c.keys.Len(), c.step, c.registry)
	if !ok {
		return nil
	}
	frame := append(dst, c.primary...)
	return MergeResolved(frame, len(dst), len(frame), []ExtendResult{{FieldID: c.step.FieldID, Data: column}}, c.keys, visible)
}

func TestMergeResolvedSelected(t *testing.T) {
	for _, n := range []int{1, 100, 127, 128, 4096} {
		for _, nullable := range []bool{false, true} {
			pair := newGroupPair(t, n, 2, nullable)
			for _, id := range []int{3, 128, 100000} {
				pair.step.FieldID = id
				for _, visible := range []bool{false, true} {
					want := pair.indexed([]byte{0x73}, visible)
					dst := make([]byte, 1, len(want))
					dst[0] = 0x73
					var out []byte
					allocs := testing.AllocsPerRun(5, func() { out = pair.contiguous(dst, visible) })
					if len(want) < 2 || !bytes.Equal(want, out) || allocs != 0 {
						t.Fatalf("%d %d: wire equal=%v allocations=%v", n, id, bytes.Equal(want, out), allocs)
					}
				}
			}
		}
	}
}

func TestMergeResolvedMarker(t *testing.T) {
	s, m := primaryKeysTestSchema()
	for _, multi := range []bool{false, true} {
		for _, last := range []bool{false, true} {
			raw := primaryKeysTestMessage(multi, last)
			p := append(bytes.Clone(raw[:len(raw)-1]), 0x80, 0)
			keys, ok := primaryKeysTestExtract(p, multi, m, s)
			if !ok {
				t.Fatal("key lookup")
			}
			for _, v := range []bool{false, true} {
				for count := 0; count <= 3; count++ {
					var old []ExtendColumnResult
					var parts []ExtendResult
					for i := range count {
						value := []byte{2, 0, 0}
						if i == 1 {
							value = nil
						}
						ext := ExtendColumnResult{FieldID: 3 + i}
						if len(value) > 0 {
							ext.Blobs = [][]byte{value}
						}
						old = append(old, ext)
						parts = append(parts, ExtendResult{FieldID: 3 + i, Data: value})
					}
					want := AppendMergedSelected([]byte{1}, p, old, keys, v)
					frame := append([]byte{1}, p...)
					got := MergeResolved(frame, 1, len(frame), parts, keys, v)
					if !bytes.Equal(want, got) {
						t.Fatalf("expected %x, got %x", want, got)
					}
				}
			}
		}
	}
	if got := MergeResolved([]byte{9, 0, 0}, 1, 3, nil, BinaryKeys{}, true); !bytes.Equal(got, []byte{9, 0, 0}) {
		t.Errorf("empty keys changed message: %x", got)
	}
}

func TestMergeResolvedOwnedPage(t *testing.T) {
	_, model := primaryKeysTestSchema()
	prefix := []byte{0x77, 1}
	trailer := append(bytes.Repeat([]byte{0x80}, 9), 0)
	trailer = codec.AppendSvarint(trailer, 1<<63-1)
	trailer = codec.AppendSvarint(trailer, -1<<63)
	blob := []byte{2, 0, 0}
	columns := []ExtendResult{{3, blob}, {4, nil}, {128, blob}}
	indexed := []ExtendColumnResult{{3, [][]byte{blob}}, {128, [][]byte{blob}}}
	for _, keyLast := range []bool{false, true} {
		canonical := primaryKeysTestMessage(true, keyLast)
		primary := append(bytes.Clone(canonical[:len(canonical)-1]), 0x80, 0)
		page := append(bytes.Clone(primary), trailer...)
		input := append(bytes.Clone(prefix), page...)
		for _, visible := range []bool{false, true} {
			want := append(AppendMergedSelected(bytes.Clone(prefix), primary, indexed,
				extractMergePageKeys(t, page, model), visible), trailer...)
			for _, capacity := range []int{len(input), max(len(input), len(want))} {
				frame := make([]byte, len(input), capacity)
				copy(frame, input)
				keys := extractMergePageKeys(t, frame[len(prefix):], model)
				got := MergeResolved(frame, len(prefix), len(prefix)+len(primary), columns, keys, visible)
				if !bytes.Equal(got, want) {
					t.Fatalf("key last=%v visible=%v: got %x, want %x", keyLast, visible, got, want)
				}
				if cap(frame) >= len(want) && &got[0] != &frame[0] {
					t.Fatal("merge replaced the frame with room to extend it")
				}
			}
		}
	}
}

func extractMergePageKeys(t *testing.T, page []byte, model *schema.Model) BinaryKeys {
	t.Helper()
	keys, _, ok := ExtractPrimaryKeyPage(page, model.PrimaryKeyField(), model)
	if !ok {
		t.Fatalf("invalid page: %x", page)
	}
	return keys
}

func TestMergeResolvedField(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		rows, fieldID        int
		showKey, paddedCount bool
		page, grow           bool
	}{
		{name: "short row", rows: 1, fieldID: 3},
		{name: "last one byte count", rows: 127, fieldID: 127, showKey: true},
		{name: "two byte count and ID", rows: 128, fieldID: 128, showKey: true},
		{name: "three byte count", rows: 16384, fieldID: 3, page: true, showKey: true},
		{name: "longer count", rows: 128, fieldID: 3, page: true},
		{name: "longer ID", rows: 1, fieldID: 16384, showKey: true},
		{name: "non-minimal count", rows: 128, fieldID: 3, paddedCount: true, page: true, grow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := newGroupPair(t, tc.rows, 2, false)
			pair.step.FieldID = tc.fieldID
			if tc.paddedCount {
				_, n := codec.ReadVarint(pair.response, 0)
				count := append(bytes.Clone(pair.response[:n]), 0)
				count[n-1] |= 0x80
				pair.response = append(count, pair.response[n:]...)
			}
			if !tc.page && tc.rows == 1 {
				registry, model := primaryKeysTestSchema()
				pair.primary = primaryKeysTestMessage(false, false)
				pair.keys, _ = ExtractPrimaryKeys(pair.primary, model.PrimaryKeyField(), model, registry)
			}
			var trailer []byte
			if tc.page {
				trailer = []byte{0x80, 0, 6, 20}
			}
			checkMergeResolvedField(t, pair, trailer, tc.showKey, tc.paddedCount, tc.grow)
		})
	}
}

func checkMergeResolvedField(t *testing.T, pair groupPair, trailer []byte, showKey, paddedCount, grow bool) {
	t.Helper()
	prefix := []byte{0xf1, 0xf2, 1}
	want := append(pair.indexed(bytes.Clone(prefix), showKey), trailer...)
	end := len(prefix) + len(pair.primary)
	size := end + len(trailer)
	capacity := size
	if !grow {
		capacity += len(pair.response) + 32
	}
	frame := append(make([]byte, 0, capacity), prefix...)
	frame = append(append(frame, pair.primary...), trailer...)
	var received *byte
	var columnLen int
	got, err := MergeResolvedField(frame, len(prefix), end, pair.keys, showKey, pair.step.FieldID,
		func(dst []byte) ([]byte, []byte, error) {
			reply := append(dst, pair.response...)
			data, ok := ReadResolvedColumn(reply[len(dst):], pair.keys.Len(), pair.step, pair.registry)
			if !ok {
				t.Fatal("invalid grouped response")
			}
			received, columnLen = &data[0], len(data)
			return reply, data, nil
		})
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("response = %x, want %x, error %v", got, want, err)
	}
	if !paddedCount && received != &got[len(got)-len(trailer)-1-columnLen] {
		t.Fatal("moved a canonically framed column with spare capacity")
	}
}

func TestMergeResolvedFieldFailedAppendKeepsPrefix(t *testing.T) {
	pair := newGroupPair(t, 128, 2, false)
	prefix := []byte{0xa5, 1}
	frame := append(make([]byte, 0, 4096), prefix...)
	frame = append(frame, pair.primary...)
	failure := errors.New("resolver failed")
	result, err := MergeResolvedField(frame, len(prefix), len(frame), pair.keys, false, 3,
		func(dst []byte) ([]byte, []byte, error) {
			_ = append(dst, 0xff, 0xee)
			return nil, nil, failure
		})
	if result != nil || err != failure || !bytes.Equal(frame[:len(prefix)], prefix) {
		t.Fatalf("partial result or changed prefix on failure: %x, %x, %v", result, frame[:len(prefix)], err)
	}
}

func variedGroup(nullable bool, ids ...int64) []byte {
	response := codec.AppendVarint(nil, uint64(len(ids)))
	for i, id := range ids {
		if nullable {
			response = codec.AppendBool(response, i != 1)
			if i == 1 {
				continue
			}
		}
		body := codec.AppendSvarint([]byte{0, 1}, id)
		response = codec.AppendBytes(response, append(body, 0))
	}
	return response
}

func TestResolvedColumnsKeepRowAndFieldOrder(t *testing.T) {
	c := newGroupPair(t, 3, 1, false)
	left := variedGroup(false, 1<<60, -2, 999)
	right := variedGroup(true, -33, 0, 1<<52)
	var indexed []ExtendColumnResult
	var columns []ExtendResult
	for _, group := range []struct {
		id       int
		nullable bool
		body     []byte
	}{{16384, false, left}, {7, true, right}, {3, false, left}} {
		c.step.FieldID, c.step.Nullable = group.id, group.nullable
		data, ok := ReadResolvedColumn(group.body, 3, c.step, c.registry)
		if !ok || !bytes.Equal(data, group.body[1:]) {
			t.Fatal("invalid field bytes")
		}
		// Keep the outer lengths intact while damaging the last child's end marker.
		damaged := bytes.Clone(group.body)
		damaged[len(damaged)-1] = 1
		if partial, accepted := ReadResolvedColumn(damaged, 3, c.step, c.registry); accepted || partial != nil {
			t.Fatal("exposed a partial column")
		}
		indexed = append(indexed, ExtendColumnResult{FieldID: group.id, Blobs: ParseGroupedResponse(group.body, group.nullable)})
		columns = append(columns, ExtendResult{FieldID: group.id, Data: data})
	}
	for _, visible := range []bool{true, false} {
		frame := append([]byte{4}, c.primary...)
		got := MergeResolved(frame, 1, len(frame), columns, c.keys, visible)
		want := AppendMergedSelected([]byte{4}, c.primary, indexed, c.keys, visible)
		if !bytes.Equal(got, want) {
			t.Fatalf("reordered result %x, want %x", got, want)
		}
	}
}

func BenchmarkResolvedPipeline(b *testing.B) { benchmarkGroupPipeline(b, false) }
func BenchmarkIndexedPipeline(b *testing.B)  { benchmarkGroupPipeline(b, true) }

func benchmarkGroupPipeline(b *testing.B, indexed bool) {
	for _, tc := range []struct {
		n, f     int
		nullable bool
	}{{1, 2, false}, {100, 2, false}, {100, 2, true}, {100, 16, false}, {4096, 2, false}} {
		c := newGroupPair(b, tc.n, tc.f, tc.nullable)
		for _, visible := range []bool{false, true} {
			b.Run(fmt.Sprintf("rows=%d/width=%d/null=%t/key=%t", tc.n, tc.f, tc.nullable, visible), func(b *testing.B) {
				want := c.indexed(nil, visible)
				dst := make([]byte, 0, len(want))
				var out []byte
				b.ReportAllocs()
				if indexed {
					for b.Loop() {
						out = c.indexed(dst, visible)
					}
				} else {
					for b.Loop() {
						out = c.contiguous(dst, visible)
					}
				}
				if len(want) == 0 || !bytes.Equal(out, want) {
					b.Fatal("different response")
				}
			})
		}
	}
}
