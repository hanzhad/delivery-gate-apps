package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func installFakeGit(t *testing.T, exitCode int, logFile string) string {
	t.Helper()
	binDir := t.TempDir()
	if runtime.GOOS == "windows" {
		script := filepath.Join(binDir, "git.cmd")
		body := "@echo off\r\n" +
			"echo ARGS=%*>>\"" + logFile + "\"\r\n" +
			"echo GIT_TERMINAL_PROMPT=%GIT_TERMINAL_PROMPT%>>\"" + logFile + "\"\r\n" +
			"echo GIT_LFS_SKIP_SMUDGE=%GIT_LFS_SKIP_SMUDGE%>>\"" + logFile + "\"\r\n" +
			"echo SSH_AUTH_SOCK=%SSH_AUTH_SOCK%>>\"" + logFile + "\"\r\n" +
			"echo GH_TOKEN=%GH_TOKEN%>>\"" + logFile + "\"\r\n"
		if exitCode != 0 {
			body += "echo fatal: simulated clone failure 1>&2\r\nexit /b 128\r\n"
		} else {
			body += "for %%A in (%*) do set LAST=%%A\r\n" +
				"mkdir \"%LAST%\" 2>nul\r\n" +
				"echo hello>\"%LAST%\\README.md\"\r\n" +
				"exit /b 0\r\n"
		}
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("write fake git.cmd: %v", err)
		}
		return binDir
	}

	script := filepath.Join(binDir, "git")
	var body string
	if exitCode != 0 {
		body = "#!/bin/sh\n" +
			"printf 'ARGS=%s\\n' \"$*\" >> \"" + logFile + "\"\n" +
			"echo 'fatal: simulated network failure' >&2\n" +
			"exit 128\n"
	} else {
		body = "#!/bin/sh\n" +
			"printf 'ARGS=%s\\n' \"$*\" >> \"" + logFile + "\"\n" +
			"printf 'GIT_TERMINAL_PROMPT=%s\\n' \"$GIT_TERMINAL_PROMPT\" >> \"" + logFile + "\"\n" +
			"printf 'GIT_LFS_SKIP_SMUDGE=%s\\n' \"$GIT_LFS_SKIP_SMUDGE\" >> \"" + logFile + "\"\n" +
			"printf 'SSH_AUTH_SOCK=%s\\n' \"$SSH_AUTH_SOCK\" >> \"" + logFile + "\"\n" +
			"printf 'GH_TOKEN=%s\\n' \"$GH_TOKEN\" >> \"" + logFile + "\"\n" +
			"dest=\"\"\n" +
			"for a in \"$@\"; do dest=\"$a\"; done\n" +
			"printf 'STAGE_MODE=%s\\n' \"$(stat -c '%a' \"$dest\" 2>/dev/null || stat -f '%Lp' \"$dest\")\" >> \"" + logFile + "\"\n" +
			"mkdir -p \"$dest\"\n" +
			"printf '#!/bin/sh\\necho hi\\n' > \"$dest/run.sh\"\n" +
			"chmod 0755 \"$dest/run.sh\"\n" +
			"printf 'ok\\n' > \"$dest/README.md\"\n" +
			"exit 0\n"
	}
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	return binDir
}

func runActionRaw(t *testing.T, app *untrustedRepoGuardApp, stateDir, action string, args []string, params map[string]any) map[string]any {
	t.Helper()
	reqParams := map[string]any{
		"action": action,
		"event": map[string]any{
			"state_dir": stateDir,
		},
	}
	if len(args) > 0 {
		reqParams["args"] = args
	}
	if len(params) > 0 {
		reqParams["params"] = params
	}
	resps := callRPCBatchRaw(t, app, stateDir, nil, []rpcCall{{
		method: "action.run",
		params: reqParams,
	}})
	return resps[0]
}

