package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestWideParameterRange(t *testing.T) {
	for _, count := range []int{17, 32, 65, 256} {
		for _, first := range []int{1, 37, codec.MaxParameterID - count + 1} {
			meta := wideParameters(count, first, 1)
			for range 2 {
				lookup := newBinaryParamLookup(meta)
				if lookup.base != first {
					t.Fatalf("contiguous IDs %d..%d have no direct range", first, first+count-1)
				}
				for i, field := range meta {
					if got := lookup.find(field.FieldID); got != i {
						t.Fatalf("ID %d resolved to slot %d, want %d", field.FieldID, got, i)
					}
				}
				for _, id := range []int{-1, 0, first - 1, first + count, codec.FiltersFieldID, codec.SortersFieldID} {
					if lookup.find(id) != -1 {
						t.Fatalf("ID %d outside %d..%d matched", id, first, first+count-1)
					}
				}
				slices.Reverse(meta)
			}
		}
	}
}

func TestWideParameterGap(t *testing.T) {
	meta := wideParameters(65, 100, 1)
	meta[31].FieldID = codec.MaxParameterID
	lookup := newBinaryParamLookup(meta)
	if lookup.base != 0 || lookup.find(131) != -1 || lookup.find(165) != -1 {
		t.Fatal("sparse IDs treated as a contiguous range")
	}
	for i, field := range meta {
		if got := lookup.find(field.FieldID); got != i {
			t.Fatalf("ID %d resolved to slot %d, want %d", field.FieldID, got, i)
		}
	}
}

func TestWideParameterReordering(t *testing.T) {
	for _, stride := range []int{1, 1009} {
		for _, at := range []int{0, 7, 15} {
			params := wideParameters(17, 41, stride)
			params[at], params[at+1] = params[at+1], params[at]
			plan := newBinaryParamLookup(params)
			for index, param := range params {
				if plan.find(param.FieldID) != index {
					t.Fatalf("wrong slot for parameter %d after swapping at %d", index, at)
				}
			}
		}
	}
}

func TestWideParametersUseDeclaredSlots(t *testing.T) {
	for _, stride := range []int{1, 29} {
		meta := wideParameters(65, 127, stride)
		registry, body := wideRequest(t, meta)
		var req Request
		if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
		for i, param := range meta {
			if value, err := req.ParamInt(param.Name); err != nil || value != int64(i+1) {
				t.Fatalf("param %s: got %d, %v", param.Name, value, err)
			}
		}
	}
}

func wideParameters(count, first, stride int) []ParamMeta {
	params := make([]ParamMeta, count)
	for i := range params {
		params[i] = ParamMeta{Name: fmt.Sprintf("p%d", i), Type: "Int", FieldID: first + i*stride}
	}
	return params
}

// The reader and writer know the same IDs in opposite declaration orders.
func wideRequest(t testing.TB, params []ParamMeta) (*APIRegistry, []byte) {
	t.Helper()
	registry := NewAPIRegistry()
	if err := registry.Register("read", 1); err != nil {
		t.Fatal(err)
	}
	declared := slices.Clone(params)
	slices.Reverse(declared)
	if err := registry.RegisterParams("read", declared); err != nil {
		t.Fatal(err)
	}
	values := make(map[string]any, len(params))
	for i, param := range params {
		values[param.Name] = int64(i + 1)
	}
	body, err := EncodeBinaryRequest(1, nil, values, params)
	if err != nil {
		t.Fatal(err)
	}
	return registry, body
}

func TestWideRequestFieldErrors(t *testing.T) {
	for _, stride := range []int{1, 29} {
		meta := wideParameters(65, 127, stride)
		registry, body := wideRequest(t, meta)
		var req Request
		for _, extra := range []struct {
			id   int
			kind string
		}{{meta[0].FieldID, "duplicate"}, {meta[64].FieldID, "duplicate"}, {126, "unknown"}, {meta[64].FieldID + 1, "unknown"}} {
			wire := codec.AppendVarint(slices.Clone(body[:len(body)-1]), uint64(extra.id))
			wire = append(wire, 0, 0) // Int value and parameter terminator.
			want := fmt.Sprintf("%s param field ID %d for API read", extra.kind, extra.id)
			if err := registry.ParseBinaryRequestInto(wire, &req); err == nil || err.Error() != want {
				t.Fatalf("got %v, want %s", err, want)
			}
			if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
				t.Fatalf("request reuse: %v", err)
			}
		}
	}
}

func TestDenseBinaryPlanUsesNoSearchTable(t *testing.T) {
	for _, width := range []int{17, 33, 256} {
		params := wideParameters(width, codec.MaxParameterID-width+1, 1)
		if n := testing.AllocsPerRun(25, func() {
			p := newBinaryParamLookup(params)
			if p.find(params[width-1].FieldID) != width-1 {
				t.Fatal("bad dense tail")
			}
		}); n != 0 {
			t.Fatalf("width=%d: %.0f allocations for a contiguous range", width, n)
		}
	}
}

func TestPermutedDenseInterior(t *testing.T) {
	params := wideParameters(64, 100, 1)
	params[1], params[42] = params[42], params[1]
	p := newBinaryParamLookup(params)
	if p.find(99) != -1 || p.find(164) != -1 {
		t.Fatal("permuted table exceeded declared range")
	}

	for i, f := range params {
		if got := p.find(f.FieldID); got != i {
			t.Fatal(i, got)
		}
	}
}

func TestWideRegularPlanDoesNotMaterializeAnIndex(t *testing.T) {
	for _, count := range []int{17, 256} {
		for _, step := range []int{1, 2, 29, (codec.MaxParameterID - 1) / (count - 1)} {
			last := codec.MaxParameterID
			first := last - step*(count-1)
			params := wideParameters(count, first, step)
			for range 2 {
				n := testing.AllocsPerRun(20, func() {
					plan := newBinaryParamLookup(params)
					for i, field := range params {
						if got := plan.find(field.FieldID); got != i {
							t.Fatalf("wrong position %d for %d at %d", got, field.FieldID, i)
						}
					}
					for _, id := range [4]int{-1, 0, first - 1, last + 1} {
						if plan.find(id) != -1 {
							t.Fatalf("accepted %d", id)
						}
					}
				})
				if n != 0 {
					t.Errorf("%d IDs from %d to %d by %d: allocated %v times", count, params[0].FieldID, params[count-1].FieldID, step, n)
				}
				slices.Reverse(params)
			}
		}
	}
}

func TestWideSpacingRejectsMissingAndPermutedIDs(t *testing.T) {
	for _, step := range []int{2, 127, 8192} {
		params := wideParameters(65, 1, step)
		for range 2 {
			plan := newBinaryParamLookup(params)
			for _, id := range []int{2, 1 + step*24 - 1, 1 + step*32 + 1, 1 + step*65} {
				if plan.find(id) != -1 {
					t.Fatal("found unregistered ID", id)
				}
			}
			params[3], params[53] = params[53], params[3]
			plan = newBinaryParamLookup(params)
			for i, f := range params {
				if got := plan.find(f.FieldID); got != i {
					t.Fatalf("id %d: got %d, want %d", f.FieldID, got, i)
				}
			}
			params[3], params[53] = params[53], params[3]
			slices.Reverse(params)
		}
	}
}
