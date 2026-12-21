// Package main implements the delivery-gate local-checkout-sync hook app.
package main

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var syncActions = map[string]map[string]any{
	"sync": {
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

func continueResult(reason string) map[string]any {
	return map[string]any{"decision": "continue", "reason": reason, "verdict": nil}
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

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{Name: "local-checkout-sync", Version: "0.1.0", Provides: []string{"hooks"}, Actions: syncActions})
	defaultOpts := map[string]any{}
	app.OnInitialize = func(_ map[string]any) error {
		defaultOpts = mergeMaps(asMap(app.Config["options"]))
		return nil
	}
	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": syncActions}, nil
	})
	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if _, ok := syncActions[action]; !ok {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
		}
		event := asMap(params["event"])
		opts := mergeMaps(defaultOpts, asMap(event["options"]), asMap(params["options"]))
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
	})
	return app
}

func main() { os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout)) }
