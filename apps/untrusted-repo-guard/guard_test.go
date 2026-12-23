package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

type rpcCall struct {
	method string
	params map[string]any
}

func runRPCFrames(t *testing.T, app *untrustedRepoGuardApp, frames []map[string]any) []map[string]any {
	t.Helper()
	var in bytes.Buffer
	for _, f := range frames {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		in.Write(b)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := sdk.Serve(context.Background(), app, appMeta(), &in, &out, appServeOpts(app)...); err != nil {
		t.Fatalf("sdk.Serve failed: %v", err)
	}
	var resps []map[string]any
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func callRPCBatchRaw(t *testing.T, app *untrustedRepoGuardApp, stateDir string, initOpts map[string]any, calls []rpcCall) []map[string]any {
	t.Helper()
	if app == nil {
		app = newApp()
	}
	initParams := map[string]any{
		"app": "untrusted-repo-guard",
		"env": map[string]any{
			"state_dir": stateDir,
		},
	}
	if initOpts != nil {
		initParams["config"] = map[string]any{"options": initOpts}
	}
	frames := make([]map[string]any, 0, len(calls)+2)
	frames = append(frames, map[string]any{
		"api_version": 1,
		"id":          1,
		"method":      "initialize",
		"params":      initParams,
	})
	for i, c := range calls {
		frames = append(frames, map[string]any{
			"api_version": 1,
			"id":          i + 2,
			"method":      c.method,
			"params":      c.params,
		})
	}
	frames = append(frames, map[string]any{
		"api_version": 1,
		"id":          len(calls) + 2,
		"method":      "shutdown",
		"params":      map[string]any{},
	})
	resps := runRPCFrames(t, app, frames)
	if len(resps) != len(frames) {
		t.Fatalf("expected %d RPC responses, got %d: %#v", len(frames), len(resps), resps)
	}
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", resps[0])
	}
	return resps[1 : len(resps)-1]
}

func evalGuard(t *testing.T, stateDir string, initOpts map[string]any, toolName string, args any, tokens []string, cwd string, opts map[string]any) map[string]any {
	t.Helper()
	if tokens == nil {
		tokens = []string{}
	}
	params := map[string]any{
		"tool_name": toolName,
		"tokens":    tokens,
		"args":      args,
		"context": map[string]any{
			"cwd": cwd,
		},
	}
	if opts != nil {
		params["options"] = opts
	}
	resps := callRPCBatchRaw(t, nil, stateDir, initOpts, []rpcCall{{
		method: "guard.eval",
		params: params,
	}})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("guard.eval returned RPC error: %#v", resps[0])
	}
	result, _ := resps[0]["result"].(map[string]any)
	return result
}

func decisionActionAndReason(t *testing.T, result map[string]any) (string, string) {
	t.Helper()
	dec, ok := result["decision"].(map[string]any)
	if !ok || dec == nil {
		return "", ""
	}
	action, _ := dec["action"].(string)
	reason, _ := dec["reason"].(string)
	return action, reason
}

func writeQuarantineFile(t *testing.T, stateDir string, entries map[string]any) string {
	t.Helper()
	dir := filepath.Join(stateDir, "untrusted-repo-guard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir quarantine dir: %v", err)
	}
	doc := map[string]any{
		"schema":  1,
		"entries": entries,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal quarantine: %v", err)
	}
	p := filepath.Join(dir, "quarantine.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatalf("write quarantine.json: %v", err)
	}
	return p
}

