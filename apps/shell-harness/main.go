package main

import (
	"context"
	"os"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/wiring"
	"github.com/hanzhad/delivery-gate/sdk"
)

func main() {
	if code, handled := wiring.TryMulticall(os.Args[0], os.Args[1:]); handled {
		os.Exit(code)
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "install", "uninstall", "status", "exec":
			os.Exit(wiring.RunShellHarnessCLI(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
		}
	}
	os.Exit(sdk.RunCLI(newShellHarnessApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
