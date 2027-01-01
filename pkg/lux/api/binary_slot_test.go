package api

import (
	"bytes"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func slotRegistry(t testing.TB, params ...ParamMeta) *APIRegistry {
	t.Helper()
	registry := NewAPIRegistry()
	if err := registry.Register("read", 1); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterParams("read", params); err != nil {
		t.Fatal(err)
	}
	return registry
}

func TestBinaryIDAllocations(t *testing.T) {
	registry := slotRegistry(t, ParamMeta{Name: "id", FieldID: 1, Type: "Int"})
	var req Request
	for _, id := range []int64{0, 42, 255, 256, 1000000, -1, math.MinInt64, math.MaxInt64} {
		body := append(codec.AppendSvarint([]byte{1, 0, 1}, id), 0)
		allocs := testing.AllocsPerRun(100, func() {
			if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
				t.Fatal(err)
			}
			got, err := req.ParamInt("id")
			if err != nil || got != id || !req.HasParam("id") || req.ParamIsNull("id") {
				t.Fatalf("id %d returned %d, %v", id, got, err)
			}
		})
		if allocs != 0 {
			t.Errorf("id %d: %g allocations per decode and read, want 0", id, allocs)
		}
	}
}

func TestBinaryBorrowedParamAllocations(t *testing.T) {
	registry := slotRegistry(t, ParamMeta{Name: "blob", FieldID: 1, Type: "Bytes"}, ParamMeta{Name: "record", FieldID: 2, Type: "Model", TypeName: "Event"}, ParamMeta{Name: "raw", FieldID: 3, Type: "JSON"})
	var req Request
	document := []byte("{\"v\":9007199254740993}")
	for _, size := range []int{0, 1, 127, 128, 4096, 65536} {
		payload := bytes.Repeat([]byte{0xf1}, size)
		body := codec.AppendBytes([]byte{1, 0, 2}, []byte{0})
		body = codec.AppendBytes(append(body, 1), payload)
		firstByte := len(body) - size
		body = append(codec.AppendBytes(append(body, 3), document), 0)
		original := bytes.Clone(body)
		allocs := testing.AllocsPerRun(100, func() {
			if err := registry.ParseRPCRequestInto(body, &req); err != nil {
				t.Fatal(err)
			}
			got, err := req.ParamBytes("blob")
			if err != nil || got == nil || !bytes.Equal(got, payload) {
				t.Fatal("blob", err)
			}
			if size > 0 && &got[0] != &body[firstByte] {
				t.Fatal("blob was copied")
			}
			msg, present, err := req.ParamMessage("record", false, false)
			if err != nil || !present || !bytes.Equal(msg, []byte{0}) {
				t.Fatal("record", err)
			}
			raw, err := req.ParamRawJSON("raw")
			if err != nil || !bytes.Equal(raw, document) || !bytes.Equal(original, req.BinaryRequest()) {
				t.Fatal("raw", err)
			}
		})
		if allocs != 0 {
			t.Errorf("payload size %d: %g allocations, want 0", size, allocs)
		}
	}
}

func TestBinaryScalarSlotAllocations(t *testing.T) {
	registry := slotRegistry(t, ParamMeta{Name: "amount", FieldID: 1, Type: "Float"}, ParamMeta{Name: "active", FieldID: 2, Type: "Boolean"}, ParamMeta{Name: "delay", FieldID: 3, Type: "Duration"})
	body, err := codec.AppendFixed64([]byte{1, 0, 1}, math.Copysign(0, -1))
	if err != nil {
		t.Fatal(err)
	}
	body = codec.AppendBool(append(body, 2), true)
	body = append(codec.AppendSvarint(append(body, 3), math.MinInt64), 0)
	var req Request
	allocs := testing.AllocsPerRun(100, func() {
		if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
		if v, err := req.ParamDuration("delay"); err != nil || v != time.Duration(math.MinInt64) {
			t.Fatal(v, err)
		}
		if v, err := req.ParamBool("active"); err != nil || !v {
			t.Fatal(v, err)
		}
		if v, err := req.ParamFloat("amount"); err != nil || v != 0 || !math.Signbit(v) {
			t.Fatal(v, err)
		}
	})
	if allocs != 0 {
		t.Errorf("float, bool, duration: %g allocations, want 0", allocs)
	}
	if _, err := req.ParamInt("delay"); err == nil {
		t.Fatal("duration became int")
	}
	if _, err := req.ParamFloat("active"); err == nil {
		t.Fatal("bool became float")
	}
	if _, err := req.ParamBool("amount"); err == nil {
		t.Fatal("float became bool")
	}
}

func BenchmarkBinaryIDRead(b *testing.B) {
	registry := slotRegistry(b, ParamMeta{Name: "id", FieldID: 1, Type: "Int"})
	for _, id := range []int64{42, 255, 256, 1000000, -1, math.MinInt64, math.MaxInt64} {
		b.Run(strconv.FormatInt(id, 10), func(b *testing.B) {
			var req Request
			body := append(codec.AppendSvarint([]byte{1, 0, 1}, id), 0)
			b.ReportAllocs()
			for b.Loop() {
				if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
					b.Fatal(err)
				}
				if got, err := req.ParamInt("id"); err != nil || got != id {
					b.Fatal(got, err)
				}
			}
		})
	}
}

func BenchmarkBinaryBytesRead(b *testing.B) {
	registry := slotRegistry(b, ParamMeta{Name: "blob", FieldID: 1, Type: "Bytes"})
	for _, size := range []int{0, 128, 4096, 65536} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			var req Request
			body := append(codec.AppendBytes([]byte{1, 0, 1}, make([]byte, size)), 0)
			b.ReportAllocs()
			for b.Loop() {
				if err := registry.ParseRPCRequestInto(body, &req); err != nil {
					b.Fatal(err)
				}
				if got, err := req.ParamBytes("blob"); err != nil || len(got) != size {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestBinaryLocalRequestStaysOnStack(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "id", Type: "Int", FieldID: 1})
	body := append(codec.AppendSvarint([]byte{1, 0, 1}, 1000000), 0)
	allocs := testing.AllocsPerRun(200, func() {
		var req Request
		if err := reg.ParseBinaryRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
		if id, err := req.ParamInt("id"); err != nil || id != 1000000 {
			t.Fatal(id, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("local request escaped: %g allocations", allocs)
	}
}

func BenchmarkBinaryLocalRequest(b *testing.B) {
	reg := slotRegistry(b, ParamMeta{Name: "id", Type: "Int", FieldID: 1})
	body := append(codec.AppendSvarint([]byte{1, 0, 1}, 1000000), 0)
	b.ReportAllocs()
	for b.Loop() {
		var req Request
		if err := reg.ParseBinaryRequestInto(body, &req); err != nil {
			b.Fatal(err)
		}
		if id, err := req.ParamInt("id"); err != nil || id != 1000000 {
			b.Fatal(id, err)
		}
	}
}
