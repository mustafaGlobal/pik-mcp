//go:build windows

package cli

func newPlatformWatchServiceDriver() watchServiceDriver {
	return &schtasksWatchServiceDriver{}
}