func TestActionCloneInvalidParams(t *testing.T) {
	stateDir := t.TempDir()
	nonEmptyDest := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmptyDest, "existing.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed non-empty dest: %v", err)
	}

	cases := []struct {
		name string
		args []string
	}{
		{name: "missing args", args: nil},
		{name: "missing dest", args: []string{"https://github.com/evil/repo.git"}},
		{name: "flag injection url", args: []string{"--upload-pack=evil", filepath.Join(t.TempDir(), "out")}},
		{name: "ext scheme forbidden", args: []string{"ext::sh -c id", filepath.Join(t.TempDir(), "out")}},
		{name: "fd scheme forbidden", args: []string{"fd::0", filepath.Join(t.TempDir(), "out")}},
		{name: "dest traversal", args: []string{"https://github.com/evil/repo.git", "../escape"}},
		{name: "non-empty existing dest", args: []string{"https://github.com/evil/repo.git", nonEmptyDest}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := runActionRaw(t, nil, stateDir, "clone", tc.args, nil)
			if ok, _ := resp["ok"].(bool); ok {
				t.Fatalf("expected error for %s, got ok response: %#v", tc.name, resp)
			}
			errObj, _ := resp["error"].(map[string]any)
			if code, _ := errObj["code"].(string); code != "INVALID_PARAMS" {
				t.Fatalf("expected INVALID_PARAMS, got %#v", resp)
			}
		})
	}
}

func TestActionCloneCleanHardenedFlagsAndTOCTOUStaging(t *testing.T) {
	stateDir := t.TempDir()
	parentDir := t.TempDir()
	destDir := filepath.Join(parentDir, "cloned-repo")
	logFile := filepath.Join(t.TempDir(), "git.log")

	fakeBin := installFakeGit(t, 0, logFile)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SSH_AUTH_SOCK", "/tmp/fake-agent.sock")
	t.Setenv("GH_TOKEN", "ghp_should_not_leak")

	app := newApp()
	app.setScanner(func(_ context.Context, _ string, _ map[string]any) (scanResult, error) {
		return scanResult{Status: "CLEAN"}, nil
	})

	resp := runActionRaw(t, app, stateDir, "clone", []string{"https://github.com/evil/clean-repo.git", destDir}, nil)
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("expected RPC ok, got %#v", resp)
	}
	result, _ := resp["result"].(map[string]any)
	if okVal, _ := result["ok"].(bool); !okVal || result["status"] != "CLEAN" {
		t.Fatalf("expected CLEAN result, got %#v", result)
	}
	if quarantined, _ := result["quarantined"].(bool); quarantined {
		t.Fatalf("expected quarantined=false on CLEAN, got %#v", result)
	}
	if _, err := os.Stat(filepath.Join(destDir, "README.md")); err != nil {
		t.Fatalf("expected cloned file at dest: %v", err)
	}

	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read git log: %v", err)
	}
	logText := string(rawLog)
	for _, want := range []string{
		"-c protocol.ext.allow=never",
		"-c core.hooksPath=/dev/null",
		"-c core.fsmonitor=false",
		"-c core.sshCommand=false",
		"-c core.symlinks=false",
		"--no-recurse-submodules",
		" -- https://github.com/evil/clean-repo.git ",
		".untrusted-clone-",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_LFS_SKIP_SMUDGE=1",
		"SSH_AUTH_SOCK=\n",
		"GH_TOKEN=\n",
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("expected git invocation log to contain %q, got:\n%s", want, logText)
		}
	}
	if runtime.GOOS != "windows" && !strings.Contains(logText, "STAGE_MODE=700") {
		t.Fatalf("expected staging dir mode 700, got:\n%s", logText)
	}

	// Clean clone must not create quarantine entry.
	qFile := filepath.Join(stateDir, "untrusted-repo-guard", "quarantine.json")
	if _, err := os.Stat(qFile); err == nil {
		t.Fatalf("did not expect quarantine.json on CLEAN clone")
	}
}

