//go:build !windows

package engine

import "os"

// Unix filesystems leave unwritten ranges as holes without being asked.
func setSparse(*os.File) error { return nil }
