package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"
	"github.com/hanzhad/delivery-gate/sdk"
)

type shellHarnessApp struct{}

func newShellHarnessApp() *shellHarnessApp {
	return &shellHarnessApp{}
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{
		Name:    "shell-harness",
		Version: "1.0.0",
	}
}

func resolveHomeFromParams(params map[string]any) string {
	if v := strings.TrimSpace(strFromMap(params, "home_dir")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".delivery-gate")
}

func boolFromMap(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key].(bool)
	return ok && v
}

func strFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key].(string)
	if !ok {
		return ""
	}
	return v
}

func strSliceFromMap(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	switch raw := m[key].(type) {
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func (a *shellHarnessApp) Install(_ context.Context, params map[string]any) (any, error) {
	homeDir := resolveHomeFromParams(params)
	optsMap, _ := params["options"].(map[string]any)
	extraTools := strSliceFromMap(params, "intercept_tools")
	if len(extraTools) == 0 {
		extraTools = strSliceFromMap(optsMap, "intercept_tools")
	}
	mgr, err := buildManager(homeDir, extraTools)
	if err != nil {
		return nil, err
	}
	confirm := true
	if _, exists := params["confirm_owner"]; exists {
		confirm = boolFromMap(params, "confirm_owner")
	} else if _, exists := optsMap["confirm_owner"]; exists {
		confirm = boolFromMap(optsMap, "confirm_owner")
	}
	installOpts := install.InstallOptions{
		ConfirmOwner:      confirm,
		SystemPath:        boolFromMap(optsMap, "system_path") || boolFromMap(params, "system_path"),
		ElevatedPath:      boolFromMap(optsMap, "elevated_path") || boolFromMap(params, "elevated_path"),
		ElevateSystemPath: boolFromMap(optsMap, "elevate_system_path") || boolFromMap(params, "elevate_system_path"),
		NoProfile:         boolFromMap(optsMap, "no_profile") || boolFromMap(params, "no_profile"),
		NoUserPath:        boolFromMap(optsMap, "no_user_path") || boolFromMap(params, "no_user_path"),
	}
	mf, err := mgr.Install(installOpts)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":        true,
		"installed": true,
		"manifest":  mf,
		"shims_dir": mf.ShimsDir,
		"shims":     mf.Shims,
		"warnings":  mf.Warnings,
	}, nil
}

func (a *shellHarnessApp) Uninstall(_ context.Context, params map[string]any) (any, error) {
	homeDir := resolveHomeFromParams(params)
	optsMap, _ := params["options"].(map[string]any)
	mgr, err := buildManager(homeDir, nil)
	if err != nil {
		return nil, err
	}
	if err := mgr.UninstallWithOptions(install.UninstallOptions{
		ElevatedPath:      boolFromMap(optsMap, "elevated_path") || boolFromMap(params, "elevated_path"),
		ElevateSystemPath: boolFromMap(optsMap, "elevate_system_path") || boolFromMap(params, "elevate_system_path"),
	}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "installed": false}, nil
}

func (a *shellHarnessApp) Status(_ context.Context, params map[string]any) (any, error) {
	homeDir := resolveHomeFromParams(params)
	mgr, err := buildManager(homeDir, nil)
	if err != nil {
		return nil, err
	}
	st, err := mgr.Status()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":        true,
		"installed": st.State == install.StateInstalled,
		"state":     st.State,
		"shims_dir": st.ShimsDir,
		"shims":     st.Shims,
		"stale":     st.Stale,
		"shadowed":  st.Shadowed,
		"warnings":  st.Warnings,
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
