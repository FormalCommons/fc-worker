//go:build linux || darwin

package main

import (
	"os"
	"syscall"
)

// freeDisk reports how many bytes the file system that holds path has free
// for a user without privileges. Tests replace it.
var freeDisk = func(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, &os.PathError{Op: "statfs", Path: path, Err: err}
	}
	return st.Bavail * uint64(st.Bsize), nil
}
