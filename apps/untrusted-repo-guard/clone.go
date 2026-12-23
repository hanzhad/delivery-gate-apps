package main
import ("bytes"; "context"; "fmt"; "maps"; "os"; "os/exec"; "path/filepath"; "strings"; "time"; "github.com/hanzhad/delivery-gate/sdk")
func (a *untrustedRepoGuardApp) handleActionRun(ctx context.Context, params map[string]any) (any, error) {
	action, event := strings.TrimSpace(asStr(params["action"])), asMap(params["event"])
	opts := map[string]any{}
	maps.Copy(opts, a.defaultOpts)
	maps.Copy(opts, asMap(event["options"]))
	maps.Copy(opts, asMap(params["options"]))
	stateDir := a.resolveStateDir(event)
	switch action {
	case "clone": return a.runClone(ctx, stateDir, params, opts)
	case "scan":
		target, qFlag := parseTargetAndFlag(asStrSlice(params["args"]), asMap(params["params"]), "--quarantine", "quarantine")
		if target == "" { return nil, sdk.ErrInvalidParams("scan requires a target directory") }
		sctx, scancel := context.WithTimeout(ctx, timeoutOpt(opts, "scan_timeout_sec", 30))
		defer scancel()
		res, err := a.scanner(sctx, target, opts)
		if err != nil { return nil, sdk.ErrBlockedInfra(err.Error()) }
		return finalizeScan(stateDir, target, target, "", res, qFlag)
	case "quarantine-list":
		doc, _, err := loadQuarantine(stateDir)
		if err != nil { return nil, sdk.ErrBlockedInfra(err.Error()) }
		return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"ok": true, "entries": sortedQuarantineEntries(doc)}}, nil
	case "unquarantine": return a.runUnquarantine(stateDir, params)
	default: return nil, sdk.ErrInvalidParams(fmt.Sprintf("unknown action %q", action))
	}
}
func (a *untrustedRepoGuardApp) runClone(ctx context.Context, stateDir string, params, opts map[string]any) (sdk.HookOutcome, error) {
	args, pMap := asStrSlice(params["args"]), asMap(params["params"])
	urlStr, dest := asStr(pMap["url"]), asStr(pMap["dest"])
	if len(args) > 0 { urlStr = firstNonEmpty(args[0], urlStr) }
	if len(args) > 1 { dest = firstNonEmpty(args[1], dest) }
	if err := validateCloneInputs(urlStr, dest); err != nil { return sdk.HookOutcome{}, sdk.ErrInvalidParams(err.Error()) }
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil { return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error()) }
	stageDir, err := os.MkdirTemp(parent, ".untrusted-clone-*")
	if err != nil { return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error()) }
	cleanupStage := true
	defer func() { if cleanupStage { _ = os.RemoveAll(stageDir) } }()
	_ = os.Chmod(stageDir, 0o700)
	cctx, cancel := context.WithTimeout(ctx, timeoutOpt(opts, "clone_timeout_sec", 120))
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", "-c", "protocol.ext.allow=never", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.sshCommand=false", "-c", "core.symlinks=false", "clone", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.sshCommand=false", "--no-recurse-submodules", "--", urlStr, stageDir)
	cmd.Env = sanitizedGitEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil { return sdk.HookOutcome{}, sdk.ErrBlockedInfra(fmt.Sprintf("git clone failed: %v (%s)", err, strings.TrimSpace(stderr.String()))) }
	sctx, scancel := context.WithTimeout(ctx, timeoutOpt(opts, "scan_timeout_sec", 30))
	defer scancel()
	res, err := a.scanner(sctx, stageDir, opts)
	if err != nil { return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error()) }
	if w, ok := detectLocalGitVersionAdvisory(ctx); ok { res.Warnings = append(res.Warnings, w) }
	out, err := finalizeScan(stateDir, stageDir, dest, urlStr, res, boolOpt(opts, "quarantine_on_suspicious", true))
	if err != nil { return sdk.HookOutcome{}, err }
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		if q, _ := out.Extra["quarantined"].(bool); q { _, _ = removeQuarantineEntry(stateDir, dest) }
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	if err := os.Rename(stageDir, dest); err != nil {
		if q, _ := out.Extra["quarantined"].(bool); q { _, _ = removeQuarantineEntry(stateDir, dest) }
		return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error())
	}
	cleanupStage = false
	return out, nil
}
func finalizeScan(stateDir, chmodRoot, target, urlStr string, res scanResult, shouldQuarantine bool) (sdk.HookOutcome, error) {
	if res.Findings == nil { res.Findings = []scanFinding{} }
	if res.Status == "CLEAN" {
		extra := map[string]any{"ok": true, "status": "CLEAN", "path": target, "quarantined": false, "findings": res.Findings}
		if len(res.Warnings) > 0 { extra["warnings"] = res.Warnings }
		return sdk.HookOutcome{Decision: "continue", Reason: "clean", Extra: extra}, nil
	}
	quarantined := false
	if shouldQuarantine {
		if err := quarantineTarget(stateDir, chmodRoot, target, urlStr, res); err != nil { return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error()) }
		quarantined = true
	}
	reason := fmt.Sprintf("suspicious repository detected (%d findings)", len(res.Findings))
	extra := map[string]any{"ok": false, "status": res.Status, "path": target, "quarantined": quarantined, "findings": res.Findings, "reason": reason}
	if len(res.Warnings) > 0 { extra["warnings"] = res.Warnings }
	return sdk.HookOutcome{Decision: "tighten", Reason: reason, Extra: extra}, nil
}
func (a *untrustedRepoGuardApp) runUnquarantine(stateDir string, params map[string]any) (sdk.HookOutcome, error) {
	target, confirm := parseTargetAndFlag(asStrSlice(params["args"]), asMap(params["params"]), "--confirm-owner", "confirm_owner")
	if !confirm { return sdk.HookOutcome{}, sdk.ErrPermissionDenied("unquarantine requires --confirm-owner") }
	if target == "" { return sdk.HookOutcome{}, sdk.ErrInvalidParams("unquarantine requires a target path") }
	removed, err := removeQuarantineEntry(stateDir, target)
	if err != nil { return sdk.HookOutcome{}, sdk.ErrBlockedInfra(err.Error()) }
	return sdk.HookOutcome{Decision: "continue", Extra: map[string]any{"ok": true, "path": target, "removed": removed}}, nil
}
func parseTargetAndFlag(args []string, pMap map[string]any, cliFlag, paramKey string) (string, bool) {
	flagVal, target := boolOpt(pMap, paramKey, false), strings.TrimSpace(asStr(pMap["path"]))
	for _, a := range args {
		if a == cliFlag { flagVal = true } else if target == "" && !strings.HasPrefix(a, "-") { target = a }
	}
	return target, flagVal
}
func validateCloneInputs(urlStr, dest string) error {
	low := strings.ToLower(urlStr)
	if urlStr == "" || dest == "" || strings.HasPrefix(urlStr, "-") || strings.HasPrefix(low, "ext::") || strings.HasPrefix(low, "fd::") {
		return fmt.Errorf("invalid clone args")
	}
	for _, seg := range strings.Split(filepath.ToSlash(dest), "/") { if seg == ".." { return fmt.Errorf("path traversal forbidden") } }
	if info, err := os.Stat(dest); err == nil {
		if entries, err := os.ReadDir(dest); !info.IsDir() || err != nil || len(entries) > 0 { return fmt.Errorf("destination exists and is not empty") }
	}
	return nil
}
func sanitizedGitEnv() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1", "SSH_AUTH_SOCK="}
	for _, kv := range [][2]string{{"PATH", os.Getenv("PATH")}, {"HOME", os.Getenv("HOME")}, {"USERPROFILE", os.Getenv("USERPROFILE")}, {"TEMP", os.Getenv("TEMP")}, {"TMP", os.Getenv("TMP")}, {"TMPDIR", os.Getenv("TMPDIR")}, {"SYSTEMROOT", os.Getenv("SYSTEMROOT")}, {"WINDIR", os.Getenv("WINDIR")}, {"COMSPEC", os.Getenv("COMSPEC")}, {"PATHEXT", os.Getenv("PATHEXT")}, {"APPDATA", os.Getenv("APPDATA")}, {"LOCALAPPDATA", os.Getenv("LOCALAPPDATA")}} { if kv[1] != "" { env = append(env, kv[0]+"="+kv[1]) } }
	return env
}
func timeoutOpt(opts map[string]any, key string, defSec int) time.Duration {
	if n, ok := opts[key].(int); ok && n > 0 { return time.Duration(n) * time.Second }
	if f, ok := opts[key].(float64); ok && int(f) > 0 { return time.Duration(int(f)) * time.Second }
	return time.Duration(defSec) * time.Second
}

func detectLocalGitVersionAdvisory(ctx context.Context) (scanFinding, bool) {
	vctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(vctx, "git", "--version")
	cmd.Env = sanitizedGitEnv()
	out, err := cmd.Output()
	if err != nil { return scanFinding{}, false }
	return checkGitVersionAdvisory(string(out))
}
