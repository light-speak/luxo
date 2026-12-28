package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
)

func TestStockImageDigest(t *testing.T) {
	for _, offset := range []int{600, 1336} {
		image, want := stockFixture(t, offset, false)
		changedIDs := bytes.Clone(image)
		changedIDs[offset+16] = 'Z'
		changedIDs[offset+116] = 42
		for _, data := range [][]byte{image, changedIDs} {
			if got, ok := stockImageDigest(data); !ok || got != want {
				t.Errorf("offset %d digest = %q, %v, want %q", offset, got, ok, want)
			}
		}
		changed, changedWant := stockFixture(t, offset, true)
		if got, ok := stockImageDigest(changed); !ok || got != changedWant || got == want {
			t.Errorf("valid changed body at offset %d returned %q, %v", offset, got, ok)
		}
	}
}

func TestStockImageRejectsUnknown(t *testing.T) {
	const offset = 600
	image, _ := stockFixture(t, offset, false)
	tests := []struct {
		name string
		edit func([]byte) []byte
	}{
		{"truncated", func(b []byte) []byte { return b[:100] }},
		{"wrong machine", stockEdit(18, byte(elf.EM_AARCH64))},
		{"GO note name size", stockEdit(offset, 3)},
		{"GO note owner", stockEdit(offset+12, 'X')},
		{"GO note type", stockEdit(offset+8, 3)},
		{"GO note descriptor size", stockEdit(offset+4, 82)},
		{"GO note padding", stockEdit(offset+99, 1)},
		{"GO note malformed ID", stockEdit(offset+16, '?')},
		{"GO note wrong content ID", stockEdit(offset+79, '_')},
		{"GNU note name size", stockEdit(offset+100, 3)},
		{"GNU note owner", stockEdit(offset+112, 'X')},
		{"GNU note type", stockEdit(offset+108, 4)},
		{"GNU note descriptor size", stockEdit(offset+104, 19)},
		{"missing GNU note", stockEdit(176+2*64, 0)},
		{"duplicate GO note", stockEdit(176+2*64, 1)},
		{"overlapping header", func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[52:], offset+1)
			return b
		}},
		{"overlapping section", func(b []byte) []byte {
			binary.LittleEndian.PutUint64(b[176+4*64+24:], offset+16)
			return b
		}},
		{"writable mapped note", stockEdit(64+4, byte(elf.PF_R|elf.PF_W))},
		{"writable note", stockEdit(176+64+8, byte(elf.SHF_ALLOC|elf.SHF_WRITE))},
		{"changed ELF header", stockEdit(24, 1)},
		{"changed program header", stockEdit(72, 1)},
		{"changed section header", stockEdit(176+4*64+48, 32)},
		{"changed bytes after notes", stockEdit(2303, 12)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			altered := tt.edit(bytes.Clone(image))
			if bytes.Equal(altered, image) {
				t.Fatal("fixture was not changed")
			}
			switch tt.name {
			case "truncated", "GO note malformed ID", "GO note wrong content ID":
			default:
				if !strings.HasPrefix(tt.name, "changed ") {
					signStockImage(altered, offset)
				}
			}
			if got, ok := stockImageDigest(altered); ok || got != "" {
				t.Errorf("stockImageDigest = %q, %v", got, ok)
			}
		})
	}
}

func stockEdit(offset int, value byte) func([]byte) []byte {
	return func(b []byte) []byte {
		b[offset] = value
		return b
	}
}

func stockFixture(t *testing.T, offset int, variant bool) ([]byte, string) {
	t.Helper()
	image := make([]byte, 2304)
	putStock(t, image, elf.Header64{
		Ident: [16]byte{0x7f, 'E', 'L', 'F', 2, 1, 1},
		Type:  uint16(elf.ET_EXEC), Machine: uint16(elf.EM_X86_64), Version: 1, Entry: 0x400800,
		Phoff: 64, Shoff: 176, Ehsize: 64, Phentsize: 56, Phnum: 2,
		Shentsize: 64, Shnum: 5, Shstrndx: 3,
	})
	putStock(t, image[64:], elf.Prog64{
		Type: uint32(elf.PT_LOAD), Flags: uint32(elf.PF_R | elf.PF_X),
		Vaddr: 0x400000, Paddr: 0x400000, Filesz: uint64(len(image)), Memsz: uint64(len(image)), Align: 4096,
	})
	names := "\x00.note.go.buildid\x00.note.gnu.build-id\x00.shstrtab\x00.text\x00"
	for i, section := range []elf.Section64{
		{},
		{Name: 1, Type: uint32(elf.SHT_NOTE), Flags: uint64(elf.SHF_ALLOC), Addr: 0x400000 + uint64(offset), Off: uint64(offset), Size: 100, Addralign: 4},
		{Name: uint32(strings.Index(names, ".note.gnu.build-id")), Type: uint32(elf.SHT_NOTE), Flags: uint64(elf.SHF_ALLOC), Addr: 0x400000 + uint64(offset+100), Off: uint64(offset + 100), Size: 36, Addralign: 4},
		{Name: uint32(strings.Index(names, ".shstrtab")), Type: uint32(elf.SHT_STRTAB), Off: 1952, Size: uint64(len(names)), Addralign: 1},
		{Name: uint32(strings.Index(names, ".text")), Type: uint32(elf.SHT_PROGBITS), Flags: uint64(elf.SHF_ALLOC | elf.SHF_EXECINSTR), Addr: 0x400800, Off: 2048, Size: 1, Addralign: 16},
	} {
		putStock(t, image[176+i*64:], section)
	}
	copy(image[1952:], names)
	image[2048] = 0xc3
	if variant {
		image[2048] = 0x90
	}
	copy(image[offset:], "\x04\x00\x00\x00\x53\x00\x00\x00\x04\x00\x00\x00Go\x00\x00")
	copy(image[offset+100:], "\x04\x00\x00\x00\x14\x00\x00\x00\x03\x00\x00\x00GNU\x00")
	return signStockImage(image, offset)
}

