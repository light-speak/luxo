//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

func configureAppGoCancellation(cmd *exec.Cmd) {
	// Isolate Go and its children from the caller's process group before exec.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return appTestGroupSignalError(syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL))
	}
}

// The last group member may exit between context cancellation and signaling.
func appTestGroupSignalError(err error) error {
	if err == syscall.ESRCH {
		return os.ErrProcessDone
	}
	return err
}

func execAppTestBinary(args []string) error {
	return syscall.Exec(args[0], args, os.Environ())
}
