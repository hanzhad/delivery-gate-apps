//go:build !windows

package install

import (
	"fmt"
	"os"
)

func defaultIsElevated() bool {
	return os.Geteuid() == 0
}

func defaultElevateSelf(_ string, _ []string) error {
	return fmt.Errorf("UAC elevation is only supported on Windows")
}