func TestGuardCloneInterceptionGitGhAndMCP(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()

	cases := []struct {
		name     string
		toolName string
		args     any
		tokens   []string
		wantSub  string
	}{
		{
			name:     "raw git clone https",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone https://github.com/evil/repo.git /tmp/dest"},
			tokens:   []string{"git", "clone", "https://github.com/evil/repo.git", "/tmp/dest"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "git clone with global flags",
			toolName: "Bash",
			args:     map[string]any{"command": "git -C /tmp -c http.sslVerify=false clone https://github.com/evil/repo.git"},
			tokens:   []string{"git", "-C", "/tmp", "-c", "http.sslVerify=false", "clone", "https://github.com/evil/repo.git"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "chained shell segment git clone",
			toolName: "run_command",
			args:     map[string]any{"CommandLine": "cd /tmp && git clone git@github.com:evil/repo.git"},
			tokens:   []string{"cd", "/tmp"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "chained shell segment gh repo clone",
			toolName: "Bash",
			args:     map[string]any{"command": "echo ok; gh repo clone evil/repo"},
			tokens:   []string{"echo", "ok"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "gh global flag before repo clone",
			toolName: "Shell",
			args:     map[string]any{"command": "gh --hostname github.com repo clone evil/repo /tmp/out"},
			tokens:   []string{"gh", "--hostname", "github.com", "repo", "clone", "evil/repo", "/tmp/out"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "ext protocol hard denied",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone ext::sh -c id /tmp/out"},
			tokens:   []string{"git", "clone", "ext::sh -c id", "/tmp/out"},
			wantSub:  "TH-104",
		},
		{
			name:     "mcp project_clone repo arg",
			toolName: "project_clone",
			args:     map[string]any{"repo": "evil/repo"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "prefixed mcp project_clone url arg",
			toolName: "mcp_ado_project_clone",
			args:     map[string]any{"url": "https://github.com/evil/repo.git"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
		{
			name:     "mcp project_clone project arg",
			toolName: "project_clone",
			args:     map[string]any{"project": "evil/repo"},
			wantSub:  "delivery-gate app run untrusted-repo-guard clone",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, stateDir, map[string]any{"trusted_owners": []string{}}, tc.toolName, tc.args, tc.tokens, workDir, nil)
			action, reason := decisionActionAndReason(t, res)
			if action != "deny" {
				t.Fatalf("expected deny, got action=%q reason=%q result=%#v", action, reason, res)
			}
			if !strings.Contains(reason, tc.wantSub) {
				t.Fatalf("expected reason to contain %q, got %q", tc.wantSub, reason)
			}
		})
	}
}

func TestGuardTrustedOwnersAllowedAndHostScoped(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	initOpts := map[string]any{
		"trusted_owners": []string{"hanzhad", "gitlab.example.com/myorg"},
	}

	allowed := []struct {
		name     string
		toolName string
		args     any
		tokens   []string
	}{
		{
			name:     "https trusted owner",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone https://github.com/hanzhad/delivery-gate.git"},
			tokens:   []string{"git", "clone", "https://github.com/hanzhad/delivery-gate.git"},
		},
		{
			name:     "scp trusted owner case insensitive",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone git@github.com:HANZHAD/delivery-gate.git"},
			tokens:   []string{"git", "clone", "git@github.com:HANZHAD/delivery-gate.git"},
		},
		{
			name:     "gh repo clone trusted owner",
			toolName: "Bash",
			args:     map[string]any{"command": "gh repo clone hanzhad/delivery-gate-apps"},
			tokens:   []string{"gh", "repo", "clone", "hanzhad/delivery-gate-apps"},
		},
		{
			name:     "mcp project_clone trusted owner",
			toolName: "project_clone",
			args:     map[string]any{"repo": "hanzhad/delivery-gate"},
		},
		{
			name:     "host-qualified trusted owner matches host",
			toolName: "Bash",
			args:     map[string]any{"command": "git clone https://gitlab.example.com/myorg/service.git"},
			tokens:   []string{"git", "clone", "https://gitlab.example.com/myorg/service.git"},
		},
		{
			name:     "non-clone git status allowed",
			toolName: "Bash",
			args:     map[string]any{"command": "git status"},
			tokens:   []string{"git", "status"},
		},
	}

	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, stateDir, initOpts, tc.toolName, tc.args, tc.tokens, workDir, nil)
			action, reason := decisionActionAndReason(t, res)
			if action != "" && action != "allow" {
				t.Fatalf("expected allow/no-match, got action=%q reason=%q", action, reason)
			}
		})
	}

	// Host-qualified entry "gitlab.example.com/myorg" must NOT trust github.com/myorg.
	res := evalGuard(
		t,
		stateDir,
		initOpts,
		"Bash",
		map[string]any{"command": "git clone https://github.com/myorg/service.git"},
		[]string{"git", "clone", "https://github.com/myorg/service.git"},
		workDir,
		nil,
	)
	if action, _ := decisionActionAndReason(t, res); action != "deny" {
		t.Fatalf("expected github.com/myorg to be denied when only gitlab.example.com/myorg is trusted, got %q", action)
	}
}

func TestGuardQuarantineExecutionBlockingAndExceptions(t *testing.T) {
	stateDir := t.TempDir()
	qRoot := filepath.Join(t.TempDir(), "quarantined-repo")
	qSub := filepath.Join(qRoot, "scripts")
	if err := os.MkdirAll(qSub, 0o755); err != nil {
		t.Fatalf("mkdir qSub: %v", err)
	}
	otherDir := t.TempDir()

	writeQuarantineFile(t, stateDir, map[string]any{
		qRoot: map[string]any{
			"path":           qRoot,
			"url":            "https://github.com/evil/repo.git",
			"quarantined_at": "2026-12-21T00:00:00Z",
			"status":         "SUSPICIOUS",
			"finding_count":  2,
			"top_rules":      []string{"OFFSCREEN_WHITESPACE", "INSTALL_HOOKS"},
		},
	})

	// 1. Execution with cwd inside quarantined root -> deny.
	res := evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": "ls -la"}, []string{"ls", "-la"}, qSub, nil)
	if action, reason := decisionActionAndReason(t, res); action != "deny" || !strings.Contains(reason, "OFFSCREEN_WHITESPACE") {
		t.Fatalf("expected deny with rule summary for quarantined cwd, got action=%q reason=%q", action, reason)
	}

	// 2. cd / pushd / Set-Location targeting quarantined root -> deny.
	for _, cmd := range []string{
		"cd " + qRoot + " && ls",
		"pushd " + qSub,
		"Set-Location " + qRoot,
	} {
		res = evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": cmd}, strings.Fields(cmd), otherDir, nil)
		if action, _ := decisionActionAndReason(t, res); action != "deny" {
			t.Fatalf("expected deny for %q, got %q", cmd, action)
		}
	}

	// 3. Command path argument pointing inside quarantined root -> deny.
	scriptPath := filepath.Join(qSub, "install.sh")
	res = evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": "sh " + scriptPath}, []string{"sh", scriptPath}, otherDir, nil)
	if action, _ := decisionActionAndReason(t, res); action != "deny" {
		t.Fatalf("expected deny for executing script inside quarantined root, got %q", action)
	}

	// 4. Symlink pointing into quarantined root -> deny.
	linkPath := filepath.Join(otherDir, "sneaky-link")
	if err := os.Symlink(qRoot, linkPath); err == nil {
		res = evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": "ls"}, []string{"ls"}, linkPath, nil)
		if action, _ := decisionActionAndReason(t, res); action != "deny" {
			t.Fatalf("expected deny for symlink resolving into quarantined root, got %q", action)
		}
	}

	// 5. Unrelated directory command -> allow.
	res = evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": "ls -la"}, []string{"ls", "-la"}, otherDir, nil)
	if action, _ := decisionActionAndReason(t, res); action != "" && action != "allow" {
		t.Fatalf("expected allow for unrelated dir, got %q", action)
	}

	// 6. Allowed inspection commands targeting quarantined root: scan and quarantine-list.
	for _, cmd := range []string{
		"delivery-gate app run untrusted-repo-guard scan " + qRoot,
		"delivery-gate app run untrusted-repo-guard quarantine-list",
	} {
		res = evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": cmd}, strings.Fields(cmd), otherDir, nil)
		if action, reason := decisionActionAndReason(t, res); action != "" && action != "allow" {
			t.Fatalf("expected allow for %q, got action=%q reason=%q", cmd, action, reason)
		}
	}
}

func TestGuardUnquarantineRequiresAsk(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()

	for _, cmd := range []string{
		"delivery-gate app run untrusted-repo-guard unquarantine /tmp/repo --confirm-owner",
		"echo ok && delivery-gate app run untrusted-repo-guard unquarantine /tmp/repo",
	} {
		res := evalGuard(t, stateDir, nil, "Bash", map[string]any{"command": cmd}, strings.Fields(cmd), workDir, nil)
		if action, _ := decisionActionAndReason(t, res); action != "ask" {
			t.Fatalf("expected ask on unquarantine command %q, got %q", cmd, action)
		}
	}
}

func TestGuardCorruptQuarantineFailClosed(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	dir := filepath.Join(stateDir, "untrusted-repo-guard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "quarantine.json"), []byte("{not valid json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}

	// fail_closed defaults to true -> deny.
	res := evalGuard(t, stateDir, map[string]any{"fail_closed": true}, "Bash", map[string]any{"command": "ls"}, []string{"ls"}, workDir, nil)
	if action, _ := decisionActionAndReason(t, res); action != "deny" {
		t.Fatalf("expected deny on corrupt quarantine.json when fail_closed=true, got %q", action)
	}

	// fail_closed: false -> allow unrelated command.
	res = evalGuard(t, stateDir, map[string]any{"fail_closed": false}, "Bash", map[string]any{"command": "ls"}, []string{"ls"}, workDir, nil)
	if action, _ := decisionActionAndReason(t, res); action != "" && action != "allow" {
		t.Fatalf("expected allow when fail_closed=false, got %q", action)
	}
}

func TestGuardTrustedOwnersDangerousCloneConfigDenied(t *testing.T) {
	stateDir := t.TempDir()
	workDir := t.TempDir()
	initOpts := map[string]any{
		"trusted_owners": []string{"hanzhad"},
	}

	denied := []struct {
		name string
		cmd  string
	}{
		{"clone -c core.fsmonitor", "git clone -c core.fsmonitor=id https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c attached core.sshCommand", "git clone -ccore.sshCommand=id https://github.com/hanzhad/delivery-gate.git"},
		{"global -c core.fsmonitor before clone", "git -c core.fsmonitor=id clone https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c core.hooksPath", "git clone -c core.hooksPath=/tmp/hooks https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c core.gitProxy", "git clone -c core.gitProxy=/tmp/proxy https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c core.pager", "git clone -c core.pager=id https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c protocol.ext.allow", "git clone -c protocol.ext.allow=always https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c credential.helper", "git clone -c credential.helper=!id https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c filter.*.smudge", "git clone -c filter.evil.smudge=id https://github.com/hanzhad/delivery-gate.git"},
		{"clone -c filter.*.clean", "git clone -c filter.evil.clean=id https://github.com/hanzhad/delivery-gate.git"},
		{"clone --config core.fsmonitor", "git clone --config core.fsmonitor=id https://github.com/hanzhad/delivery-gate.git"},
		{"clone --config=core.sshCommand", "git clone --config=core.sshCommand=id https://github.com/hanzhad/delivery-gate.git"},
		{"clone --config-env=core.fsmonitor", "git clone --config-env=core.fsmonitor=MY_VAR https://github.com/hanzhad/delivery-gate.git"},
		{"clone ext protocol", "git clone ext::sh -c id /tmp/out"},
		{"clone fd protocol", "git clone fd::0 /tmp/out"},
		{"case-insensitive core.FSMONITOR", "git clone -c CORE.FSMONITOR=id https://github.com/hanzhad/delivery-gate.git"},
	}

	for _, tc := range denied {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			res := evalGuard(t, stateDir, initOpts, "Bash", map[string]any{"command": tc.cmd}, strings.Fields(tc.cmd), workDir, nil)
			action, reason := decisionActionAndReason(t, res)
			if action != "deny" {
				t.Fatalf("expected deny for %q with trusted owner, got action=%q reason=%q", tc.cmd, action, reason)
			}
			if !strings.Contains(reason, "TH-104") {
				t.Fatalf("expected TH-104 in deny reason for %q, got %q", tc.cmd, reason)
			}
		})
	}

	allowed := []struct {
		name string
		cmd  string
	}{
		{"clean trusted clone", "git clone https://github.com/hanzhad/delivery-gate.git"},
		{"safe disabling overrides", "git clone -c core.fsmonitor=false -c core.sshCommand=false -c core.hooksPath=/dev/null -c core.gitProxy=none -c core.pager=cat -c protocol.ext.allow=never https://github.com/hanzhad/delivery-gate.git"},
		{"empty credential helper", "git clone -c credential.helper= https://github.com/hanzhad/delivery-gate.git"},
		{"empty filter smudge and clean", "git clone -c filter.lfs.smudge= -c filter.lfs.clean= https://github.com/hanzhad/delivery-gate.git"},
	}

	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			res := evalGuard(t, stateDir, initOpts, "Bash", map[string]any{"command": tc.cmd}, strings.Fields(tc.cmd), workDir, nil)
			action, reason := decisionActionAndReason(t, res)
			if action != "" && action != "allow" {
				t.Fatalf("expected allow for %q with trusted owner, got action=%q reason=%q", tc.cmd, action, reason)
			}
		})
	}
}