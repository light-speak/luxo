package environment

// HostCPUTicks contains cumulative macOS CPU state counters.
type HostCPUTicks struct {
	User, System, Idle, Nice uint32
}
