//go:build linux

package main

import (
	"os"
	"syscall"
)

// evict asks the kernel to drop the page cache for path, so that the next open
// reads from disk. Works without root for clean pages (POSIX_FADV_DONTNEED).
func evict(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return err
	}
	const fadvDontNeed = 4
	_, _, errno := syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, fadvDontNeed, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
