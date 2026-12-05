//go:build darwin && cgo

package environment

import "testing"

func TestReadHostCPUTicks(t *testing.T) {
	ticks, err := ReadHostCPUTicks()
	if err != nil {
		t.Fatal(err)
	}
	if ticks == (HostCPUTicks{}) {
		t.Fatal("empty host CPU counters")
	}
}
