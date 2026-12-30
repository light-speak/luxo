package rpcmask

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func FuzzEncodeDecodeRPCMask(f *testing.F) {
	for _, seed := range [][]byte{
		{},
		{1, 7},
		{0x81, 0, 1},
		fuzzSparseSelection(f),
		sparseMaskFixture(WireLimit),
		sparseMaskFixture(WireLimit + 1),
		sparseMaskFixture(ExpandedLimit),
		sparseMaskFixture(ExpandedLimit + 1),
		bytes.Repeat([]byte{1}, WireLimit+1),
		make([]byte, WireLimit+1),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, mask []byte) {
		encoded, err := Encode(mask)
		switch {
		case len(mask) <= WireLimit:
			if err != nil || !bytes.Equal(encoded, mask) {
				t.Fatalf("ordinary %d-byte mask changed: %d bytes, %v", len(mask), len(encoded), err)
			}
		case err != nil:
			if !errors.Is(err, ErrTooLarge) || encoded != nil {
				t.Fatalf("oversized mask yielded %d bytes, %v", len(encoded), err)
			}
		default:
			if len(mask) > ExpandedLimit || len(encoded) > WireLimit || !IsEncoded(encoded) {
				t.Fatalf("mask crossed the budget: original %d, encoded %d", len(mask), len(encoded))
			}
			decoded, err := Decode(encoded)
			if err != nil || !bytes.Equal(decoded, mask) {
				t.Fatalf("mask round trip changed %d bytes to %d: %v", len(mask), len(decoded), err)
			}
		}
	})
}

func FuzzDecodeRPCMaskCanonical(f *testing.F) {
	header := binary.AppendUvarint([]byte{0}, WireLimit+1)
	for _, seed := range [][]byte{
		{},
		{1, 7},
		{0, 128},
		{0, 129, 208, 0},               // Overlong expanded length.
		append(bytes.Clone(header), 0), // Incomplete zero-run length.
		append(bytes.Clone(header), 0, 1, 0, 1),
		append(bytes.Clone(header), 0, 0xff, 0xff, 0xff, 0xff, 0x7f),
		binary.AppendUvarint([]byte{0}, ExpandedLimit+1),
	} {
		f.Add(seed)
	}
	// With a two-byte expanded length, WireLimit-6 literals and a
	// two-byte zero-run length fill the wire budget exactly.
	atWireLimit := append(bytes.Repeat([]byte{1}, WireLimit-6), make([]byte, 134)...)
	for _, raw := range [][]byte{fuzzSparseSelection(f), sparseMaskFixture(ExpandedLimit), atWireLimit} {
		seed, err := Encode(raw)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(seed)
		f.Add(seed[:len(seed)-1])
		f.Add(append(bytes.Clone(seed), 1))
	}
	f.Fuzz(func(t *testing.T, encoded []byte) {
		mask, err := Decode(encoded)
		if err != nil {
			if !errors.Is(err, ErrInvalid) || mask != nil {
				t.Fatalf("invalid encoding yielded %d bytes, %v", len(mask), err)
			}
			return
		}
		if !IsEncoded(encoded) || len(encoded) > WireLimit || len(mask) <= WireLimit || len(mask) > ExpandedLimit {
			t.Fatalf("invalid encoded or decoded size: %d encoded, %d decoded", len(encoded), len(mask))
		}
		canonical, err := Encode(mask)
		if err != nil || !bytes.Equal(canonical, encoded) {
			t.Fatalf("decoder accepted a noncanonical %d-byte encoding: canonical size %d, %v", len(encoded), len(canonical), err)
		}
	})
}

func fuzzSparseSelection(t testing.TB) []byte {
	t.Helper()
	bitmap, err := codec.FieldMaskSet(nil, 32768)
	if err != nil {
		t.Fatal(err)
	}
	child, err := codec.AppendSelectionMask(nil, bitmap, nil)
	if err != nil {
		t.Fatal(err)
	}
	mask, err := codec.AppendSelectionMask(nil, []byte{7}, []codec.SelectionMaskChild{
		{FieldID: 1, Mask: child},
		{FieldID: 2, Mask: child},
		{FieldID: 3, Mask: child},
	})
	if err != nil {
		t.Fatal(err)
	}
	return mask
}
