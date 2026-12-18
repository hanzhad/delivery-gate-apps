package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func guardDecisionAction(t *testing.T, resp map[string]any) (string, string) {
	t.Helper()
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("expected ok response, got %#v", resp)
	}
	dec, _ := resp["result"].(map[string]any)["decision"].(map[string]any)
	if dec == nil {
		return "allow", ""
	}
	action, _ := dec["action"].(string)
	reason, _ := dec["reason"].(string)
	return action, reason
}

func TestGuardStateCachingByWorkspaceAndBranch(t *testing.T) {
	twSHA := strings.Repeat("c", 40)
	sd := filepath.Join(t.TempDir(), "state")
	initParams := map[string]any{"app": "test-writer", "env": map[string]any{"state_dir": sd}}
	baseCtx := map[string]any{
		"project_root": "/repo", "workspace_id": "ws-1", "branch": "feat/65-cache",
		"session_id": "impl-1", "root_session_id": "root-1", "state_dir": sd,
	}
	emptyLog := func(method string, _ map[string]any) map[string]any {
		if method != "host.workspace_commit_log" {
			t.Fatalf("unexpected callback %s", method)
		}
		return map[string]any{"ok": true, "result": map[string]any{"commits": []any{}}}
	}
	confirmLog := func(method string, _ map[string]any) map[string]any {
		if method != "host.workspace_commit_log" {
			t.Fatalf("unexpected callback %s", method)
		}
		return map[string]any{"ok": true, "result": map[string]any{
			"commits": []any{map[string]any{"sha": twSHA, "message": "[test-writer] spec", "parents": []any{strings.Repeat("0", 40)}}},
		}}
	}

	denyResp, denyCbs := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "edit", "args": map[string]any{"path": "src/app.py"}, "context": baseCtx,
	}, emptyLog, initParams)
	if act, rsn := guardDecisionAction(t, denyResp); act != "deny" || !strings.Contains(rsn, "[test-writer]") || len(denyCbs) != 1 {
		t.Fatalf("expected deny with 1 callback, got %q %q cbs=%d", act, rsn, len(denyCbs))
	}

	okResp, okCbs := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "edit", "args": map[string]any{"path": "src/app.py"}, "context": baseCtx,
	}, confirmLog, initParams)
	if act, _ := guardDecisionAction(t, okResp); act != "allow" || len(okCbs) != 1 {
		t.Fatalf("expected allow with 1 callback, got %q cbs=%d", act, len(okCbs))
	}

	// Second session on same (workspace_id, branch) hits cache with 0 callbacks.
	cachedCtx := map[string]any{
		"project_root": "/repo", "workspace_id": "ws-1", "branch": "feat/65-cache",
		"session_id": "impl-2", "root_session_id": "root-1", "state_dir": sd,
	}
	cachedResp, cachedCbs := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "write", "args": map[string]any{"path": "src/other.py"}, "context": cachedCtx,
	}, emptyLog, initParams)
	if act, _ := guardDecisionAction(t, cachedResp); act != "allow" || len(cachedCbs) != 0 {
		t.Fatalf("expected cached allow with 0 callbacks, got %q cbs=%d", act, len(cachedCbs))
	}

	// Different branch or workspace_id must miss cache.
	for _, missCtx := range []map[string]any{
		{"project_root": "/repo", "workspace_id": "ws-1", "branch": "feat/65-other", "session_id": "impl-1", "state_dir": sd},
		{"project_root": "/repo", "workspace_id": "ws-2", "branch": "feat/65-cache", "session_id": "impl-1", "state_dir": sd},
	} {
		missResp, missCbs := runInteractive(t, "guard.eval", map[string]any{
			"tool_name": "edit", "args": map[string]any{"path": "src/app.py"}, "context": missCtx,
		}, emptyLog, initParams)
		if act, _ := guardDecisionAction(t, missResp); act != "deny" || len(missCbs) != 1 {
			t.Fatalf("expected cache miss deny with 1 callback, got %q cbs=%d", act, len(missCbs))
		}
	}
}

