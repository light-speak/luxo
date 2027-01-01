package api

import (
	"strconv"
	"testing"
)

// Exercise the production decoder and getters together and separately. Use a
// nontrivial ID, a borrowed byte view and a decoded list in the same request.
func BenchmarkBinaryGetter(b *testing.B) {
	for _, count := range []int{3, 17} {
		meta, args := binaryIDParameters(count, false)
		args["p0"] = int64(1_000_000)
		meta[1].Type = "Bytes"
		args["p1"] = []byte{17, 0, 255}
		last := &meta[count-1]
		last.Type, last.IsList = "Float", true
		samples := make([]float64, 128)
		samples[127] = 12.25
		args[last.Name] = samples
		reg := NewAPIRegistry()
		if err := reg.Register("read", 1); err != nil {
			b.Fatal(err)
		}
		if err := reg.RegisterParams("read", meta); err != nil {
			b.Fatal(err)
		}
		data, err := EncodeBinaryRequest(1, nil, args, meta)
		if err != nil {
			b.Fatal(err)
		}
		var r Request
		parse := func(b *testing.B) {
			if err := reg.ParseBinaryRequestInto(data, &r); err != nil {
				b.Fatal(err)
			}
		}
		parse(b)
		name := strconv.Itoa(count)
		b.Run(name+"/read", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				checkMixedGetters(b, &r, last.Name)
			}
		})
		b.Run(name+"/parse-read", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				parse(b)
				checkMixedGetters(b, &r, last.Name)
			}
		})
	}
}

func checkMixedGetters(b *testing.B, r *Request, last string) {
	if id, err := r.ParamInt("p0"); err != nil || id != 1_000_000 {
		b.Fatal(id, err)
	}
	if v, err := r.ParamBytes("p1"); err != nil || len(v) != 3 || v[2] != 255 {
		b.Fatal(v, err)
	}
	if v, err := r.ParamFloatArray(last); err != nil || len(v) != 128 || v[127] != 12.25 {
		b.Fatal(v, err)
	}
}
