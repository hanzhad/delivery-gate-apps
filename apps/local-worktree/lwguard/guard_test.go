package lwguard

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

func TestTokenizeShellAndSplit(t *testing.T) {
	toks := TokenizeShell(`echo "hello \"world\"" && cat C:\repo\file.txt 2>&1 >>/tmp/out.log; ls | grep foo`)
	segs := SplitShellPairs(toks)
	if len(segs) != 4 {
		t.Fatalf("expected 4 segments, got %d: %#v", len(segs), segs)
	}
	if segs[0][0].Text != "echo" || segs[0][1].Text != `hello "world"` || !segs[0][1].Quoted {
		t.Fatalf("unexpected seg[0]: %#v", segs[0])
	}
	if segs[1][1].Text != `C:\repo\file.txt` {
		t.Fatalf("windows path mangled: %#v", segs[1][1])
	}
	if segs[1][2].Text != "2>&1" || segs[1][3].Text != ">>" || segs[1][4].Text != "/tmp/out.log" {
		t.Fatalf("unexpected redir tokens in seg[1]: %#v", segs[1])
	}
	if segs[2][0].Text != "ls" || segs[3][0].Text != "grep" {
		t.Fatalf("unexpected trailing segs: %#v, %#v", segs[2], segs[3])
	}
}

func TestIsMutatingCallMatrix(t *testing.T) {
	mutating := []struct {
		name   string
		tool   string
		tokens []string
		args   any
	}{
		{"write_file", "write_file", nil, nil},
		{"namespaced_tool", "mcp:fs__edit_file", nil, nil},
		{"bash_rm", "run_command", []string{"bash", "-c", "rm -f hello.txt"}, nil},
		{"sh_touch", "run_command", []string{"sh", "-c", "touch hello.txt"}, nil},
		{"pwsh_rm", "run_command", []string{"pwsh", "-Command", "rm hello.txt"}, nil},
		{"pwsh_set_content", "run_command", []string{"pwsh", "-c", "Set-Content hello.txt hi"}, nil},
		{"python_write", "run_command", []string{"python", "-c", "open('hello.txt', 'w').write('x')"}, nil},
		{"node_eval", "run_command", []string{"node", "-e", "require('fs').writeFileSync('hello.txt', 'x')"}, nil},
		{"sed_inplace", "run_command", []string{"sed", "-i", "s/a/b/", "hello.txt"}, nil},
		{"git_commit_with_C", "run_command", []string{"git", "-C", "/tmp/repo", "commit", "-m", "msg"}, nil},
		{"env_unwrap", "run_command", []string{"env", "-u", "FOO", "FOO=1", "bash", "-eu", "-c", "touch a.txt"}, nil},
		{"cmdline_bash", "run_command", nil, map[string]any{"CommandLine": "bash -c 'rm -f hello.txt'"}},
		{"cmdline_sh", "run_command", nil, map[string]any{"CommandLine": "sh -c 'touch hello.txt'"}},
		{"cmdline_pwsh", "run_command", nil, map[string]any{"CommandLine": `pwsh -Command "rm hello.txt"`}},
		{"cmdline_sed", "run_command", nil, map[string]any{"CommandLine": "sed -i s/a/b/ hello.txt"}},
		{"attached_redir", "run_command", []string{"echo", "x", ">/tmp/a.txt"}, nil},
	}
	for _, tc := range mutating {
		t.Run("mutating/"+tc.name, func(t *testing.T) {
			if !IsMutatingCall(tc.tool, tc.tokens, tc.args) {
				t.Fatalf("expected mutating=true for %s", tc.name)
			}
		})
	}

	readonly := []struct {
		name   string
		tool   string
		tokens []string
		args   any
	}{
		{"read_file", "read_file", nil, nil},
		{"bash_cat", "run_command", []string{"bash", "-c", "cat hello.txt"}, nil},
		{"sh_git_status", "run_command", []string{"sh", "-c", "git status"}, nil},
		{"pwsh_get_content", "run_command", []string{"pwsh", "-Command", "Get-Content hello.txt"}, nil},
		{"python_print", "run_command", []string{"python", "-c", "print('ok')"}, nil},
		{"sed_readonly", "run_command", []string{"sed", "s/a/b/", "hello.txt"}, nil},
		{"cmdline_cat", "run_command", nil, map[string]any{"CommandLine": "bash -c 'cat hello.txt'"}},
		{"fd_dup_only", "run_command", []string{"git", "status", "2>&1"}, nil},
		{"quoted_redir", "run_command", nil, map[string]any{"CommandLine": `echo ">not-a-redir"`}},
	}
	for _, tc := range readonly {
		t.Run("readonly/"+tc.name, func(t *testing.T) {
			if IsMutatingCall(tc.tool, tc.tokens, tc.args) {
				t.Fatalf("expected mutating=false for %s", tc.name)
			}
		})
	}
}

