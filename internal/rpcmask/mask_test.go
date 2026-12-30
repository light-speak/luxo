package rpcmask

import (
	"bytes"
	"errors"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestEncodeDecode(t *testing.T) {
	small := []byte{1, 7}
	same, err := Encode(small)
	if err != nil || &same[0] != &small[0] {
		t.Fatalf("ordinary mask = %x, %v", same, err)
	}
	raw := sparseMaskFixture(ExpandedLimit)
	encoded, err := Encode(raw)
	if err != nil || len(encoded) >= 64 || !IsEncoded(encoded) {
		t.Fatalf("packed mask = %x, %v", encoded, err)
	}
	decoded, err := Decode(encoded)
	if err != nil || !bytes.Equal(decoded, raw) {
		t.Fatalf("decoded %d of %d bytes: %v", len(decoded), len(raw), err)
	}
	for _, data := range [][]byte{sparseMaskFixture(ExpandedLimit + 1), bytes.Repeat([]byte{1}, WireLimit+1)} {
		if _, err := Encode(data); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("oversized mask = %v", err)
		}
	}
}

func TestCompactMarkerDoesNotOverlapOrdinarySelection(t *testing.T) {
	// An overlong length is legal in the ordinary codec, but still begins
	// with a nonzero byte. The zero marker terminates a length at zero.
	ordinary := []byte{0x81, 0, 1}
	if _, _, ok := codec.SplitSelectionMask(ordinary); !ok || IsEncoded(ordinary) {
		t.Fatalf("ordinary overlong length was mistaken for a packed mask: %x", ordinary)
	}
	encoded, err := Encode(sparseMaskFixture(WireLimit + 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := codec.SplitSelectionMask(encoded); ok {
		t.Fatalf("packed mask was accepted by the ordinary selection codec: %x", encoded)
	}
}

func TestDecodeRejectsInvalidEncoding(t *testing.T) {
	header := codec.AppendVarint([]byte{0}, WireLimit+1)
	zeroRun := codec.AppendVarint([]byte{0}, WireLimit+1)
	for name, input := range map[string][]byte{
		"empty":            nil,
		"normal":           {1, 7},
		"truncated size":   {0, 128},
		"nonminimal size":  {0, 129, 208, 0},
		"below wire limit": codec.AppendVarint([]byte{0}, WireLimit),
		"expanded too big": codec.AppendVarint([]byte{0}, ExpandedLimit+1),
		"encoded too big":  append(bytes.Clone(header), bytes.Repeat([]byte{1}, WireLimit)...),
		"truncated run":    append(bytes.Clone(header), 0, 128),
		"zero run":         append(bytes.Clone(header), 0, 0),
		"split run":        append(bytes.Clone(header), 0, 1, 0, 1),
		"oversize run":     append(append(bytes.Clone(header), 1), zeroRun...),
		"short output":     append(bytes.Clone(header), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(input); !errors.Is(err, ErrInvalid) {
				t.Fatalf("decode %q = %v", name, err)
			}
		})
	}
}

func BenchmarkMaskTransport(b *testing.B) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"ordinary", []byte{1, 7}},
		{"sparse", sparseMaskFixture(12305)},
	} {
		b.Run(tc.name+"/encode", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Encode(tc.raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	encoded, err := Encode(sparseMaskFixture(12305))
	if err != nil {
		b.Fatal(err)
	}
	b.Run("sparse/decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := Decode(encoded); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func sparseMaskFixture(size int) []byte {
	raw := make([]byte, size)
	raw[0], raw[size/3], raw[size*2/3], raw[size-1] = 1, 16, 128, 10
	return raw
}
