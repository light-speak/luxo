package filepublish

import (
	"bytes"
	"path/filepath"
	"strconv"
	"testing"
)

func BenchmarkReplaceLock(b *testing.B) {
	for _, size := range []int{4096, 65536} {
		original := bytes.Repeat([]byte{'x'}, size)
		sameSize := bytes.Clone(original)
		sameSize[len(sameSize)-1] = 'y'
		otherSize := append(bytes.Clone(original), 'y')
		for _, sample := range []struct {
			name string
			data []byte
		}{
			{"identical", original},
			{"same-size-update", sameSize},
			{"different-size-update", otherSize},
		} {
			b.Run(strconv.Itoa(size)+"/"+sample.name, func(b *testing.B) {
				path := filepath.Join(b.TempDir(), "luxo.lock")
				if err := Replace(path, original, 0644); err != nil {
					b.Fatal(err)
				}
				pending, saved := sample.data, original
				b.ReportAllocs()
				for b.Loop() {
					if err := Replace(path, pending, 0644); err != nil {
						b.Fatal(err)
					}
					pending, saved = saved, pending
				}
			})
		}
	}
}
