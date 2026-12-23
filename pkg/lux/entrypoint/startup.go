// Package entrypoint implements process startup for generated Luxo executables.
package entrypoint

import (
	"fmt"
	"os"
)

// ExitOnError prints a startup diagnostic to standard error and terminates the
// process with status 1 if err is non-nil.
func ExitOnError(message string, err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, message, err)
		os.Exit(1)
	}
}
