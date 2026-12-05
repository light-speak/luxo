//go:build darwin && cgo

package environment

/*
#include <mach/mach.h>
#include <stdint.h>

static kern_return_t read_host_cpu(uint32_t *user, uint32_t *system, uint32_t *idle, uint32_t *nice) {
	mach_port_t host = mach_host_self();
	host_cpu_load_info_data_t info;
	mach_msg_type_number_t count = HOST_CPU_LOAD_INFO_COUNT;
	kern_return_t result = host_statistics(host, HOST_CPU_LOAD_INFO, (host_info_t)&info, &count);
	mach_port_deallocate(mach_task_self(), host);
	if (result != KERN_SUCCESS) {
		return result;
	}
	if (count != HOST_CPU_LOAD_INFO_COUNT) {
		return KERN_FAILURE;
	}
	*user = info.cpu_ticks[CPU_STATE_USER];
	*system = info.cpu_ticks[CPU_STATE_SYSTEM];
	*idle = info.cpu_ticks[CPU_STATE_IDLE];
	*nice = info.cpu_ticks[CPU_STATE_NICE];
	return KERN_SUCCESS;
}
*/
import "C"
import "fmt"

const NativeHostCPU = true

func ReadHostCPUTicks() (HostCPUTicks, error) {
	var user, system, idle, nice C.uint32_t
	if code := C.read_host_cpu(&user, &system, &idle, &nice); code != C.KERN_SUCCESS {
		return HostCPUTicks{}, fmt.Errorf("macOS host CPU counters: mach error %d", code)
	}
	return HostCPUTicks{User: uint32(user), System: uint32(system), Idle: uint32(idle), Nice: uint32(nice)}, nil
}
