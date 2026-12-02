//go:build !windows

package filepublish

import (
	"errors"
	"os"
)

func comparisonReadUnavailable(err error) bool {
	return errors.Is(err, os.ErrPermission)
}
