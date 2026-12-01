"""Create a Go1.27.4 diagnostic testing overlay without editing its GOROOT."""
import hashlib
import json
from pathlib import Path
import sys

SOURCE_SHA = 'ce7b0158ea5c5b0911cfb14ba50c0f1fdc631bf86ec6a5b5530d0f3aaac0ba20'


def once(src, needle, replacement, expected=1):
    if src.count(needle) != expected:
        raise ValueError(f'testing source moved: {needle!r}')
    return src.replace(needle, replacement)


def rewrite(text):
    text = once(text, '\tnetBytes  uint64\n', '\tnetBytes  uint64\n\tclassProbe *luxoBenchmarkClassProbe\n')
    text = once(text, '\t\tb.startBytes = memStats.TotalAlloc\n',
        '''		b.startBytes = memStats.TotalAlloc
		if probe := b.classProbe; probe != nil {
			probe.start(&memStats)
		}
''', expected=2)
    text = once(text, '\t\tb.netBytes += memStats.TotalAlloc - b.startBytes\n',
        '''		b.netBytes += memStats.TotalAlloc - b.startBytes
		if probe := b.classProbe; probe != nil {
			probe.stop(&memStats)
		}
''')
    text = once(text, '\t\tclear(b.extra)\n\t}\n\tif b.timerOn {\n',
        '''		clear(b.extra)
	}
	if probe := b.classProbe; probe != nil {
		clear(probe.total[:])
	}
	if b.timerOn {
''')
    text = once(text, '\tb.parallelism = 1\n\tb.ResetTimer()\n',
        '''	b.parallelism = 1
	if prefix := os.Getenv("LUXO_BENCH_SIZECLASS"); prefix != "" && strings.HasPrefix(b.name, prefix) {
		if b.classProbe == nil {
			b.classProbe = new(luxoBenchmarkClassProbe)
		}
	}
	b.ResetTimer()
''')
    text = once(text, '\t\t\tfmt.Fprintln(b.w, results)\n',
        '''			fmt.Fprintln(b.w, results)
			if probe := b.classProbe; probe != nil {
				probe.report(b.w, benchName, r)
			}
''')
    return text + '''

type luxoBenchmarkClassProbe struct {
	before [61]uint64
	total [61]uint64
	sizes [61]uint32
}

func (probe *luxoBenchmarkClassProbe) start(stats *runtime.MemStats) {
	if probe.sizes[1] == 0 {
		for i := range stats.BySize {
			probe.sizes[i] = stats.BySize[i].Size
		}
	}
	for i := range stats.BySize {
		probe.before[i] = stats.BySize[i].Mallocs
	}
}

func (probe *luxoBenchmarkClassProbe) stop(stats *runtime.MemStats) {
	for i := range stats.BySize {
		probe.total[i] += stats.BySize[i].Mallocs - probe.before[i]
	}
}

func (probe *luxoBenchmarkClassProbe) report(w io.Writer, name string, r BenchmarkResult) {
	var mappedObjects, mappedBytes uint64
	for i, count := range probe.total {
		mappedObjects += count
		mappedBytes += uint64(probe.sizes[i]) * count
	}
	if mappedObjects > r.MemAllocs || mappedBytes > r.MemBytes {
		fmt.Fprintln(w, "LUXO_SIZECLASS_INVALID", name)
		return
	}
	fmt.Fprintf(w, "LUXO_SIZECLASS %s %d %d %d %d %d", name, r.N, r.MemAllocs, r.MemBytes,
		r.MemAllocs-mappedObjects, r.MemBytes-mappedBytes)
	for i, count := range probe.total {
		if count != 0 {
			fmt.Fprintf(w, " %d:%d", probe.sizes[i], count)
		}
	}
	fmt.Fprintln(w)
}
'''


def main():
    goroot, output = (Path(arg).resolve(strict=True) for arg in sys.argv[1:])
    source = goroot / 'src/testing/benchmark.go'
    data = source.read_bytes()
    if hashlib.sha256(data).hexdigest() != SOURCE_SHA:
        raise ValueError('requires exact Go 1.27.4 testing/benchmark.go')
    patched = output / 'benchmark.go'
    with patched.open('x') as dst:
        dst.write(rewrite(data.decode()))
    with (output / 'testing-overlay.json').open('x') as dst:
        json.dump({'Replace': {str(source): str(patched)}}, dst, indent=2)
        dst.write('\n')


if __name__ == '__main__':
    main()
