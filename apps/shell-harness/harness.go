package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/wiring"
	"github.com/hanzhad/delivery-gate/sdk"
)

type shellHarnessApp struct{}

var (
	_ sdk.Harness     = (*shellHarnessApp)(nil)
	_ sdk.Initializer = (*shellHarnessApp)(nil)
)

func newShellHarnessApp() *shellHarnessApp {
	return &shellHarnessApp{}
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{
		Name:    "shell-harness",
		Version: "1.0.0",
	}
}

func (a *shellHarnessApp) Initialize(_ context.Context, _ map[string]any) error {
	return nil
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

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func discoverProfiles(userHome string) (profiles, gitBash []string) {
	if userHome == "" {
		return nil, nil
	}
	if goruntime.GOOS == "windows" {
		psProfiles := install.DefaultWindowsPowerShellProfiles(userHome)
		for _, n := range []string{".profile", ".bashrc", ".bash_profile"} {
			if p := filepath.Join(userHome, n); fileExists(p) {
				gitBash = append(gitBash, p)
			}
		}
		return psProfiles, gitBash
	}
	for _, n := range []string{".profile", ".bashrc", ".zshrc"} {
		if p := filepath.Join(userHome, n); fileExists(p) {
			profiles = append(profiles, p)
		}
	}
	if len(profiles) == 0 {
		profiles = []string{filepath.Join(userHome, ".profile")}
	}
	return profiles, nil
}

func buildManager(homeDir string) install.Manager {
	userHome, _ := os.UserHomeDir()
	binPath, _ := os.Executable()
	profiles, gitBash := discoverProfiles(userHome)
	return install.Manager{
		HomeDir:    homeDir,
		UserHome:   userHome,
		BinaryPath: binPath,
		EnvPath:    os.Getenv("PATH"),
		Profiles:   profiles,
		GitBash:    gitBash,
	}
}

func runCLIJSON(ctx context.Context, args []string, out any) error {
	var stdout, stderr bytes.Buffer
	code := wiring.RunShellHarnessCLI(ctx, args, nil, &stdout, &stderr)
	if code != 0 {
		var errResp struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(stdout.Bytes(), &errResp) == nil && errResp.Code != "" {
			return &install.Error{Code: errResp.Code, Message: errResp.Error}
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return errors.New(msg)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(stdout.Bytes(), out)
}

func (a *shellHarnessApp) Install(ctx context.Context, params map[string]any) (any, error) {
	optsMap, _ := params["options"].(map[string]any)
	extraTools := strSliceFromMap(params, "intercept_tools")
	if len(extraTools) == 0 {
		extraTools = strSliceFromMap(optsMap, "intercept_tools")
	}
	confirm := true
	if _, exists := params["confirm_owner"]; exists {
		confirm = boolFromMap(params, "confirm_owner")
	} else if _, exists := optsMap["confirm_owner"]; exists {
		confirm = boolFromMap(optsMap, "confirm_owner")
	}
	sysPath := boolFromMap(optsMap, "system_path") || boolFromMap(params, "system_path")
	elevatedPath := boolFromMap(optsMap, "elevated_path") || boolFromMap(params, "elevated_path")
	elevateSysPath := boolFromMap(optsMap, "elevate_system_path") || boolFromMap(params, "elevate_system_path")
	noProfile := boolFromMap(optsMap, "no_profile") || boolFromMap(params, "no_profile")
	noUserPath := boolFromMap(optsMap, "no_user_path") || boolFromMap(params, "no_user_path")

	explicitHome := strings.TrimSpace(strFromMap(params, "home_dir")) != ""
	var mf install.InstallResult
	var err error
	if !explicitHome && len(extraTools) == 0 {
		args := []string{"install", "--json"}
		if confirm {
			args = append(args, "--confirm-owner")
		}
		if sysPath {
			args = append(args, "--system-path")
		}
		if elevatedPath {
			args = append(args, "--elevated-path")
		}
		if elevateSysPath {
			args = append(args, "--elevate-system-path")
		}
		if noProfile {
			args = append(args, "--no-profile")
		}
		if noUserPath {
			args = append(args, "--no-user-path")
		}
		var resp struct {
			Manifest install.InstallResult `json:"manifest"`
		}
		err = runCLIJSON(ctx, args, &resp)
		mf = resp.Manifest
	} else {
		mgr := buildManager(resolveHomeFromParams(params))
		mf, err = mgr.Install(install.InstallOptions{
			ConfirmOwner:      confirm,
			SystemPath:        sysPath,
			ElevatedPath:      elevatedPath,
			ElevateSystemPath: elevateSysPath,
			NoProfile:         noProfile,
			NoUserPath:        noUserPath,
			ExtraTools:        extraTools,
		})
	}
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

func (a *shellHarnessApp) Uninstall(ctx context.Context, params map[string]any) (any, error) {
	optsMap, _ := params["options"].(map[string]any)
	confirm := true
	if _, exists := params["confirm_owner"]; exists {
		confirm = boolFromMap(params, "confirm_owner")
	} else if _, exists := optsMap["confirm_owner"]; exists {
		confirm = boolFromMap(optsMap, "confirm_owner")
	}
	elevatedPath := boolFromMap(optsMap, "elevated_path") || boolFromMap(params, "elevated_path")
	elevateSysPath := boolFromMap(optsMap, "elevate_system_path") || boolFromMap(params, "elevate_system_path")

	explicitHome := strings.TrimSpace(strFromMap(params, "home_dir")) != ""
	var err error
	if !explicitHome {
		args := []string{"uninstall", "--json"}
		if confirm {
			args = append(args, "--confirm-owner")
		}
		if elevatedPath {
			args = append(args, "--elevated-path")
		}
		if elevateSysPath {
			args = append(args, "--elevate-system-path")
		}
		err = runCLIJSON(ctx, args, nil)
	} else {
		mgr := buildManager(resolveHomeFromParams(params))
		err = mgr.UninstallWithOptions(install.UninstallOptions{
			ConfirmOwner:      confirm,
			ElevatedPath:      elevatedPath,
			ElevateSystemPath: elevateSysPath,
		})
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "installed": false}, nil
}

func (a *shellHarnessApp) Status(ctx context.Context, params map[string]any) (any, error) {
	explicitHome := strings.TrimSpace(strFromMap(params, "home_dir")) != ""
	var st install.StatusResult
	var err error
	if !explicitHome {
		err = runCLIJSON(ctx, []string{"status", "--json"}, &st)
	} else {
		mgr := buildManager(resolveHomeFromParams(params))
		st, err = mgr.Status()
	}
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
