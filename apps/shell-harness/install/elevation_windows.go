//go:build windows

package install

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

const (
	tokenQuery          = 0x0008
	tokenElevationClass = 20
	swNormal            = 1
)

var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	shell32              = syscall.NewLazyDLL("shell32.dll")
	pGetCurrentProcess   = kernel32.NewProc("GetCurrentProcess")
	pOpenProcessToken    = adv32.NewProc("OpenProcessToken")
	pGetTokenInformation = adv32.NewProc("GetTokenInformation")
	pShellExecuteExW     = shell32.NewProc("ShellExecuteExW")
)

type tokenElevation struct {
	TokenIsElevated uint32
}

type shellExecuteInfoW struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIconOrMon   uintptr
	hProcess     uintptr
}

func defaultIsElevated() bool {
	proc, _, _ := pGetCurrentProcess.Call()
	var token syscall.Handle
	r, _, _ := pOpenProcessToken.Call(proc, tokenQuery, uintptr(unsafe.Pointer(&token)))
	if r == 0 {
		return false
	}
	defer syscall.CloseHandle(token)
	var elev tokenElevation
	var retLen uint32
	r, _, _ = pGetTokenInformation.Call(
		uintptr(token),
		tokenElevationClass,
		uintptr(unsafe.Pointer(&elev)),
		uintptr(unsafe.Sizeof(elev)),
		uintptr(unsafe.Pointer(&retLen)),
	)
	return r != 0 && elev.TokenIsElevated != 0
}

func quoteWinArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func defaultElevateSelf(binPath string, args []string) error {
	if binPath == "" {
		return fmt.Errorf("binary path is required for UAC elevation")
	}
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, quoteWinArg(a))
	}
	verbPtr, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(binPath)
	if err != nil {
		return err
	}
	paramsPtr, err := syscall.UTF16PtrFromString(strings.Join(quoted, " "))
	if err != nil {
		return err
	}
	info := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramsPtr,
		nShow:        swNormal,
	}
	r, _, callErr := pShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		return fmt.Errorf("ShellExecuteExW runas failed: %v", callErr)
	}
	return nil
}
