package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func forwardFixture(t testing.TB, kind string, fn ForwardHandlerFunc) *Router {
	t.Helper()
	rt := NewRouter()
	rt.Registry = slotRegistry(t, ParamMeta{Name: "items", FieldID: 1, Type: kind, TypeName: "Item", IsList: true})
	rt.HandleForward("read", fn)
	rt.prepareBinaryRoutes()
	return rt
}

var forwardListKinds = []string{"Int", "Duration", "Float", "String", "Enum", "Boolean", "Bytes", "Model", "Sealed", "DateTime", "UUID", "JSON", "Decimal"}

func TestForwardListOnlyValidates(t *testing.T) {
	for _, kind := range forwardListKinds {
		t.Run(kind, func(t *testing.T) {
			rt := forwardFixture(t, kind, func(context.Context, ForwardRequest) error { return nil })
			body := collectionWire(kind, 128)
			var req Request
			if err := rt.parseUnaryBinary(body, &req); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body[2:], req.BinaryParams()) || !req.HasParam("items") || req.ParamIsNull("items") {
				t.Fatal("lost the wire parameters")
			}
			if req.paramRefs[0].data != nil {
				t.Fatal("forwarding materialized a list")
			}
			if err := rt.Registry.ParseBinaryRequestInto(body, &req); err != nil || req.paramRefs[0].data == nil {
				t.Fatal("registry decode skipped an ordinary argument", err)
			}
		})
	}
}

func TestForwardListMatchesTypedErrors(t *testing.T) {
	for _, kind := range forwardListKinds {
		t.Run(kind, func(t *testing.T) {
			rt := forwardFixture(t, kind, func(context.Context, ForwardRequest) error { return nil })
			wire := collectionWire(kind, 3)
			check := func(data []byte) {
				var a, b Request
				full := rt.Registry.ParseBinaryRequestInto(data, &a)
				fast := rt.parseUnaryBinary(data, &b)
				if fmt.Sprint(full) != fmt.Sprint(fast) {
					t.Fatalf("%x: full %v, forward %v", data, full, fast)
				}
				if fast != nil && (b.HasParam("items") || b.BinaryParams() != nil) {
					t.Fatal("partial request survived")
				}
			}
			for i := range wire {
				check(wire[:i])
			}
			for i := 3; i < len(wire); i++ {
				modified := bytes.Clone(wire)
				modified[i] = 0xff
				check(modified)
			}
			check([]byte{1, 0, 1, 1, 0x80, 0})
			check(append(codec.AppendVarint([]byte{1, 0, 1}, codec.MaxArrayElements+1), 0))
			check(append(wire[:len(wire):len(wire)], 0))
			check(append(wire[:len(wire)-1:len(wire)-1], wire[2:]...))
		})
	}
}

func TestForwardRegistrationAndReplacement(t *testing.T) {
	body := collectionWire("Int", 3)
	calls := 0
	rt := forwardFixture(t, "Int", func(_ context.Context, f ForwardRequest) error {
		calls++
		if !bytes.Equal(f.Params, body[2:]) || len(f.Mask) != 0 || len(f.ExpandedMask) != 0 {
			t.Fatal("forward payload changed")
		}
		f.Buf.B = append(f.Buf.B, 1)
		return nil
	})
	send := func(data []byte, status int) {
		r := httptest.NewRequest(http.MethodPost, "/luvia", bytes.NewReader(data))
		r.Header.Set("X-Luxo-Mode", "binary")
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("status=%d, body %q", w.Code, w.Body.Bytes())
		}
	}
	send(body, 200)
	send(body[:len(body)-2], 400)
	if calls != 1 {
		t.Fatal(calls)
	}
	rt.HandleLocal("read", func(_ context.Context, r *Request) error {
		items, err := r.ParamIntArray("items")
		if err != nil || len(items) != 3 || items[2] != 42 {
			t.Fatal(items, err)
		}
		calls++
		r.Buf.B = append(r.Buf.B, 1)
		return nil
	})
	rt.prepareBinaryRoutes()
	send(body, 200)
	if calls != 2 {
		t.Fatal(calls)
	}
}