func TestResolveGuardPathTildeAndRelative(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	want := strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Join(fakeHome, "sub", "file.txt")), "/"))
	if got := ResolveGuardPath("~/sub/file.txt", ""); got != want {
		t.Fatalf("ResolveGuardPath(tilde) = %q, want %q", got, want)
	}

	if got := ResolveGuardPath("../b/c.txt", "/tmp/work/a/"); got != "/tmp/work/b/c.txt" {
		t.Fatalf("ResolveGuardPath(rel) = %q, want /tmp/work/b/c.txt", got)
	}
}

func TestEvalLocalLeasesAndHostCheckoutProtection(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	repo := filepath.Join(fakeHome, "repo")
	stateDir := filepath.Join(fakeHome, ".delivery-gate", "state")
	cfg := Config{
		DefaultStateDir: stateDir,
		ConfiguredRoot:  repo,
		WorktreesDir:    filepath.Join(repo, ".wt"),
	}

	// Protected local-leases denied on both read and write, including tilde path.
	for _, tc := range []struct {
		tool string
		path string
	}{
		{"write_file", filepath.Join(stateDir, "local-leases", "wt-1.json")},
		{"read_file", "~/.delivery-gate/state/local-leases/wt-1.json"},
		{"read_file", "/other/local-leases/wt-2.json"},
	} {
		res := Eval(cfg, map[string]any{
			"tool_name": tc.tool,
			"tokens":    []string{},
			"args":      map[string]any{"TargetFile": tc.path},
			"context":   map[string]any{"project_root": repo, "state_dir": stateDir},
		})
		if res.Decision == nil || res.Decision.Action != sdk.GuardDeny {
			t.Fatalf("expected deny for local-leases (%s %s), got %#v", tc.tool, tc.path, res)
		}
		if res.Decision.Reason != "protected: local-leases" {
			t.Fatalf("unexpected reason: %q", res.Decision.Reason)
		}
	}

	// Host checkout writes denied via direct tool, tilde, shell wrappers, and attached redirections.
	target := filepath.Join(repo, "hello.txt")
	ctx := map[string]any{
		"project_root":   repo,
		"state_dir":      stateDir,
		"cwd":            filepath.Join(repo, ".wt", "wt-1"),
		"is_coordinator": false,
	}
	denyCalls := []map[string]any{
		{"tool_name": "write_file", "tokens": []string{}, "args": map[string]any{"TargetFile": "~/repo/hello.txt"}, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"bash", "-c", "rm -f " + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"sh", "-c", "touch " + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"pwsh", "-Command", "rm " + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"sed", "-i", "s/hello/bye/", target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"python", "-c", "import sys; open(sys.argv[1], 'w').write('x')", target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"node", "-e", "require('fs').writeFileSync(process.argv[1], 'x')", target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{}, "args": map[string]any{"CommandLine": "bash -c 'rm -f " + target + "'"}, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"echo", "x", ">" + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"echo", "x", ">>" + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"echo", "x", "2>>" + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{"echo", "x", "&>" + target}, "args": nil, "context": ctx},
	}
	for i, params := range denyCalls {
		res := Eval(cfg, params)
		if res.Decision == nil || res.Decision.Action != sdk.GuardDeny {
			t.Fatalf("case %d: expected deny, got %#v", i, res)
		}
	}

	// Read-only commands on host checkout are allowed (nil decision).
	for _, params := range []map[string]any{
		{"tool_name": "run_command", "tokens": []string{"bash", "-c", "cat " + target}, "args": nil, "context": ctx},
		{"tool_name": "run_command", "tokens": []string{}, "args": map[string]any{"CommandLine": "bash -c 'cat " + target + "'"}, "context": ctx},
	} {
		res := Eval(cfg, params)
		if res.Decision != nil {
			t.Fatalf("expected nil decision for read-only command, got %#v", res.Decision)
		}
	}

	// Mutating commands with no path arguments targeting host checkout via cwd must be denied.
	for _, toks := range [][]string{
		{"git", "clean", "-fd"},
		{"git", "reset", "--hard"},
	} {
		res := Eval(cfg, map[string]any{
			"tool_name": "run_command",
			"tokens":    toks,
			"args":      nil,
			"context":   map[string]any{"project_root": repo, "state_dir": stateDir, "cwd": repo, "is_coordinator": false},
		})
		if res.Decision == nil || res.Decision.Action != sdk.GuardDeny || res.Decision.Reason != "read-only project checkout" {
			t.Fatalf("no-path host mutating cmd %v: expected read-only project checkout deny, got %#v", toks, res.Decision)
		}
	}
}

