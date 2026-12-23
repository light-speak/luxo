package entrypoint

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestExitOnError(t *testing.T) {
	if os.Getenv("LUXO_CHECK_STARTUP_FAILURE") == "1" {
		ExitOnError("fatal: register schema:", errors.New("invalid fixture"))
		t.Fatal("the entry continued after startup failed")
	}
	ExitOnError("fatal:", nil)
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestExitOnError$")
	command.Env = append(command.Environ(), "LUXO_CHECK_STARTUP_FAILURE=1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != "fatal: register schema: invalid fixture\n" {
		t.Fatalf("startup failure: err=%v stdout=%q stderr=%q", err, &stdout, &stderr)
	}
}
