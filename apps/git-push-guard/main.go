// Package main implements the delivery-gate git-push-guard executable guard app.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/gitpush"
	"github.com/hanzhad/delivery-gate/sdk"
)

type gitPushGuardApp struct {
	defaultBranch, unknownBranchAction                          string
	protectDefaultBranch, blockAllMirror, blockWildcardRefspecs bool
	activeBranchGlobs                                           []string
}

var (
	_ sdk.Guard       = (*gitPushGuardApp)(nil)
	_ sdk.Initializer = (*gitPushGuardApp)(nil)
)

func appMeta() sdk.AppMeta { return sdk.AppMeta{Name: "git-push-guard", Version: "1.0.0"} }
func newApp() *gitPushGuardApp {
	return &gitPushGuardApp{defaultBranch: "main", unknownBranchAction: "ask", protectDefaultBranch: true, blockAllMirror: true, blockWildcardRefspecs: true}
}

func (a *gitPushGuardApp) Initialize(_ context.Context, params map[string]any) error {
	cfg, _ := params["config"].(map[string]any)
	a.defaultBranch = "main"
	if s := strVal(cfg["default_branch"]); s != "" {
		a.defaultBranch = s
	}
	opts := map[string]any{}
	if m, ok := cfg["options"].(map[string]any); ok {
		maps.Copy(opts, m)
	}
	if m, ok := params["options"].(map[string]any); ok {
		maps.Copy(opts, m)
	}
	for _, f := range []struct {
		k string
		p *bool
	}{{"protect_default_branch", &a.protectDefaultBranch}, {"block_all_mirror", &a.blockAllMirror}, {"block_wildcard_refspecs", &a.blockWildcardRefspecs}} {
		if raw, ok := opts[f.k]; ok && raw != nil {
			b, ok := raw.(bool)
			if !ok {
				return sdk.ErrInvalidParams(f.k + " must be a boolean")
			}
			*f.p = b
		}
	}
	a.unknownBranchAction = "ask"
	if raw := opts["unknown_branch_action"]; raw != nil {
		if act := strVal(raw); act != "deny" && act != "ask" && act != "allow" {
			return sdk.ErrInvalidParams("invalid unknown_branch_action: " + act)
		} else {
			a.unknownBranchAction = act
		}
	}
	var err error
	a.activeBranchGlobs, err = parseProtectedBranches(opts["protected_branches"])
	return err
}

func parseProtectedBranches(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	ruleMap, ok := raw.(map[string]any)
	if !ok {
		return nil, sdk.ErrInvalidParams("protected_branches must be an object")
	}
	ids := make([]string, 0, len(ruleMap))
	for id := range ruleMap {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var active []string
	for _, id := range ids {
		entry, ok := ruleMap[id].(map[string]any)
		if !ok {
			return nil, sdk.ErrInvalidParams("protected_branches." + id + " must be an object")
		}
		enabled := true
		if rawEn, ok := entry["enabled"]; ok && rawEn != nil {
			if b, ok := rawEn.(bool); !ok {
				return nil, sdk.ErrInvalidParams("protected_branches." + id + ".enabled must be a boolean")
			} else {
				enabled = b
			}
		}
		arr, ok := entry["globs"].([]any)
		if entry["globs"] != nil && !ok {
			return nil, sdk.ErrInvalidParams("protected_branches." + id + ".globs must be an array")
		}
		for _, it := range arr {
			g, ok := it.(string)
			t := strings.TrimSpace(g)
			if !ok || t == "" || strings.HasPrefix(t, "/") || strings.Contains(t, "\\") || slices.Contains(strings.Split(t, "/"), "..") {
				return nil, sdk.ErrInvalidParams(fmt.Sprintf("protected_branches.%s.globs invalid glob: %v", id, it))
			}
			if enabled {
				active = append(active, t)
			}
		}
	}
	return active, nil
}

func (a *gitPushGuardApp) isProtected(branch, def string) bool {
	if a.protectDefaultBranch && def != "" && branch == def {
		return true
	}
	return slices.ContainsFunc(a.activeBranchGlobs, func(g string) bool { return gitpush.MatchBranchGlob(branch, g) })
}

func (a *gitPushGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	ctxMap, _ := params["context"].(map[string]any)
	def := strVal(ctxMap["default_branch"])
	if def == "" {
		def = a.defaultBranch
	}
	act, reason := gitpush.EvalPush(params, strVal(ctxMap["branch"]), gitpush.Policy{
		BlockAllMirror: a.blockAllMirror, BlockWildcard: a.blockWildcardRefspecs,
		UnknownAction: a.unknownBranchAction,
		IsProtected:   func(b string) bool { return a.isProtected(b, def) },
	})
	if act == "deny" {
		return sdk.GuardDenyResult("git-push-guard: " + reason), nil
	}
	if act == "ask" {
		return sdk.GuardAskResult("git-push-guard: " + reason), nil
	}
	return sdk.GuardResult{}, nil
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
