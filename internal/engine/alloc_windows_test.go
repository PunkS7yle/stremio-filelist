package engine

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetCompressedFileSizeW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCompressedFileSizeW")

// allocatedBytes is the disk space a file occupies (smaller than its size when sparse).
func allocatedBytes(t *testing.T, path string) int64 {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	var high uint32
	low, _, callErr := procGetCompressedFileSizeW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&high)))
	if uint32(low) == 0xFFFFFFFF && callErr != windows.ERROR_SUCCESS { // INVALID_FILE_SIZE
		t.Fatal(callErr)
	}
	return int64(high)<<32 | int64(uint32(low))
}
