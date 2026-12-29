package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"regexp"
)

const (
	stockGoNote  = "\x04\x00\x00\x00\x53\x00\x00\x00\x04\x00\x00\x00Go\x00\x00"
	stockGNUNote = "\x04\x00\x00\x00\x14\x00\x00\x00\x03\x00\x00\x00GNU\x00"
)

var stockGoID = regexp.MustCompile("^[A-Za-z0-9_-]{20}(/[A-Za-z0-9_-]{20}){3}$")

// stockImageDigest requires a private input from the pinned Go 1.27.4 test
// build. It replaces only the two build ID descriptors with zero bytes.
func stockImageDigest(data []byte) (string, bool) {
	image, err := elf.NewFile(bytes.NewReader(data))
	if err != nil || image.Class != elf.ELFCLASS64 || image.Data != elf.ELFDATA2LSB ||
		image.Machine != elf.EM_X86_64 || image.Type != elf.ET_EXEC || !stockRuntime(image, data) {
		return "", false
	}
	goID := stockBuildID(image, data, ".note.go.buildid", stockGoNote, 83)
	gnuID := stockBuildID(image, data, ".note.gnu.build-id", stockGNUNote, 20)
	if !stockGoID.Match(goID) || gnuID == nil {
		return "", false
	}

	var contentID [20]byte
	copy(contentID[:], goID[len(goID)-len(contentID):])
	clear(goID)
	clear(gnuID)
	sum := sha256.Sum256(data)
	// The pinned toolchain computes the content ID with these same zeroed descriptors.
	if base64.RawURLEncoding.EncodeToString(sum[:15]) != string(contentID[:]) {
		return "", false
	}
	return hex.EncodeToString(sum[:]), true
}

// Both programs run on the same Ubuntu worker. Go's net package can bring
// in the system C library even for benchmarks with no network traffic.
// Keep the full plan for any other loader, dependency or search path.
func stockRuntime(image *elf.File, data []byte) bool {
	const loader = "/lib64/ld-linux-x86-64.so.2\x00"
	var dynamic, interpreter bool
	section := image.SectionByType(elf.SHT_DYNAMIC)
	for _, program := range image.Progs {
		switch program.Type {
		case elf.PT_INTERP:
			if interpreter || program.Filesz != uint64(len(loader)) || program.Off > uint64(len(data)-len(loader)) ||
				string(data[program.Off:program.Off+program.Filesz]) != loader {
				return false
			}
			interpreter = true
		case elf.PT_DYNAMIC:
			if dynamic || section == nil || section.Offset != program.Off || section.FileSize != program.Filesz {
				return false
			}
			dynamic = true
		}
	}
	if !dynamic {
		return !interpreter && section == nil
	}
	libraries, err := image.ImportedLibraries()
	if !interpreter || err != nil || len(libraries) != 1 || libraries[0] != "libc.so.6" {
		return false
	}
	for tag, count := range map[elf.DynTag]int{elf.DT_NEEDED: 1, elf.DT_RPATH: 0, elf.DT_RUNPATH: 0} {
		if values, err := image.DynValue(tag); err != nil || len(values) != count {
			return false
		}
	}
	return true
}

func stockBuildID(image *elf.File, data []byte, name, header string, idSize int) []byte {
	var note *elf.Section
	for _, section := range image.Sections {
		if section.Name == name {
			if note != nil {
				return nil
			}
			note = section
		}
	}
	size := uint64((len(header) + idSize + 3) &^ 3)
	if note == nil || note.Type != elf.SHT_NOTE || note.Flags != elf.SHF_ALLOC ||
		note.Addralign != 4 || note.Offset%4 != 0 || note.Addr%4 != 0 ||
		note.Size != size || note.FileSize != size || note.Offset > uint64(len(data)) ||
		size > uint64(len(data))-note.Offset || !stockNoteExclusive(image, data, note) {
		return nil
	}
	raw := data[note.Offset : note.Offset+size]
	end := len(header) + idSize
	if string(raw[:len(header)]) != header || !bytes.Equal(raw[end:], []byte{0, 0, 0}[:len(raw)-end]) {
		return nil
	}
	return raw[len(header):end]
}

func stockNoteExclusive(image *elf.File, data []byte, note *elf.Section) bool {
	overlaps := func(offset, size uint64) bool {
		if offset <= note.Offset {
			return note.Offset-offset < size
		}
		return size > 0 && offset-note.Offset < note.FileSize
	}
	le := binary.LittleEndian
	if overlaps(0, max(64, uint64(le.Uint16(data[52:])))) ||
		overlaps(le.Uint64(data[32:]), uint64(le.Uint16(data[54:]))*uint64(len(image.Progs))) ||
		overlaps(le.Uint64(data[40:]), uint64(le.Uint16(data[58:]))*uint64(len(image.Sections))) {
		return false
	}
	for _, section := range image.Sections {
		if section != note && section.Type != elf.SHT_NOBITS && overlaps(section.Offset, section.FileSize) {
			return false
		}
	}
	for _, program := range image.Progs {
		if overlaps(program.Off, program.Filesz) && program.Type != elf.PT_NOTE &&
			(program.Type != elf.PT_LOAD || program.Flags&elf.PF_W != 0) {
			return false
		}
	}
	return true
}
