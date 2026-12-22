// Package main implements the delivery-gate untrusted-repo-guard app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

type scanFinding struct {
	Rule    string `json:"rule"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message,omitempty"`
}
type scanResult struct {
	Status   string        `json:"status"`
	Findings []scanFinding `json:"findings"`
}
type untrustedRepoGuardApp struct {
	stateDir    string
	defaultOpts map[string]any
	scanner     func(context.Context, string, map[string]any) (scanResult, error)
}

var guardActions = map[string]any{
	"clone":           map[string]any{"read_only": false, "mutating": true, "description": "Hardened clone with scan and quarantine."},
	"scan":            map[string]any{"read_only": false, "mutating": true, "description": "Scan a directory and optionally quarantine it."},
	"quarantine-list": map[string]any{"read_only": true, "mutating": false, "description": "List active quarantine entries."},
	"unquarantine":    map[string]any{"read_only": false, "mutating": true, "description": "Remove a quarantine entry with --confirm-owner."},
}

func appMeta() sdk.AppMeta { return sdk.AppMeta{Name: "untrusted-repo-guard", Version: "0.1.0", Actions: guardActions} }
func appServeOpts(a *untrustedRepoGuardApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("action.describe", func(_ context.Context, _ map[string]any) (any, error) { return map[string]any{"actions": guardActions}, nil }),
		sdk.WithExtraHandler("action.run", a.handleActionRun),
	}
}
func newApp() *untrustedRepoGuardApp {
	return &untrustedRepoGuardApp{defaultOpts: map[string]any{}, scanner: func(_ context.Context, _ string, _ map[string]any) (scanResult, error) {
		return scanResult{Status: "CLEAN", Findings: []scanFinding{}}, nil
	}}
}
func (a *untrustedRepoGuardApp) setScanner(fn func(context.Context, string, map[string]any) (scanResult, error)) {
	if fn != nil { a.scanner = fn }
}
func (a *untrustedRepoGuardApp) Initialize(_ context.Context, params map[string]any) error {
	a.defaultOpts = map[string]any{}
	maps.Copy(a.defaultOpts, asMap(asMap(params["config"])["options"]))
	if sd := strings.TrimSpace(asStr(asMap(params["env"])["state_dir"])); sd != "" { a.stateDir = sd }
	return nil
}
func (a *untrustedRepoGuardApp) Health(_ context.Context, _ map[string]any) (map[string]any, error) {
	return map[string]any{"ok": true, "app": "untrusted-repo-guard", "version": "0.1.0"}, nil
}
func (a *untrustedRepoGuardApp) Eval(ctx context.Context, params map[string]any) (sdk.GuardResult, error) {
	opts := map[string]any{}
	maps.Copy(opts, a.defaultOpts)
	maps.Copy(opts, asMap(params["options"]))
	return a.evalGuard(ctx, params, opts)
}
func (a *untrustedRepoGuardApp) resolveStateDir(event map[string]any) string {
	if sd := firstNonEmpty(asStr(event["state_dir"]), a.stateDir, os.Getenv("PR_GATE_STATE_DIR")); sd != "" { return sd }
	if home := strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME")); home != "" { return filepath.Join(home, "state") }
	return ""
}
func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil { return m }
	return map[string]any{}
}
func asStr(v any) string {
	if s, ok := v.(string); ok { return s }
	if v == nil { return "" }
	return fmt.Sprint(v)
}
func asStrSlice(v any) []string {
	if s, ok := v.([]string); ok { return append([]string(nil), s...) }
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s := strings.TrimSpace(asStr(item)); s != "" { out = append(out, s) }
	}
	return out
}
func boolOpt(opts map[string]any, key string, def bool) bool {
	if b, ok := opts[key].(bool); ok { return b }
	return def
}
func main() { a := newApp(); os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...)) }