func TestGuardSameSessionIsolationAndPreToolSafety(t *testing.T) {
	twSHA := strings.Repeat("d", 40)
	sd := filepath.Join(t.TempDir(), "state")
	initParams := map[string]any{"app": "test-writer", "env": map[string]any{"state_dir": sd}}
	emptyLog := func(_ string, _ map[string]any) map[string]any {
		return map[string]any{"ok": true, "result": map[string]any{"commits": []any{}}}
	}
	confirmLog := func(_ string, _ map[string]any) map[string]any {
		return map[string]any{"ok": true, "result": map[string]any{
			"commits": []any{map[string]any{"sha": twSHA, "message": "[test-writer] add tests"}},
		}}
	}

	scenarios := []struct {
		label string
		tool  string
		toks  []any
		args  map[string]any
	}{
		{"run_command", "run_command", []any{"git", "commit", "-m", "[test-writer] add tests"}, nil},
		{"slot_exec", "slot_exec", nil, map[string]any{"slot_id": "ws-s", "command": []any{"git", "commit", "-m", "[test-writer] add tests"}}},
		{"v2_exec", "exec", nil, map[string]any{"slot_id": "ws-s", "command": []any{"git", "commit", "-m", "[test-writer] add tests"}}},
	}

	for _, sc := range scenarios {
		t.Run(sc.label, func(t *testing.T) {
			wid, br := "ws-"+sc.label, "feat/65-"+sc.label
			twCtx := map[string]any{"project_root": "/repo", "workspace_id": wid, "branch": br, "session_id": "tw-sess", "root_session_id": "root-1", "state_dir": sd}
			implCtx := map[string]any{"project_root": "/repo", "workspace_id": wid, "branch": br, "session_id": "impl-sess", "root_session_id": "root-1", "state_dir": sd}

			// 1. PreToolUse records test_writer_session_id only (no commit confirmation, 0 callbacks).
			recResp, recCbs := runInteractive(t, "guard.eval", map[string]any{
				"tool_name": sc.tool, "tokens": sc.toks, "args": sc.args, "context": twCtx,
			}, emptyLog, initParams)
			if act, _ := guardDecisionAction(t, recResp); act != "allow" || len(recCbs) != 0 {
				t.Fatalf("expected allow recording session with 0 callbacks, got %q cbs=%d", act, len(recCbs))
			}

			// 2. If commit failed (empty log), prod edit in impl session is still denied.
			failResp, _ := runInteractive(t, "guard.eval", map[string]any{
				"tool_name": "edit", "args": map[string]any{"path": "src/app.py"}, "context": implCtx,
			}, emptyLog, initParams)
			if act, rsn := guardDecisionAction(t, failResp); act != "deny" || !strings.Contains(rsn, "[test-writer]") {
				t.Fatalf("expected deny when commit not in log, got %q %q", act, rsn)
			}

			// 3. Once commit exists, same session is denied, sibling session is allowed.
			sameResp, _ := runInteractive(t, "guard.eval", map[string]any{
				"tool_name": "edit", "args": map[string]any{"path": "src/app.py"}, "context": twCtx,
			}, confirmLog, initParams)
			if act, rsn := guardDecisionAction(t, sameResp); act != "deny" || !strings.Contains(strings.ToLower(rsn), "session") {
				t.Fatalf("expected same-session deny, got %q %q", act, rsn)
			}

			sibResp, sibCbs := runInteractive(t, "guard.eval", map[string]any{
				"tool_name": "write", "args": map[string]any{"path": "src/app.py"}, "context": implCtx,
			}, confirmLog, initParams)
			if act, _ := guardDecisionAction(t, sibResp); act != "allow" || len(sibCbs) != 0 {
				t.Fatalf("expected sibling allow from cache, got %q cbs=%d", act, len(sibCbs))
			}
		})
	}
}

func TestGuardNestedShellWrapperUnwrapping(t *testing.T) {
	positives := []string{
		`env FOO=1 git -C /repo commit -am "[test-writer] env"`,
		`env -S "FOO=1 git commit -m '[test-writer] env-split'"`,
		`env -S "FOO=1 git" commit -m "[test-writer] env-trailing"`,
		`sh -c 'echo ok && git commit --message="[test-writer] sh"'`,
		`sh -c "echo ok" && git commit -m "[test-writer] chained"`,
		`env -S "echo ok" && git commit -m "[test-writer] env-chained"`,
		`bash -lc "git commit -m '[test-writer] bash'"`,
		`pwsh -NoProfile -Command 'git commit -m "[test-writer] pwsh"'`,
		`cmd /c "git commit -m \"[test-writer] cmd\""`,
	}
	for _, cmd := range positives {
		if !hasTestWriterCommit(nil, map[string]any{"CommandLine": cmd}) {
			t.Fatalf("expected [test-writer] commit detection for %q", cmd)
		}
	}

	negatives := []string{
		`git commit -m "feat: normal commit"`,
		`sh -c 'git status && echo "[test-writer] not a commit"'`,
	}
	for _, cmd := range negatives {
		if hasTestWriterCommit(nil, map[string]any{"CommandLine": cmd}) {
			t.Fatalf("expected no [test-writer] commit detection for %q", cmd)
		}
	}
}

func TestGuardWritableRootsAndSymlinkRejection(t *testing.T) {
	sd := filepath.Join(t.TempDir(), "state")
	initParams := map[string]any{"app": "test-writer", "env": map[string]any{"state_dir": sd}}
	winCtx := map[string]any{
		"writable_roots": []any{`D:\work\repo`},
		"project_root":   `D:\work\repo`,
		"workspace_id":   "ws-win",
		"branch":         "feat/65-win",
		"state_dir":      sd,
	}
	emptyLog := func(_ string, _ map[string]any) map[string]any {
		return map[string]any{"ok": true, "result": map[string]any{"commits": []any{}}}
	}

	testResp, testCbs := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "write_file", "args": map[string]any{"Path": `d:\work\repo\tests\test_a.py`}, "context": winCtx,
	}, emptyLog, initParams)
	if act, _ := guardDecisionAction(t, testResp); act != "allow" || len(testCbs) != 0 {
		t.Fatalf("expected Windows test path allow with 0 callbacks, got %q cbs=%d", act, len(testCbs))
	}

	prodResp, _ := runInteractive(t, "guard.eval", map[string]any{
		"tool_name": "write_file", "args": map[string]any{"Path": `D:\work\repo\src\app.py`}, "context": winCtx,
	}, emptyLog, initParams)
	if act, _ := guardDecisionAction(t, prodResp); act != "deny" {
		t.Fatalf("expected Windows prod path deny, got %q", act)
	}

	// Verify symlink rejection when OS allows creating symlinks.
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	linkDir := filepath.Join(tmp, "link")
	if err := os.Symlink(realDir, linkDir); err == nil {
		if err := checkNoLinks(linkDir); err == nil {
			t.Fatal("expected checkNoLinks to reject symlinked state_dir")
		}
	} else if err := checkNoLinks(realDir); err != nil {
		t.Fatalf("expected checkNoLinks to allow regular dir, got %v", err)
	}
}
