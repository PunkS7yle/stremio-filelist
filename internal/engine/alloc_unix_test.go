//go:build unix

package engine

import (
	"syscall"
	"testing"
)

// allocatedBytes is the disk space a file occupies (smaller than its size when sparse).
func allocatedBytes(t *testing.T, path string) int64 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Blocks * 512
}
