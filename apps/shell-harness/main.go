package main

import (
	"context"
	"os"

	"github.com/hanzhad/delivery-gate/sdk"
)

type shellHarnessApp struct{}

var (
	_ sdk.Harness     = (*shellHarnessApp)(nil)
	_ sdk.Initializer = (*shellHarnessApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{
		Name:    "shell-harness",
		Version: "1.0.0",
	}
}

func (a *shellHarnessApp) Initialize(_ context.Context, _ map[string]any) error {
	return nil
}

func (a *shellHarnessApp) Install(_ context.Context, _ map[string]any) (any, error) {
	return nil, sdk.NewError(sdk.ErrCodeInternalError, "shell-harness install is not implemented yet", nil)
}

func (a *shellHarnessApp) Uninstall(_ context.Context, _ map[string]any) (any, error) {
	return nil, sdk.NewError(sdk.ErrCodeInternalError, "shell-harness uninstall is not implemented yet", nil)
}

func (a *shellHarnessApp) Status(_ context.Context, _ map[string]any) (any, error) {
	return map[string]any{
		"ok":        true,
		"installed": false,
		"state":     "not_installed",
	}, nil
}

func (a *shellHarnessApp) SyncRules(_ context.Context, _ map[string]any) (any, error) {
	return map[string]any{
		"ok":      true,
		"skipped": []string{},
		"written": []string{},
		"removed": []string{},
	}, nil
}

func main() {
	os.Exit(sdk.RunCLI(&shellHarnessApp{}, appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