func TestEvalCoordinatorBarrierAndWorktreesDir(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	stateDir := filepath.Join(tmp, "state")
	customWt := filepath.Join(repo, ".wt")
	wtFile := filepath.Join(customWt, "acme__demo", "wt-1", "app.go")
	defaultWtFile := filepath.Join(stateDir, "worktrees", "acme__demo", "wt-1", "app.go")

	cfg := Config{
		DefaultStateDir: stateDir,
		ConfiguredRoot:  repo,
		WorktreesDir:    customWt,
	}

	// Worker may write inside custom and default worktrees_dir.
	for _, target := range []string{wtFile, defaultWtFile} {
		res := Eval(cfg, map[string]any{
			"tool_name": "write_file",
			"tokens":    []string{},
			"args":      map[string]any{"TargetFile": target},
			"context":   map[string]any{"project_root": repo, "state_dir": stateDir, "is_coordinator": false},
		})
		if res.Decision != nil {
			t.Fatalf("worker write to %s should be allowed, got %#v", target, res.Decision)
		}
	}

	// Coordinator is blocked on mutating tools, mutating git, relative cwd writes, and no-path mutating commands in worktree.
	coordCases := []map[string]any{
		{"tool_name": "write_file", "tokens": []string{}, "args": map[string]any{"TargetFile": wtFile}, "context": map[string]any{"project_root": repo, "state_dir": stateDir, "is_coordinator": true}},
		{"tool_name": "write_file", "tokens": []string{}, "args": map[string]any{"TargetFile": defaultWtFile}, "context": map[string]any{"project_root": repo, "state_dir": stateDir, "is_coordinator": true}},
		{"tool_name": "run_command", "tokens": []string{"git", "-C", filepath.Join(customWt, "wt-1"), "commit", "-m", "msg"}, "args": nil, "context": map[string]any{"project_root": repo, "state_dir": stateDir, "is_coordinator": true}},
		{"tool_name": "edit_file", "tokens": []string{}, "args": map[string]any{"Path": "notes.txt"}, "context": map[string]any{"project_root": repo, "state_dir": stateDir, "cwd": filepath.Join(customWt, "wt-1"), "is_coordinator": true}},
		{"tool_name": "run_command", "tokens": []string{"git", "clean", "-fd"}, "args": nil, "context": map[string]any{"project_root": repo, "state_dir": stateDir, "cwd": filepath.Join(customWt, "wt-1"), "is_coordinator": true}},
	}
	for i, params := range coordCases {
		res := Eval(cfg, params)
		if res.Decision == nil || res.Decision.Action != sdk.GuardDeny || res.Decision.Reason != "coordinator barrier" {
			t.Fatalf("coord case %d: expected coordinator barrier deny, got %#v", i, res.Decision)
		}
	}

	// Coordinator may read inside worktrees_dir.
	readRes := Eval(cfg, map[string]any{
		"tool_name": "read_file",
		"tokens":    []string{},
		"args":      map[string]any{"AbsolutePath": wtFile},
		"context":   map[string]any{"project_root": repo, "state_dir": stateDir, "is_coordinator": true},
	})
	if readRes.Decision != nil {
		t.Fatalf("coordinator read should be allowed, got %#v", readRes.Decision)
	}

	// Relative context worktrees_dir works with or without context project_root.
	cfgNoWt := Config{DefaultStateDir: stateDir, ConfiguredRoot: repo}
	for _, ctxRoot := range []string{repo, ""} {
		res := Eval(cfgNoWt, map[string]any{
			"tool_name": "write_file",
			"tokens":    []string{},
			"args":      map[string]any{"TargetFile": wtFile},
			"context":   map[string]any{"project_root": ctxRoot, "worktrees_dir": ".wt", "is_coordinator": true},
		})
		if res.Decision == nil || res.Decision.Action != sdk.GuardDeny || res.Decision.Reason != "coordinator barrier" {
			t.Fatalf("relative context worktrees_dir (root=%q): expected coordinator barrier, got %#v", ctxRoot, res.Decision)
		}
	}
}

