// Package profile is diagnostic-only; normal benchmark runs leave it disabled.
package profile

import (
	"errors"
	"os"
	"runtime"
	"runtime/pprof"
)

// Run records process-wide CPU and sampled cumulative allocations. Profiles
// include startup/warmup and must not be interpreted as exact per-call counts.
func Run(prefix string, workload func() error) (err error) {
	if prefix == "" {
		return workload()
	}
	cpu, err := os.OpenFile(prefix+".cpu", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cpu.Close()) }()
	allocs, err := os.OpenFile(prefix+".allocs", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, allocs.Close()) }()
	if err = pprof.StartCPUProfile(cpu); err != nil {
		return err
	}
	defer func() {
		pprof.StopCPUProfile()
		runtime.GC()
		err = errors.Join(err, pprof.Lookup("allocs").WriteTo(allocs, 0))
	}()
	return workload()
}
