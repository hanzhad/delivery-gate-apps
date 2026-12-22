package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

type apiEndpoints struct{ OSVBaseURL, NPMRegistryURL, NPMDownloadsURL, PyPIBaseURL string }
type guardOptions map[string]any
type osvPkgGuardApp struct {
	Meta      sdk.AppMeta
	endpoints apiEndpoints
	client    *http.Client
}

func (o guardOptions) b(k string, def bool) bool {
	if v, ok := o[k].(bool); ok {
		return v
	}
	return def
}
func (o guardOptions) s(k, def string) string { return firstStr(strVal(o[k]), def) }
func (o guardOptions) i(k string, def int) int {
	if v, ok := o[k].(float64); ok {
		return int(v)
	} else if v, ok := o[k].(int); ok {
		return v
	}
	return def
}
func newOSVPkgGuardApp(ep apiEndpoints) *osvPkgGuardApp {
	return &osvPkgGuardApp{sdk.AppMeta{Name: "osv-pkg-guard", Version: "0.1.0", Actions: map[string]any{"check": map[string]any{"summary": "Check package specs against OSV and registry metadata."}}}, apiEndpoints{firstStr(ep.OSVBaseURL, "https://api.osv.dev"), firstStr(ep.NPMRegistryURL, "https://registry.npmjs.org"), firstStr(ep.NPMDownloadsURL, "https://api.npmjs.org"), firstStr(ep.PyPIBaseURL, "https://pypi.org")}, &http.Client{}}
}
func decide(action, reason string) sdk.GuardResult {
	return map[string]sdk.GuardResult{"deny": sdk.GuardDenyResult(reason), "allow": sdk.GuardAllowResult(reason), "ask": sdk.GuardAskResult(reason)}[firstStr(action, "ask")]
}
func (a *osvPkgGuardApp) Eval(ctx context.Context, params map[string]any) (sdk.GuardResult, error) {
	parsed := parseCommand(params)
	if len(parsed.Packages) == 0 && !parsed.WholeProject {
		return sdk.GuardResult{}, nil
	}
	opts, _ := params["options"].(map[string]any)
	ctxMap, _ := params["context"].(map[string]any)
	o, tn, stateDir := guardOptions(opts), strings.ToLower(strings.TrimSpace(strVal(params["tool_name"]))), strVal(ctxMap["state_dir"])
	if len(parsed.Packages) == 0 && parsed.WholeProject {
		inC := tn == "exec" || tn == "slot_exec" || strings.HasPrefix(tn, "mcp_")
		for _, d := range parsed.TargetDirs {
			if _, err := os.Stat(d); strings.HasPrefix(d, "/workspaces/") && err != nil {
				inC = true
			}
		}
		if inC {
			return decide(o.s("on_container_lockfile", "ask"), "whole-project install inside container cannot be verified from host; confirm to proceed"), nil
		}
		return decide(o.s("missing_lockfile_action", "ask"), "whole-project lockfile scan not available inline; confirm to proceed"), nil
	} else if maxP := o.i("max_inline_packages", 1000); len(parsed.Packages) > maxP {
		return sdk.GuardAskResult(fmt.Sprintf("package count (%d) exceeds max_inline_packages (%d)", len(parsed.Packages), maxP)), nil
	}
	ttl, key := o.i("cache_ttl_sec", 900), cacheKey(parsed.Packages, o)
	if readCleanCache(stateDir, key, ttl) {
		return sdk.GuardAllowResult("cached clean OSV and registry verification"), nil
	}
	evalCtx, cancel := context.WithTimeout(ctx, time.Duration(max(500, min(3000, o.i("inline_timeout_ms", 1800))))*time.Millisecond)
	defer cancel()
	action, reason, err := a.verifyPackages(evalCtx, parsed.Packages, o)
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return decide(o.s("on_timeout", "ask"), fmt.Sprintf("package verification timed out: %v", err)), nil
		}
		return decide(o.s("on_offline", "ask"), fmt.Sprintf("package verification offline or failed: %v", err)), nil
	} else if action == "allow" {
		writeCleanCache(stateDir, key, ttl)
	}
	return decide(action, reason), nil
}
func (a *osvPkgGuardApp) verifyPackages(ctx context.Context, pkgs []pkgSpec, o guardOptions) (string, string, error) {
	resolved, regWarn := append([]pkgSpec(nil), pkgs...), ""
	for i, p := range resolved {
		allowed := false
		for _, al := range toSlice(o["allowlisted_packages"]) {
			allowed = allowed || strings.EqualFold(strings.TrimSpace(strVal(al)), p.Ecosystem+":"+p.Name)
		}
		if ver, warn, err := a.checkRegistry(ctx, p, o, !allowed); err != nil {
			return "", "", err
		} else {
			resolved[i].Version, regWarn = ver, firstStr(regWarn, warn)
		}
	}
	findings, err := a.queryOSV(ctx, resolved, o.b("block_critical_cves", true))
	if err != nil {
		return "", "", err
	}
	for _, f := range findings {
		if f.Malware {
			return "deny", fmt.Sprintf("malicious package advisory %s for %s:%s", f.VulnID, f.Pkg.Ecosystem, f.Pkg.Name), nil
		} else if f.Critical {
			return o.s("critical_cve_action", "deny"), fmt.Sprintf("critical vulnerability %s for %s:%s", f.VulnID, f.Pkg.Ecosystem, f.Pkg.Name), nil
		}
	}
	if regWarn != "" {
		return "ask", regWarn, nil
	}
	return "allow", "clean OSV and registry check", nil
}
func (a *osvPkgGuardApp) RunAction(ctx context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	if act := strings.TrimSpace(action); act != "" && act != "check" {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", act), nil)
	}
	var pkgs []pkgSpec
	for _, item := range toSlice(params["args"]) {
		if p, ok := parseActionPkgSpec(strVal(item)); ok {
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) == 0 {
		return sdk.HookOutcome{}, sdk.ErrInvalidParams("missing <ecosystem>:<package>")
	}
	actCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	opts, _ := params["options"].(map[string]any)
	verdict, reason, err := a.verifyPackages(actCtx, pkgs, guardOptions(opts))
	if err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(fmt.Sprintf("package verification failed: %v", err))
	}
	return map[string]sdk.HookOutcome{
		"deny":  {Decision: "block", Reason: reason, Extra: map[string]any{"ok": false, "verdict": "FINDINGS"}},
		"ask":   {Decision: "warn", Reason: reason, Extra: map[string]any{"ok": true, "verdict": "WARN"}},
		"allow": {Decision: "continue", Reason: reason, Extra: map[string]any{"ok": true, "verdict": "OK"}},
	}[verdict], nil
}
func main() {
	app := newOSVPkgGuardApp(apiEndpoints{})
	os.Exit(sdk.RunCLI(app, app.Meta, os.Args[1:], os.Stdin, os.Stdout))
}
