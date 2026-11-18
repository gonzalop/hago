//go:build !linux

package systeminfo

// osRelease is platform.release(); only Linux is supported for now.
func osRelease() string { return "" }
