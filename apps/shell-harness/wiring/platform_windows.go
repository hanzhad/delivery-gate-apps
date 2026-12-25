//go:build windows

package wiring

import "github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"

func defaultPathStore() (install.PathStore, error) { return install.NewWindowsRegistryPathStore("") }
