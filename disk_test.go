//go:build linux || darwin

package main

import (
	"path/filepath"
	"testing"
)

func TestFreeDisk(t *testing.T) {
	if free, err := freeDisk(t.TempDir()); err != nil || free == 0 {
		t.Errorf("a temporary directory: %d bytes free, error %v", free, err)
	}
	if _, err := freeDisk(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing directory: no error")
	}
}