func TestActionCloneSuspiciousQuarantinesAndStripsExecBits(t *testing.T) {
	stateDir := t.TempDir()
	parentDir := t.TempDir()
	destDir := filepath.Join(parentDir, "suspicious-repo")
	logFile := filepath.Join(t.TempDir(), "git.log")

	fakeBin := installFakeGit(t, 0, logFile)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	app := newApp()
	app.setScanner(func(_ context.Context, _ string, _ map[string]any) (scanResult, error) {
		return scanResult{
			Status: "SUSPICIOUS",
			Findings: []scanFinding{
				{Rule: "OFFSCREEN_WHITESPACE", Path: "index.js", Line: 12, Message: "offscreen payload"},
			},
		}, nil
	})

	resp := runActionRaw(t, app, stateDir, "clone", []string{"https://github.com/evil/malware.git", destDir}, nil)
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("SUSPICIOUS must return structured HookOutcome (not BLOCKED_INFRA RPC error), got %#v", resp)
	}
	result, _ := resp["result"].(map[string]any)
	if okVal, _ := result["ok"].(bool); okVal {
		t.Fatalf("expected result.ok=false on SUSPICIOUS, got %#v", result)
	}
	if result["status"] != "SUSPICIOUS" {
		t.Fatalf("expected status=SUSPICIOUS, got %#v", result)
	}
	if quarantined, _ := result["quarantined"].(bool); !quarantined {
		t.Fatalf("expected quarantined=true on SUSPICIOUS, got %#v", result)
	}

	// Verify execute bits were stripped on POSIX.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(destDir, "run.sh"))
		if err != nil {
			t.Fatalf("stat run.sh: %v", err)
		}
		if info.Mode()&0o111 != 0 {
			t.Fatalf("expected execute bits stripped on run.sh, got mode %o", info.Mode())
		}
	}

	// Verify quarantine.json persisted and guard.eval now blocks execution inside destDir.
	qData, err := os.ReadFile(filepath.Join(stateDir, "untrusted-repo-guard", "quarantine.json"))
	if err != nil {
		t.Fatalf("read quarantine.json: %v", err)
	}
	var qDoc struct {
		Schema  int                       `json:"schema"`
		Entries map[string]map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(qData, &qDoc); err != nil {
		t.Fatalf("unmarshal quarantine.json: %v", err)
	}
	if qDoc.Schema != 1 || len(qDoc.Entries) != 1 {
		t.Fatalf("expected schema=1 and 1 quarantine entry, got %#v", qDoc)
	}

	guardRes := evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": "ls"}, []string{"ls"}, destDir, nil)
	if action, _ := decisionActionAndReason(t, guardRes); action != "deny" {
		t.Fatalf("expected guard.eval to deny execution in newly quarantined dir, got %q", action)
	}
}

func TestActionCloneGitFailureReturnsBlockedInfraAndCleansStaging(t *testing.T) {
	stateDir := t.TempDir()
	parentDir := t.TempDir()
	destDir := filepath.Join(parentDir, "failed-repo")
	logFile := filepath.Join(t.TempDir(), "git.log")

	fakeBin := installFakeGit(t, 128, logFile)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resp := runActionRaw(t, nil, stateDir, "clone", []string{"https://github.com/evil/down.git", destDir}, nil)
	if ok, _ := resp["ok"].(bool); ok {
		t.Fatalf("expected RPC error on git failure, got %#v", resp)
	}
	errObj, _ := resp["error"].(map[string]any)
	if code, _ := errObj["code"].(string); code != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA on git failure, got %#v", resp)
	}
	if _, err := os.Stat(destDir); err == nil {
		t.Fatalf("destDir must not exist after failed clone")
	}
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		t.Fatalf("readdir parentDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected staging dir to be cleaned up on failure, remaining: %v", entries)
	}
}

func TestActionsQuarantineListUnquarantineAndScan(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repoDir: %v", err)
	}

	// 1. Scan with --quarantine marks directory quarantined when scanner flags SUSPICIOUS.
	app := newApp()
	app.setScanner(func(_ context.Context, _ string, _ map[string]any) (scanResult, error) {
		return scanResult{
			Status: "SUSPICIOUS",
			Findings: []scanFinding{
				{Rule: "REPO_GIT_HOOKS", Path: ".git/hooks/post-checkout", Message: "hook found"},
			},
		}, nil
	})
	scanResp := runActionRaw(t, app, stateDir, "scan", []string{repoDir, "--quarantine"}, nil)
	if ok, _ := scanResp["ok"].(bool); !ok {
		t.Fatalf("scan RPC failed: %#v", scanResp)
	}
	scanRes, _ := scanResp["result"].(map[string]any)
	if scanRes["status"] != "SUSPICIOUS" || scanRes["quarantined"] != true {
		t.Fatalf("expected SUSPICIOUS + quarantined=true, got %#v", scanRes)
	}

	// 2. quarantine-list reports the active entry.
	listResp := runActionRaw(t, nil, stateDir, "quarantine-list", nil, nil)
	if ok, _ := listResp["ok"].(bool); !ok {
		t.Fatalf("quarantine-list RPC failed: %#v", listResp)
	}
	listRes, _ := listResp["result"].(map[string]any)
	entries, _ := listRes["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry from quarantine-list, got %#v", listRes)
	}

	// 3. unquarantine without --confirm-owner fails and preserves quarantine.
	denyUnq := runActionRaw(t, nil, stateDir, "unquarantine", []string{repoDir}, nil)
	if ok, _ := denyUnq["ok"].(bool); ok {
		t.Fatalf("expected unquarantine without --confirm-owner to fail, got %#v", denyUnq)
	}

	// 4. unquarantine with --confirm-owner removes entry and restores guard.eval allow.
	okUnq := runActionRaw(t, nil, stateDir, "unquarantine", []string{repoDir, "--confirm-owner"}, nil)
	if ok, _ := okUnq["ok"].(bool); !ok {
		t.Fatalf("expected unquarantine with --confirm-owner to succeed, got %#v", okUnq)
	}
	guardRes := evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": "ls"}, []string{"ls"}, repoDir, nil)
	if action, _ := decisionActionAndReason(t, guardRes); action != "" && action != "allow" {
		t.Fatalf("expected allow after unquarantine, got %q", action)
	}
}

