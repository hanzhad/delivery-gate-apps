// Package main implements the delivery-gate local-checkout-sync hook app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var syncActions = map[string]any{
	"sync": map[string]any{
		"read_only":   false,
		"mutating":    true,
		"description": "Fast-forward a clean local checkout after merge.",
	},
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func mergeMaps(ms ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}

func continueResult(reason string) sdk.HookOutcome {
	return sdk.HookOutcome{Decision: "continue", Reason: reason}
}

func gitCmd(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		if trimmed != "" {
			return trimmed, fmt.Errorf("%s", trimmed)
		}
		return "", err
	}
	return trimmed, nil
}

type syncApp struct {
	defaultOpts map[string]any
}

var (
	_ sdk.Hooks       = (*syncApp)(nil)
	_ sdk.Initializer = (*syncApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "local-checkout-sync", Version: "0.1.0", Actions: syncActions}
}

func newApp() *syncApp { return &syncApp{defaultOpts: map[string]any{}} }

func (a *syncApp) Initialize(_ context.Context, params map[string]any) error {
	a.defaultOpts = mergeMaps(asMap(asMap(params["config"])["options"]))
	return nil
}

func (a *syncApp) RunAction(_ context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	action = strings.TrimSpace(action)
	if _, ok := syncActions[action]; !ok {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
	}
	event := asMap(params["event"])
	opts := mergeMaps(a.defaultOpts, asMap(event["options"]), asMap(params["options"]))
	if readOnly, _ := event["read_only"].(bool); readOnly {
		return continueResult("skipped: read_only"), nil
	}
	projectRoot := strings.TrimSpace(asStr(event["project_root"]))
	baseBranch := strings.TrimSpace(asStr(event["base_branch"]))
	remote := strings.TrimSpace(asStr(opts["remote"]))
	if remote == "" {
		remote = "origin"
	}
	if projectRoot == "" || baseBranch == "" {
		return continueResult("warning: missing project_root or base_branch"), nil
	}
	branch, err := gitCmd(projectRoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return continueResult(fmt.Sprintf("warning: inspect branch failed: %v", err)), nil
	}
	if branch != baseBranch {
		return continueResult(fmt.Sprintf("warning: checkout is on branch %q, expected %q", branch, baseBranch)), nil
	}
	status, err := gitCmd(projectRoot, "status", "--porcelain")
	if err != nil {
		return continueResult(fmt.Sprintf("warning: inspect working tree failed: %v", err)), nil
	}
	if status != "" {
		return continueResult("warning: local checkout is dirty; skipping fast-forward"), nil
	}
	if _, err := gitCmd(projectRoot, "fetch", "--quiet", remote, baseBranch); err != nil {
		return continueResult(fmt.Sprintf("warning: git fetch failed: %v", err)), nil
	}
	if _, err := gitCmd(projectRoot, "merge", "--ff-only", remote+"/"+baseBranch); err != nil {
		return continueResult(fmt.Sprintf("warning: fast-forward failed on diverged tree: %v", err)), nil
	}
	return continueResult("fast-forwarded local checkout"), nil
}

func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
