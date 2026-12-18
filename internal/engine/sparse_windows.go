package engine

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func setSparse(f *os.File) error {
	var n uint32
	if err := windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &n, nil); err != nil {
		return fmt.Errorf("marking %s sparse: %w", f.Name(), err)
	}
	return nil
}