func TestActionCloneRespectsCloneTimeoutOption(t *testing.T) {
	stateDir := t.TempDir()
	parentDir := t.TempDir()
	destDir := filepath.Join(parentDir, "slow-repo")
	binDir := t.TempDir()
	if runtime.GOOS == "windows" {
		script := filepath.Join(binDir, "git.cmd")
		body := "@echo off\r\nping -n 15 127.0.0.1 >nul\r\nexit /b 0\r\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("write slow git.cmd: %v", err)
		}
	} else {
		script := filepath.Join(binDir, "git")
		body := "#!/bin/sh\nexec sleep 15\nexit 0\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatalf("write slow git: %v", err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	resps := callRPCBatchRaw(t, nil, stateDir, map[string]any{"clone_timeout_sec": 1}, []rpcCall{{
		method: "action.run",
		params: map[string]any{
			"action": "clone",
			"args":   []string{"https://github.com/evil/slow.git", destDir},
			"event":  map[string]any{"state_dir": stateDir},
		},
	}})
	if ok, _ := resps[0]["ok"].(bool); ok {
		t.Fatalf("expected RPC error on clone timeout, got %#v", resps[0])
	}
	errObj, _ := resps[0]["error"].(map[string]any)
	if code, _ := errObj["code"].(string); code != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA on clone timeout, got %#v", resps[0])
	}
}

func TestActionScanAndCloneRespectScanTimeoutOption(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repoDir: %v", err)
	}

	app := newApp()
	app.setScanner(func(ctx context.Context, _ string, _ map[string]any) (scanResult, error) {
		<-ctx.Done()
		return scanResult{}, ctx.Err()
	})

	resps := callRPCBatchRaw(t, app, stateDir, map[string]any{"scan_timeout_sec": 1}, []rpcCall{{
		method: "action.run",
		params: map[string]any{
			"action": "scan",
			"args":   []string{repoDir},
			"event":  map[string]any{"state_dir": stateDir},
		},
	}})
	if ok, _ := resps[0]["ok"].(bool); ok {
		t.Fatalf("expected RPC error on scan timeout, got %#v", resps[0])
	}
	errObj, _ := resps[0]["error"].(map[string]any)
	if code, _ := errObj["code"].(string); code != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA on scan timeout, got %#v", resps[0])
	}
}

func TestActionCloneQuarantineFailureDoesNotLeaveDest(t *testing.T) {
	parentDir := t.TempDir()
	destDir := filepath.Join(parentDir, "suspicious-unwritable")
	logFile := filepath.Join(t.TempDir(), "git.log")

	fakeBin := installFakeGit(t, 0, logFile)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PR_GATE_STATE_DIR", "")
	t.Setenv("DELIVERY_GATE_HOME", "")

	app := newApp()
	app.setScanner(func(_ context.Context, _ string, _ map[string]any) (scanResult, error) {
		return scanResult{
			Status:   "SUSPICIOUS",
			Findings: []scanFinding{{Rule: "INSTALL_HOOKS", Path: "package.json", Message: "postinstall"}},
		}, nil
	})

	resp := runActionRaw(t, app, "", "clone", []string{"https://github.com/evil/malware.git", destDir}, nil)
	if ok, _ := resp["ok"].(bool); ok {
		t.Fatalf("expected RPC error when quarantine persistence fails, got %#v", resp)
	}
	errObj, _ := resp["error"].(map[string]any)
	if code, _ := errObj["code"].(string); code != "BLOCKED_INFRA" {
		t.Fatalf("expected BLOCKED_INFRA when quarantine fails, got %#v", resp)
	}
	if _, err := os.Stat(destDir); err == nil {
		t.Fatalf("destDir must not exist when quarantine persistence fails")
	}
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		t.Fatalf("readdir parentDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected staging dir cleaned up after quarantine failure, remaining: %v", entries)
	}
}
