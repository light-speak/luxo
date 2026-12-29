//go:build !unix && !windows

package main

import (
	"os"
	"os/exec"
)

func configureAppGoCancellation(*exec.Cmd) {}

func execAppTestBinary(args []string) error {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