func TestEvalWorkspaceReleaseDiscard(t *testing.T) {
	cfg := Config{DefaultStateDir: t.TempDir()}
	for _, params := range []map[string]any{
		{"tool_name": "run_command", "tokens": []string{"delivery-gate", "workspace", "release", "wt-1", "--discard"}, "args": nil, "context": map[string]any{}},
		{"tool_name": "run_command", "tokens": []string{}, "args": map[string]any{"CommandLine": "delivery-gate workspace release --discard"}, "context": map[string]any{}},
		{"tool_name": "run_command", "tokens": []string{"pr-gate", "--config", "cfg.json", "workspace", "release", "wt-1", "--discard=true"}, "args": nil, "context": map[string]any{}},
	} {
		res := Eval(cfg, params)
		if res.Decision == nil || res.Decision.Action != sdk.GuardAsk {
			t.Fatalf("expected ask for workspace release --discard, got %#v", res.Decision)
		}
	}

	keepRes := Eval(cfg, map[string]any{
		"tool_name": "run_command",
		"tokens":    []string{"delivery-gate", "workspace", "release", "wt-1"},
		"args":      nil,
		"context":   map[string]any{},
	})
	if keepRes.Decision != nil {
		t.Fatalf("expected nil decision for non-discard release, got %#v", keepRes.Decision)
	}
}