// Keep the recorded ID valid when testing the structure, independently of
// the content mismatch tests.
func signStockImage(image []byte, offset int) ([]byte, string) {
	clear(image[offset+16 : offset+99])
	clear(image[offset+116 : offset+136])
	sum := sha256.Sum256(image)
	copy(image[offset+16:], "AAAAAAAAAAAAAAAAAAAA/bbbbbbbbbbbbbbbbbbbb/01234567890123456789/"+base64.RawURLEncoding.EncodeToString(sum[:15]))
	copy(image[offset+116:], "01234567890123456789")
	return image, hex.EncodeToString(sum[:])
}

func putStock(t *testing.T, target []byte, value any) {
	t.Helper()
	if _, err := binary.Encode(target, binary.LittleEndian, value); err != nil {
		t.Fatal(err)
	}
}

func TestStockImageRequiresKnownLoader(t *testing.T) {
	const offset = 1336
	// Start with the single system dependency used by Go's net package on
	// the Ubuntu runner, then change one part of the linkage at a time.
	data, _ := stockFixture(t, offset, false)
	le := binary.LittleEndian
	le.PutUint16(data[56:], 3)
	le.PutUint64(data[40:], 304)
	copy(data[304:], data[176:176+5*64])
	clear(data[176:304])
	le.PutUint16(data[60:], 7)
	const loader = "/lib64/ld-linux-x86-64.so.2\x00"
	const names = "\x00libc.so.6\x00local.so\x00"
	copy(data[1560:], loader)
	copy(data[1600:], names)
	putStock(t, data[120:], elf.Prog64{Type: uint32(elf.PT_INTERP), Flags: uint32(elf.PF_R), Off: 1560, Filesz: uint64(len(loader))})
	putStock(t, data[176:], elf.Prog64{Type: uint32(elf.PT_DYNAMIC), Flags: uint32(elf.PF_R), Off: 1664, Filesz: 48})
	putStock(t, data[304+5*64:], elf.Section64{Type: uint32(elf.SHT_DYNAMIC), Off: 1664, Size: 48, Link: 6, Entsize: 16})
	putStock(t, data[304+6*64:], elf.Section64{Type: uint32(elf.SHT_STRTAB), Off: 1600, Size: uint64(len(names))})
	putStock(t, data[1664:], elf.Dyn64{Tag: int64(elf.DT_NEEDED), Val: 1})
	for _, test := range []struct {
		name string
		edit func([]byte) []byte
	}{
		{"different loader", stockEdit(1561, 'X')},
		{"different dependency", stockEdit(1664+8, 11)},
		{"invalid dependency", stockEdit(1664+8, 100)},
		{"extra dependency", stockEdit(1680, byte(elf.DT_NEEDED))},
		{"search directory", stockEdit(1680, byte(elf.DT_RPATH))},
		{"runtime search directory", stockEdit(1680, byte(elf.DT_RUNPATH))},
		{"missing interpreter", stockEdit(120, 0)},
		{"missing dynamic segment", stockEdit(176, 0)},
		{"incorrect dynamic offset", stockEdit(176+8, 0)},
		{"unlinked dynamic section", stockEdit(304+5*64+40, 0)},
		{"repeated interpreter", stockEdit(176, byte(elf.PT_INTERP))},
		{"repeated dynamic segment", stockEdit(120, byte(elf.PT_DYNAMIC))},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := test.edit(bytes.Clone(data))
			if bytes.Equal(b, data) {
				t.Fatal("unchanged fixture")
			}
			signStockImage(b, offset)
			if got, ok := stockImageDigest(b); ok || got != "" {
				t.Errorf("unexpected recognized image %q", got)
			}
		})
	}
	image, want := signStockImage(data, offset)
	if got, ok := stockImageDigest(image); !ok || got != want {
		t.Errorf("standard dynamic image = %q, %v; want %q", got, ok, want)
	}
}
