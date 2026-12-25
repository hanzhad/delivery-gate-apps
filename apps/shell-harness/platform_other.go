//go:build !windows

package main

import "github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"

func defaultPathStore() (install.PathStore, error) { return nil, nil }
func defaultSystemPathEntries() []string           { return nil }