func BenchmarkBinaryForward(b *testing.B) {
	for _, kind := range []string{"Int", "String", "Bytes", "Model", "UUID", "Boolean", "Float", "DateTime", "Decimal"} {
		rt := forwardFixture(b, kind, func(context.Context, ForwardRequest) error { return nil })
		for _, count := range []int{1, 128, 4096} {
			body := collectionWire(kind, count)
			for _, forward := range []bool{false, true} {
				b.Run(fmt.Sprintf("%s/%d/forward=%v", kind, count, forward), func(b *testing.B) {
					var req Request
					read := rt.Registry.ParseBinaryRequestInto
					if forward {
						read = rt.parseUnaryBinary
					}
					b.ReportAllocs()
					for b.Loop() {
						if err := read(body, &req); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}

func TestForwardScalarAndExpandedMask(t *testing.T) {
	var calls int
	expanded := []byte{1, 9, 22}[:2]
	raw := []byte{7, 1, 5, 0, 23}[:4]
	req := Request{FieldMask: expanded, maskExpanded: true, binaryRequest: raw, paramOffset: 3}
	f := ForwardHandlerFunc(func(ctx context.Context, f ForwardRequest) error {
		calls++
		if cap(f.Params) != len(f.Params) || cap(f.ExpandedMask) != len(f.ExpandedMask) {
			t.Fatal("borrowed forwarding fields include spare buffer capacity")
		}
		if !bytes.Equal(f.Mask, []byte{5}) || cap(f.Mask) != 1 || !bytes.Equal(f.ExpandedMask, expanded) {
			t.Fatal(f)
		}
		return nil
	})
	if err := f.Handle(t.Context(), &req); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	rt := NewRouter()
	rt.Registry = slotRegistry(t, ParamMeta{Name: "name", Type: "String", FieldID: 1, Nullable: true})
	rt.HandleForward("read", f)
	rt.prepareBinaryRoutes()
	for _, payload := range [][]byte{{0}, {1, 0}, {1, 2, 65, 66}, {1, 2, 0xff}, {1, 1, 0xff}, {2}} {
		wire := append(append([]byte{1, 0, 1}, payload...), 0)
		var full, fast Request
		a := rt.Registry.ParseBinaryRequestInto(wire, &full)
		b := rt.parseUnaryBinary(wire, &fast)
		if fmt.Sprint(a) != fmt.Sprint(b) || fast.HasParam("name") != full.HasParam("name") || fast.ParamIsNull("name") != full.ParamIsNull("name") || fast.paramRefs[0].data != nil {
			t.Fatalf("wire %x accepted inconsistently: %v, %v", wire, a, b)
		}
	}
	rt.HandleForward("read", nil)
	if rt.handlers["read"].call != nil {
		t.Fatal("nil handler hidden from validation")
	}
}

func TestForwardListFailureBoundaries(t *testing.T) {
	for _, kind := range []string{"Int", "Duration", "Boolean", "Unknown"} {
		rt := forwardFixture(t, kind, nil)
		invalid := [][]byte{{1, 0, 1, 1, 0x80}, append([]byte{1, 0, 1, 9}, bytes.Repeat([]byte{0x80}, 11)...)}
		for _, v := range invalid {
			var a, b Request
			left, right := rt.Registry.ParseBinaryRequestInto(v, &a), rt.parseUnaryBinary(v, &b)
			if left == nil || fmt.Sprint(left) != fmt.Sprint(right) {
				t.Fatalf("%s %x: %v vs %v", kind, v, left, right)
			}
		}
	}
}

func TestForwardIntegerBoundaries(t *testing.T) {
	// Check every arrangement of continuation bits within a word, all tails
	// and both valid and overflowing tenth bytes against the ordinary decoder.
	for pattern := 0; pattern < 256; pattern++ {
		var wire [24]byte
		for i := 0; i < 8; i++ {
			wire[i] = byte(42 | ((pattern>>i)&1)<<7)
		}
		for _, tail := range []byte{0, 1, 2, 128, 255} {
			wire[8], wire[9] = 128, tail
			for length := 8; length <= len(wire); length++ {
				end := 0
				for count := 1; count <= 12; count++ {
					_, n := codec.ReadVarint(wire[:length], end)
					if n <= 0 {
						end = -1
					} else {
						end += n
					}
					if got := skipForwardIntegers(wire[:length], 0, count); got != end {
						t.Fatalf("wire %x count=%d end %d, expected %d", wire[:length], count, got, end)
					}
				}
			}
		}
	}
}

func TestForwardIntegersFullWidthAndTails(t *testing.T) {
	for _, v := range []int64{-1, 0, 256, 1 << 55, 1 << 56, 1 << 61, 1 << 62, -1 << 63, 1<<63 - 1} {
		buf := []byte{42}
		for range 17 {
			buf = codec.AppendSvarint(buf, v)
		}
		if off := skipForwardIntegers(append(buf, 42), 1, 17); off != len(buf) {
			t.Fatalf("v=%d, end=%d want %d", v, off, len(buf))
		}
	}
	for _, ending := range [][]byte{{}, {0xff}, {0x80, 2}, {0x80, 0x80, 0}, {0x80, 0x80}} {
		data := append(bytes.Repeat([]byte{0x80}, 8), ending...)
		if end := skipForwardIntegers(data, 0, 8); end != -1 {
			t.Fatal(data, end)
		}
	}
}

func forwardIDList(shape string, count int) []byte {
	wire := codec.AppendVarint([]byte{1, 0, 1}, uint64(count))
	for i := range count {
		v := int64(42)
		switch shape {
		case "mixed":
			v = []int64{1, 255, 256, 1000000, -1024, 0, 999999999, 64, 42, -8}[i%10]
		case "large":
			v = 1000000 + int64(i)
		case "ten":
			v = int64(1<<62) + int64(i)
		}
		wire = codec.AppendSvarint(wire, v)
	}
	return append(wire, 0)
}

func BenchmarkForwardIDList(b *testing.B) {
	rt := forwardFixture(b, "Int", nil)
	for _, shape := range []string{"small", "mixed", "large", "ten"} {
		body := forwardIDList(shape, 4096)
		for _, forward := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/forward=%v", shape, forward), func(b *testing.B) {
				var req Request
				read := rt.Registry.ParseBinaryRequestInto
				if forward {
					read = rt.parseUnaryBinary
				}
				b.ReportAllocs()
				for b.Loop() {
					if err := read(body, &req); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestForwardDecimalWire(t *testing.T) {
	for _, list := range []bool{false, true} {
		rt := NewRouter()
		rt.Registry = slotRegistry(t, ParamMeta{Name: "amount", FieldID: 1, Type: "Decimal", IsList: list})
		rt.HandleForward("read", nil)
		rt.prepareBinaryRoutes()
		for _, value := range []string{"0", "-1.25", "+0.012e2", "1e-2147483648", "1e-2147483649", "1.0e-2147483648", "12345678901234567890.123456789", "-", "1..9", "", string([]byte{0xff})} {
			wire := []byte{1, 0, 1}
			if list {
				wire = append(wire, 1)
			}
			wire = append(codec.AppendBytes(wire, []byte(value)), 0)
			var a, b Request
			full, forward := rt.Registry.ParseBinaryRequestInto(wire, &a), rt.parseUnaryBinary(wire, &b)
			if fmt.Sprint(full) != fmt.Sprint(forward) || b.paramRefs[0].data != nil {
				t.Errorf("list=%t amount=%q: %v vs %v, materialized=%v", list, value, full, forward, b.paramRefs[0].data != nil)
			}
		}
	}
}
