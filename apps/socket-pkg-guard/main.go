// Package main implements the delivery-gate socket-pkg-guard executable guard app.
package main

import ("context"; "fmt"; "net/http"; "os"; "strings"; "time"; "github.com/hanzhad/delivery-gate/sdk")

var (
	defaultDenyAlerts = []string{"malware", "knownMalware", "gptMalware", "criticalCVE"}
	defaultAskAlerts  = []string{"installScripts", "shellAccess", "networkAccess", "obfuscatedFile", "envVars", "nativeCode", "dynamicRequire"}
)
type guardOptions struct {
	DenyAlertTypes, AskAlertTypes, AllowlistedPURLs                       []string
	OnMissingKey, OnInfraError, MissingLockfileAction, OnContainerLockfile string
	InlineTimeoutMs, MaxInlinePackages, CacheTTLSec                       int
}
type socketPkgGuardApp struct { baseURL, stateDir string; client *http.Client }

func newApp() *socketPkgGuardApp                  { return newAppWithBaseURL(defaultSocketBaseURL) }
func newAppWithBaseURL(u string) *socketPkgGuardApp { return &socketPkgGuardApp{baseURL: strings.TrimRight(u, "/"), client: &http.Client{}} }
func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "socket-pkg-guard", Version: "0.1.0", Actions: map[string]any{"check": map[string]any{}, "scan-lockfile": map[string]any{}, "status": map[string]any{}}}
}
func serveOptions(app *socketPkgGuardApp) []sdk.ServeOption { return []sdk.ServeOption{sdk.WithExtraHandler("action.run", app.handleActionRun)} }
func (a *socketPkgGuardApp) Initialize(_ context.Context, params map[string]any) error {
	a.stateDir = firstNonEmpty(strVal(mapVal(params["env"])["state_dir"]), os.Getenv("PR_GATE_STATE_DIR")); return nil
}
func (a *socketPkgGuardApp) Eval(ctx context.Context, params map[string]any) (sdk.GuardResult, error) {
	args := mapVal(params["args"])
	cmd := firstNonEmpty(strVal(args["command"]), strVal(args["CommandLine"]), strVal(args["cmd"]), strVal(args["script"]))
	intents := parseCommandIntents(cmd, stringSlice(params["tokens"]), strVal(mapVal(params["context"])["cwd"]))
	if len(intents) == 0 { return sdk.GuardResult{}, nil }
	opts, apiKey := parseOptions(mapVal(params["options"])), strings.TrimSpace(os.Getenv("SOCKET_API_KEY"))
	if apiKey == "" { return guardDecision(opts.OnMissingKey, "SOCKET_API_KEY not configured in $DELIVERY_GATE_HOME/.env; add key or disable socket-pkg-guard"), nil }
	best := sdk.GuardResult{}
	for _, it := range intents {
		if res := a.evalIntent(ctx, strVal(params["tool_name"]), it, apiKey, opts); decisionRank(res) > decisionRank(best) { best = res }
		if best.Decision != nil && best.Decision.Action == "deny" { return best, nil }
	}
	return best, nil
}
func (a *socketPkgGuardApp) evalIntent(ctx context.Context, toolName string, it installIntent, apiKey string, opts guardOptions) sdk.GuardResult {
	if !it.WholeProject {
		purls := filterAllowlisted(it.PURLs, opts.AllowlistedPURLs)
		if len(purls) == 0 { return sdk.GuardAllowResult("all packages allowlisted") }
		if key := cacheKeyForPURLs(purls); readCacheHit(a.stateDir, key, opts.CacheTTLSec) { return sdk.GuardAllowResult("Socket.dev cache hit") } else { return a.queryAndDecide(ctx, apiKey, purls, key, opts) }
	}
	if isContainerExec(toolName, it.TargetDir, it.ExplicitDir) { return guardDecision(opts.OnContainerLockfile, "container whole-project install cannot read container lockfile from host; confirm install or set on_container_lockfile") }
	path, isLock := findProjectFile(it.TargetDir, it.Ecosystem, it.ExplicitFile)
	if path == "" { return guardDecision(opts.MissingLockfileAction, fmt.Sprintf("missing lockfile for %s install; transitive deps unverified", it.Ecosystem)) }
	data, err := os.ReadFile(path)
	if err != nil { return guardDecision(opts.MissingLockfileAction, "unable to read project dependency file") }
	if isLock {
		key := sha256Hex(data)
		if readCacheHit(a.stateDir, key, opts.CacheTTLSec) { return sdk.GuardAllowResult("Socket.dev lockfile cache hit") }
		parsed := parseLockfileOrManifest(path, data)
		if len(parsed) == 0 { return guardDecision(opts.OnInfraError, "failed to parse packages from lockfile") }
		purls := filterAllowlisted(parsed, opts.AllowlistedPURLs)
		if len(purls) == 0 { return sdk.GuardAllowResult("all lockfile packages allowlisted") }
		if len(purls) > opts.MaxInlinePackages { return sdk.GuardAskResult(fmt.Sprintf("lockfile has %d packages exceeding max_inline_packages (%d); run delivery-gate app run socket-pkg-guard scan-lockfile", len(purls), opts.MaxInlinePackages)) }
		return a.queryAndDecide(ctx, apiKey, purls, key, opts)
	}
	if purls := filterAllowlisted(parseLockfileOrManifest(path, data), opts.AllowlistedPURLs); len(purls) > 0 {
		if res := a.queryAndDecide(ctx, apiKey, purls, "", opts); res.Decision != nil && res.Decision.Action != "allow" { return res }
	}
	return guardDecision(opts.MissingLockfileAction, fmt.Sprintf("missing lockfile for %s install; direct manifest checked, transitive deps unverified", it.Ecosystem))
}
func (a *socketPkgGuardApp) queryAndDecide(ctx context.Context, apiKey string, purls []string, cacheKey string, opts guardOptions) sdk.GuardResult {
	qCtx, cancel := context.WithTimeout(ctx, time.Duration(opts.InlineTimeoutMs)*time.Millisecond); defer cancel()
	recs, err := querySocketPURLs(qCtx, a.client, a.baseURL, apiKey, purls)
	if err != nil {
		reason := err.Error(); if isTimeoutErr(err) { reason += "; run delivery-gate app run socket-pkg-guard scan-lockfile to warm cache" }
		return guardDecision(opts.OnInfraError, reason)
	}
	action, reason, _ := evaluateAlerts(recs, opts)
	if action == "allow" && cacheKey != "" { writeCleanCache(a.stateDir, cacheKey, len(purls)) }
	return guardDecision(action, reason)
}
func (a *socketPkgGuardApp) handleActionRun(ctx context.Context, params map[string]any) (any, error) {
	action, args, ev := strings.TrimSpace(strVal(params["action"])), stringSlice(params["args"]), mapVal(params["event"])
	if a.stateDir == "" { a.stateDir = strings.TrimSpace(strVal(ev["state_dir"])) }
	optsMap := mapVal(params["options"]); if len(optsMap) == 0 { optsMap = mapVal(ev["options"]) }
	opts, apiKey := parseOptions(optsMap), strings.TrimSpace(os.Getenv("SOCKET_API_KEY"))
	if action == "status" {
		if apiKey == "" { return map[string]any{"ok": true, "present": false, "reachable": false}, nil }
		qCtx, cancel := context.WithTimeout(ctx, 5*time.Second); defer cancel()
		_, err := querySocketBatch(qCtx, a.client, a.baseURL, apiKey, nil)
		return map[string]any{"ok": true, "present": true, "reachable": err == nil}, nil
	}
	if action != "check" && action != "scan-lockfile" { return nil, sdk.ErrInvalidParams("unknown action: " + action) }
	if apiKey == "" { return nil, sdk.NewError("BLOCKED_INFRA", "SOCKET_API_KEY not configured", map[string]any{"missing_env": []string{"SOCKET_API_KEY"}}) }
	qCtx, cancel := context.WithTimeout(ctx, 30*time.Second); defer cancel()
	if action == "check" {
		purls := filterAllowlisted(args, opts.AllowlistedPURLs)
		if len(purls) == 0 { return nil, sdk.ErrBlockedInfra("no packages submitted to Socket for check") }
		recs, err := querySocketPURLs(qCtx, a.client, a.baseURL, apiKey, purls)
		if err != nil { return nil, sdk.ErrBlockedInfra(err.Error()) }
		return actionVerdict(recs, opts), nil
	}
	arg0 := ""; if len(args) > 0 { arg0 = args[0] }
	var allRecs []socketRecord; var keys []struct{ k string; n int }
	files := discoverLockfiles(firstNonEmpty(arg0, strVal(ev["cwd"]), "."))
	if len(files) == 0 { return nil, sdk.ErrBlockedInfra("no lockfiles found at target path") }
	for _, f := range files {
		data, err := os.ReadFile(f); if err != nil { return nil, sdk.ErrBlockedInfra("failed to read lockfile: " + f) }
		if purls := filterAllowlisted(parseLockfileOrManifest(f, data), opts.AllowlistedPURLs); len(purls) > 0 {
			recs, err := querySocketPURLs(qCtx, a.client, a.baseURL, apiKey, purls)
			if err != nil { return nil, sdk.ErrBlockedInfra(err.Error()) }
			allRecs, keys = append(allRecs, recs...), append(keys, struct{ k string; n int }{sha256Hex(data), len(purls)})
		}
	}
	if len(keys) == 0 { return nil, sdk.ErrBlockedInfra("no packages parsed from lockfile") }
	res := actionVerdict(allRecs, opts)
	if res["verdict"] == "OK" { for _, sf := range keys { writeCleanCache(a.stateDir, sf.k, sf.n) } }
	return res, nil
}
func actionVerdict(recs []socketRecord, opts guardOptions) map[string]any {
	action, _, findings := evaluateAlerts(recs, opts)
	if action == "deny" { return map[string]any{"ok": false, "verdict": "FINDINGS", "findings": findings} }
	if action == "ask" { return map[string]any{"ok": true, "verdict": "WARN", "findings": findings} }
	return map[string]any{"ok": true, "verdict": "OK", "findings": []socketFinding{}}
}
func parseOptions(m map[string]any) guardOptions {
	strOpt := func(k, def string, valid ...string) string {
		v := strVal(m[k]); for _, ok := range valid { if v == ok { return v } }; return def
	}
	intOpt := func(k string, def, lo, hi int) int {
		if n, ok := m[k].(int); ok && n >= lo && n <= hi { return n }
		if f, ok := m[k].(float64); ok && int(f) >= lo && int(f) <= hi { return int(f) }
		return def
	}
	o := guardOptions{
		DenyAlertTypes: defaultDenyAlerts, AskAlertTypes: defaultAskAlerts, AllowlistedPURLs: stringSlice(m["allowlisted_purls"]),
		OnMissingKey: strOpt("on_missing_key", "ask", "ask", "deny"), OnInfraError: strOpt("on_infra_error", "ask", "ask", "deny"),
		MissingLockfileAction: strOpt("missing_lockfile_action", "ask", "ask", "deny", "allow"), OnContainerLockfile: strOpt("on_container_lockfile", "ask", "ask", "allow"),
		InlineTimeoutMs: intOpt("inline_timeout_ms", 1800, 500, 3000), MaxInlinePackages: intOpt("max_inline_packages", 250, 25, 500), CacheTTLSec: intOpt("cache_ttl_sec", 900, 0, 3600),
	}
	if v := stringSlice(m["deny_alert_types"]); len(v) > 0 { o.DenyAlertTypes = v }
	if v := stringSlice(m["ask_alert_types"]); len(v) > 0 { o.AskAlertTypes = v }
	return o
}
func filterAllowlisted(purls, allowlist []string) []string {
	if len(allowlist) == 0 { return purls }
	norm := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "%40", "@") }
	allowed := make(map[string]bool, len(allowlist)); for _, a := range allowlist { allowed[norm(a)] = true }
	var out []string; for _, p := range purls { if !allowed[norm(p)] { out = append(out, p) } }; return out
}
func guardDecision(action, reason string) sdk.GuardResult {
	if action == "deny" { return sdk.GuardDenyResult(reason) }
	if action == "ask" { return sdk.GuardAskResult(reason) }
	return sdk.GuardAllowResult(reason)
}
func decisionRank(r sdk.GuardResult) int {
	if r.Decision == nil { return 0 }
	return map[string]int{"allow": 1, "ask": 2, "deny": 3}[r.Decision.Action]
}
func sliceToSet(xs []string) map[string]bool { m := make(map[string]bool, len(xs)); for _, x := range xs { m[x] = true }; return m }
func stringSlice(v any) []string {
	if s, ok := v.([]string); ok { return s }
	if s, ok := v.([]any); ok { out := make([]string, 0, len(s)); for _, it := range s { if str, ok := it.(string); ok { out = append(out, str) } }; return out }
	return nil
}
func mapVal(v any) map[string]any { m, _ := v.(map[string]any); return m }
func strVal(v any) string         { s, _ := v.(string); return s }
func firstNonEmpty(vals ...string) string { for _, v := range vals { if strings.TrimSpace(v) != "" { return v } }; return "" }
func main() { app := newApp(); os.Exit(sdk.RunCLI(app, appMeta(), os.Args[1:], os.Stdin, os.Stdout, serveOptions(app)...)) }