func TestEvalStopOpenLeasesRetryCountingAndTerminalStates(t *testing.T) {
	stateDir := t.TempDir()
	cfg := Config{DefaultStateDir: stateDir}

	// No open leases -> allow.
	emptyRes := EvalStop(cfg, map[string]any{
		"session_id": "sess-1",
		"head_sha":   "sha-1",
		"events":     []any{},
	})
	if emptyRes.Decision == nil || emptyRes.Decision.Action != sdk.GuardAllow || !strings.Contains(strings.ToLower(emptyRes.Decision.Reason), "no open leases") {
		t.Fatalf("expected allow with no open leases, got %#v", emptyRes.Decision)
	}

	// Open lease denies up to max_retries, then allows once retry limit is reached.
	openParams := map[string]any{
		"session_id":  "sess-1",
		"head_sha":    "sha-1",
		"max_retries": 2,
		"events": []any{
			map[string]any{"workspace_id": "wt-1", "action": "acquire", "stop_status": ""},
		},
	}
	res1 := EvalStop(cfg, openParams)
	if res1.Decision == nil || res1.Decision.Action != sdk.GuardDeny || !strings.Contains(res1.Decision.Reason, "wt-1") || !strings.Contains(res1.Decision.Reason, "(1/2)") {
		t.Fatalf("call 1: expected deny for wt-1 (1/2), got %#v", res1.Decision)
	}
	res2 := EvalStop(cfg, openParams)
	if res2.Decision == nil || res2.Decision.Action != sdk.GuardDeny || !strings.Contains(res2.Decision.Reason, "wt-1") || !strings.Contains(res2.Decision.Reason, "(2/2)") {
		t.Fatalf("call 2: expected deny for wt-1 (2/2), got %#v", res2.Decision)
	}
	res3 := EvalStop(cfg, openParams)
	if res3.Decision == nil || res3.Decision.Action != sdk.GuardAllow || !strings.Contains(strings.ToLower(res3.Decision.Reason), "retry limit") {
		t.Fatalf("call 3: expected allow on retry limit, got %#v", res3.Decision)
	}

	// Verify retry state persisted under stateDir/stop-retries.
	matches, _ := filepath.Glob(filepath.Join(stateDir, "stop-retries", "*.json"))
	if len(matches) == 0 {
		t.Fatalf("expected retry counter file under %s", filepath.Join(stateDir, "stop-retries"))
	}

	// New head_sha resets retry count for the same lease.
	newSHAParams := map[string]any{
		"session_id":  "sess-1",
		"head_sha":    "sha-2",
		"max_retries": 2,
		"events": []any{
			map[string]any{"workspace_id": "wt-1", "action": "acquire", "stop_status": ""},
		},
	}
	resNewSHA := EvalStop(cfg, newSHAParams)
	if resNewSHA.Decision == nil || resNewSHA.Decision.Action != sdk.GuardDeny || !strings.Contains(resNewSHA.Decision.Reason, "(1/2)") {
		t.Fatalf("new head_sha: expected deny (1/2), got %#v", resNewSHA.Decision)
	}

	// Released, parked, or terminal stop_status closes the lease -> allow.
	closedRes := EvalStop(cfg, map[string]any{
		"session_id": "sess-1",
		"head_sha":   "sha-3",
		"events": []any{
			map[string]any{"workspace_id": "wt-1", "action": "acquire", "stop_status": ""},
			map[string]any{"workspace_id": "wt-1", "action": "park", "stop_status": ""},
			map[string]any{"workspace_id": "wt-2", "action": "acquire", "stop_status": "RELEASED"},
		},
	})
	if closedRes.Decision == nil || closedRes.Decision.Action != sdk.GuardAllow || !strings.Contains(strings.ToLower(closedRes.Decision.Reason), "no open leases") {
		t.Fatalf("closed leases: expected allow, got %#v", closedRes.Decision)
	}

	// Multiple open leases report both workspace IDs.
	multiRes := EvalStop(cfg, map[string]any{
		"session_id":  "sess-multi",
		"head_sha":    "sha-m",
		"max_retries": 2,
		"events": []any{
			map[string]any{"workspace_id": "wt-a", "action": "acquire", "stop_status": ""},
			map[string]any{"workspace_id": "wt-b", "action": "resume", "stop_status": ""},
		},
	})
	if multiRes.Decision == nil || multiRes.Decision.Action != sdk.GuardDeny || !strings.Contains(multiRes.Decision.Reason, "wt-a") || !strings.Contains(multiRes.Decision.Reason, "wt-b") {
		t.Fatalf("multi open leases: expected deny naming wt-a and wt-b, got %#v", multiRes.Decision)
	}
}
