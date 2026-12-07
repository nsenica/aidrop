//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package storage

import (
	"errors"
	"os"
)

func lockRevisionVolume(*os.File) error {
	return errors.New("v2 volume ownership is unsupported on this platform")
}
