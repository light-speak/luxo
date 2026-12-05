//go:build !darwin || !cgo

package environment

import "errors"

const NativeHostCPU = false

func ReadHostCPUTicks() (HostCPUTicks, error) {
	return HostCPUTicks{}, errors.New("host CPU observation requires a macOS runner built with cgo")
}
