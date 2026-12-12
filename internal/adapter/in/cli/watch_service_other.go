//go:build !linux && !darwin && !windows

package cli

import "runtime"

func newPlatformWatchServiceDriver() watchServiceDriver {
	return &fallbackWatchServiceDriver{goos: runtime.GOOS}
}
