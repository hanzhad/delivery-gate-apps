//go:build windows

package main
import (
	"os"
	"syscall"
	"unsafe"
)
var (
	kernel32DLL  = syscall.NewLazyDLL("kernel32.dll")
	procLockEx   = kernel32DLL.NewProc("LockFileEx")
	procUnlockEx = kernel32DLL.NewProc("UnlockFileEx")
)
func lockFile(f *os.File) error {
	var ov syscall.Overlapped
	if r1, _, err := procLockEx.Call(f.Fd(), 2, 0, 1, 0, uintptr(unsafe.Pointer(&ov))); r1 == 0 { return err }
	return nil
}
func unlockFile(f *os.File) { var ov syscall.Overlapped; _, _, _ = procUnlockEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ov))) }
