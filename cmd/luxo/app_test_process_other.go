//go:build !unix

package main

import "os/exec"

func configureAppGoCancellation(*exec.Cmd) {}
