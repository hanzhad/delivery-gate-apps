package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	actions := map[string]any{"check": map[string]any{"summary": "Check package specs against OSV and registry metadata."}, "scan-lockfile": map[string]any{"summary": "Scan a lockfile against OSV advisories."}}
	return &osvPkgGuardApp{sdk.AppMeta{Name: "osv-pkg-guard", Version: "0.1.0", Actions: actions}, apiEndpoints{firstStr(ep.OSVBaseURL, "https://api.osv.dev"), firstStr(ep.NPMRegistryURL, "https://registry.npmjs.org"), firstStr(ep.NPMDownloadsURL, "https://api.npmjs.org"), firstStr(ep.PyPIBaseURL, "https://pypi.org")}, &http.Client{}}
}
func decide(action, reason string) sdk.GuardResult {
	return map[string]sdk.GuardResult{"deny": sdk.GuardDenyResult(reason), "allow": sdk.GuardAllowResult(reason), "ask": sdk.GuardAskResult(reason)}[firstStr(action, "ask")]
}
func outcomeFromVerdict(verdict, reason string) sdk.HookOutcome {
	return map[string]sdk.HookOutcome{
		"deny":  {Decision: "block", Reason: reason, Extra: map[string]any{"ok": false, "verdict": "FINDINGS"}},
		"ask":   {Decision: "warn", Reason: reason, Extra: map[string]any{"ok": true, "verdict": "WARN"}},
		"allow": {Decision: "continue", Reason: reason, Extra: map[string]any{"ok": true, "verdict": "OK"}},
	}[verdict]
}
func (a *osvPkgGuardApp) Eval(ctx context.Context, params map[string]any) (sdk.GuardResult, error) {
	parsed := parseCommand(params)
	if len(parsed.Packages) == 0 && !parsed.WholeProject {
		return sdk.GuardResult{}, nil
	}
	opts, _ := params["options"].(map[string]any)
	ctxMap, _ := params["context"].(map[string]any)
	o, tn, stateDir, osvOnly := guardOptions(opts), strings.ToLower(strings.TrimSpace(strVal(params["tool_name"]))), strVal(ctxMap["state_dir"]), false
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
		discovered, err := resolveWholeProject(parsed, strings.TrimSpace(strVal(ctxMap["cwd"])))
		if err != nil {
			return sdk.GuardAskResult(fmt.Sprintf("failed to parse lockfile: %v", err)), nil
		} else if len(discovered) == 0 {
			return decide(o.s("missing_lockfile_action", "ask"), "whole-project lockfile scan not available inline; confirm to proceed"), nil
		}
		parsed.Packages, osvOnly = discovered, true
	}
	if maxP := o.i("max_inline_packages", 1000); len(parsed.Packages) > maxP {
		return sdk.GuardAskResult(fmt.Sprintf("package count (%d) exceeds max_inline_packages (%d)", len(parsed.Packages), maxP)), nil
	}
	ttl, key := o.i("cache_ttl_sec", 900), cacheKey(parsed.Packages, o, osvOnly)
	if readCleanCache(stateDir, key, ttl) {
		return sdk.GuardAllowResult("cached clean OSV and registry verification"), nil
	}
	evalCtx, cancel := context.WithTimeout(ctx, time.Duration(max(500, min(3000, o.i("inline_timeout_ms", 1800))))*time.Millisecond)
	defer cancel()
	action, reason, meta, err := a.verifyWithMeta(evalCtx, parsed.Packages, o, osvOnly)
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			if o.s("on_timeout", "blocked_infra") == "deny" {
				return sdk.GuardDenyResult(fmt.Sprintf("package verification timed out: %v", err)), nil
			}
			return sdk.GuardResult{}, sdk.ErrBlockedInfra(fmt.Sprintf("package verification timed out: %v", err))
		}
		if o.s("on_offline", "blocked_infra") == "deny" {
			return sdk.GuardDenyResult(fmt.Sprintf("package verification offline or failed: %v", err)), nil
		}
		return sdk.GuardResult{}, sdk.ErrBlockedInfra(fmt.Sprintf("package verification offline or failed: %v", err))
	} else if action == "allow" {
		writeCleanCache(stateDir, key, ttl)
	}
	res := decide(action, reason)
	if len(meta) > 0 {
		res.Metadata = meta
	}
	return res, nil
}
func resolveWholeProject(parsed parsedCommand, cwd string) ([]pkgSpec, error) {
	targetDir := cwd
	if len(parsed.TargetDirs) > 0 {
		if d := parsed.TargetDirs[len(parsed.TargetDirs)-1]; filepath.IsAbs(d) || cwd == "" {
			targetDir = d
		} else {
			targetDir = filepath.Join(cwd, d)
		}
	}
	var out []pkgSpec
	if len(parsed.ExplicitFiles) > 0 {
		for _, f := range parsed.ExplicitFiles {
			if !filepath.IsAbs(f) && targetDir != "" {
				f = filepath.Join(targetDir, f)
			}
			pkgs, err := parseLockfile(f)
			if err != nil {
				return nil, err
			}
			out = append(out, pkgs...)
		}
	}
	if targetDir != "" {
		for _, eco := range parsed.Ecosystems {
			pkgs, _, err := discoverProjectPackages(targetDir, eco)
			if err != nil {
				return nil, err
			}
			out = append(out, pkgs...)
		}
	}
	return dedupPkgs(out), nil
}
func (a *osvPkgGuardApp) verify(ctx context.Context, pkgs []pkgSpec, o guardOptions, osvOnly bool) (string, string, error) {
	action, reason, _, err := a.verifyWithMeta(ctx, pkgs, o, osvOnly)
	return action, reason, err
}
func (a *osvPkgGuardApp) verifyWithMeta(ctx context.Context, pkgs []pkgSpec, o guardOptions, osvOnly bool) (string, string, map[string]any, error) {
	resolved, regWarn, regWarnPkg := append([]pkgSpec(nil), pkgs...), "", ""
	if !osvOnly {
		type regResult struct {
			ver  string
			warn string
			err  error
		}
		results := make([]regResult, len(resolved))
		regCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		for i, p := range resolved {
			allowed := false
			for _, al := range toSlice(o["allowlisted_packages"]) {
				allowed = allowed || strings.EqualFold(strings.TrimSpace(strVal(al)), p.Ecosystem+":"+p.Name)
			}
			wg.Add(1)
			go func(idx int, spec pkgSpec, checkHeur bool) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-regCtx.Done():
					results[idx].err = regCtx.Err()
					return
				}
				ver, warn, err := a.checkRegistry(regCtx, spec, o, checkHeur)
				results[idx] = regResult{ver: ver, warn: warn, err: err}
				if err != nil {
					cancel()
				}
			}(i, p, !allowed)
		}
		wg.Wait()
		var rootErr, canceledErr error
		for i, r := range results {
			if r.err != nil {
				var ne net.Error
				if errors.Is(r.err, context.DeadlineExceeded) || (errors.As(r.err, &ne) && ne.Timeout()) {
					return "", "", nil, r.err
				} else if errors.Is(r.err, context.Canceled) {
					if canceledErr == nil {
						canceledErr = r.err
					}
				} else if rootErr == nil {
					rootErr = r.err
				}
				continue
			}
			resolved[i].Version = r.ver
			if regWarn == "" && r.warn != "" {
				regWarn = r.warn
				regWarnPkg = resolved[i].Ecosystem + ":" + resolved[i].Name
			}
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", "", nil, ctx.Err()
		}
		if rootErr != nil {
			return "", "", nil, rootErr
		}
		if canceledErr != nil {
			return "", "", nil, canceledErr
		}
	}
	findings, err := a.queryOSV(ctx, resolved, o.b("block_critical_cves", true))
	if err != nil {
		return "", "", nil, err
	}
	for _, f := range findings {
		if f.Malware {
			meta := map[string]any{"allow_trust_persist": false, "rule_id": "osv-malware", "threat_ids": []string{"TH-214"}}
			return "deny", fmt.Sprintf("malicious package advisory %s for %s:%s", f.VulnID, f.Pkg.Ecosystem, f.Pkg.Name), meta, nil
		} else if f.Critical {
			return o.s("critical_cve_action", "deny"), fmt.Sprintf("critical vulnerability %s for %s:%s", f.VulnID, f.Pkg.Ecosystem, f.Pkg.Name), nil, nil
		}
	}
	if regWarn != "" {
		meta := map[string]any{
			"allow_override":      true,
			"allow_trust_persist": true,
		}
		if regWarnPkg != "" {
			meta["trust_suggestion"] = map[string]any{
				"config_key":    "allowlisted_packages",
				"op":            "append",
				"value":         regWarnPkg,
				"display_label": fmt.Sprintf("Always allow package %s", regWarnPkg),
			}
		}
		return "ask", regWarn, meta, nil
	}
	return "allow", "clean OSV and registry check", nil, nil
}
func (a *osvPkgGuardApp) RunAction(ctx context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	act, opts := strings.TrimSpace(action), map[string]any{}
	if o, ok := params["options"].(map[string]any); ok {
		opts = o
	}
	var (
		pkgs    []pkgSpec
		osvOnly bool
	)
	if act == "scan-lockfile" {
		args := toSlice(params["args"])
		if len(args) == 0 || strings.TrimSpace(strVal(args[0])) == "" {
			return sdk.HookOutcome{}, sdk.ErrInvalidParams("missing lockfile path")
		}
		var err error
		if pkgs, err = parseLockfile(strings.TrimSpace(strVal(args[0]))); err != nil {
			return sdk.HookOutcome{}, sdk.ErrInvalidParams(fmt.Sprintf("parse lockfile: %v", err))
		} else if len(pkgs) == 0 {
			return outcomeFromVerdict("allow", "no packages found in lockfile"), nil
		}
		osvOnly = true
	} else if act != "" && act != "check" {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", act), nil)
	} else {
		for _, item := range toSlice(params["args"]) {
			if p, ok := parseActionPkgSpec(strVal(item)); ok {
				pkgs = append(pkgs, p)
			}
		}
		if len(pkgs) == 0 {
			return sdk.HookOutcome{}, sdk.ErrInvalidParams("missing <ecosystem>:<package>")
		}
	}
	actCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	verdict, reason, err := a.verify(actCtx, pkgs, guardOptions(opts), osvOnly)
	if err != nil {
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(fmt.Sprintf("package verification failed: %v", err))
	}
	return outcomeFromVerdict(verdict, reason), nil
}
func main() {
	app := newOSVPkgGuardApp(apiEndpoints{})
	os.Exit(sdk.RunCLI(app, app.Meta, os.Args[1:], os.Stdin, os.Stdout))
}
