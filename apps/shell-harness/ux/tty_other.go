//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd && !windows

package ux

import "os"

func isTerminalFile(_ *os.File) bool {
	return false
}
