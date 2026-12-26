//go:build !linux && !darwin

package main

import (
	"errors"
	"runtime"
)

// freeDisk is not written for this system, so free_disk is an error here.
var freeDisk = func(string) (uint64, error) {
	return 0, errors.New("not supported on " + runtime.GOOS)
}
