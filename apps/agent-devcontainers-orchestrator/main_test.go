package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adostate"
	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adotransport"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

type recordedCall struct {
	cmd   []string
	stdin string
}

func makeApp(t *testing.T, fn func(cmd []string, stdin string) (int, string, string, error)) (*adoApp, *sdk.App) {
	t.Helper()
	var runner adotransport.Runner
	if fn != nil {
		runner = func(cmd []string, stdin string, _ int) (int, string, string, error) {
			return fn(cmd, stdin)
		}
	}
	return newADOApp(runner)
}

func initApp(t *testing.T, app *sdk.App, cfg, env map[string]any) {
	t.Helper()
	frame, _ := json.Marshal(map[string]any{
		"api_version": 1, "id": "init-1", "method": "initialize",
		"params": map[string]any{"app": "agent-devcontainers-orchestrator", "config": cfg, "env": env},
	})
	resp, exit, err := app.HandleLine(frame)
	if err != nil || exit {
		t.Fatalf("initialize failed: exit=%v err=%v", exit, err)
	}
	var out map[string]any
	if err := json.Unmarshal(resp, &out); err != nil || out["ok"] != true {
		t.Fatalf("initialize error: %s", string(resp))
	}
}

func rpc(t *testing.T, app *sdk.App, method string, params map[string]any) (map[string]any, *sdk.ProtoError) {
	t.Helper()
	frame, _ := json.Marshal(map[string]any{"api_version": 1, "id": "req-1", "method": method, "params": params})
	resp, _, err := app.HandleLine(frame)
	if err != nil {
		t.Fatalf("HandleLine(%s) error: %v", method, err)
	}
	var env struct {
		OK     bool            `json:"ok"`
		Result map[string]any  `json:"result"`
		Error  *sdk.ProtoError `json:"error"`
	}
	if err := json.Unmarshal(resp, &env); err != nil {
		t.Fatalf("unmarshal %s: %v (%s)", method, err, string(resp))
	}
	return env.Result, env.Error
}

func TestStdioLifecycleAndGuardWiring(t *testing.T) {
	_, app := makeApp(t, nil)
	in := strings.NewReader(
		`{"api_version":1,"id":"1","method":"initialize","params":{"app":"agent-devcontainers-orchestrator","config":{},"env":{}}}` + "\n" +
			`{"api_version":1,"id":"2","method":"guard.eval","params":{"tool_name":"run_command","args":{"CommandLine":"ado exec slot-1 -- go test ./..."},"context":{"session_id":"w-7","root_session_id":"c-1"}}}` + "\n" +
			`{"api_version":1,"id":"3","method":"shutdown","params":{}}` + "\n",
	)
	var out bytes.Buffer
	if err := app.ServeStdio(in, &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 NDJSON lines, got %d: %s", len(lines), out.String())
	}
	var guardResp map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &guardResp); err != nil {
		t.Fatalf("decode guard response: %v", err)
	}
	dec := guardResp["result"].(map[string]any)["decision"].(map[string]any)
	if dec["action"] != sdk.GuardRewrite || dec["rewritten_command"] != "ado exec slot-1 --session w-7 -- go test ./..." {
		t.Fatalf("unexpected guard rewrite: %#v", dec)
	}
}

func TestTokenlessStatusLogCompareRelease(t *testing.T) {
	stateDir := t.TempDir()
	receiptsDir := filepath.Join(stateDir, "gate-receipts")
	if err := os.MkdirAll(receiptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	headSHA := strings.Repeat("a", 40)
	baseSHA := strings.Repeat("b", 40)
	repo := "acme/demo"
	recBytes, _ := json.Marshal(map[string]any{
		"allow_release": true, "repo": repo, "head_sha": headSHA, "status": "MERGED",
	})
	if err := os.WriteFile(filepath.Join(receiptsDir, adostate.SHA256Hex(repo+"\n"+headSHA)+".json"), recBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var calls []recordedCall
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		calls = append(calls, recordedCall{cmd: cmd, stdin: stdin})
		joined := strings.Join(cmd, " ")
		switch {
		case strings.Contains(joined, "operator status"):
			return 0, `{"slots":[{"slot_id":"slot-9","holder":"root-1","session_sha256":"deadbeef","branch":"feat/x","state":"active","head_sha":"` + headSHA + `","repo":"` + repo + `"}]}`, "", nil
		case strings.Contains(joined, "operator fs log"):
			return 0, `{"commits":[{"sha":"` + headSHA + `","message":"feat: demo\n","parents":["` + baseSHA + `"]}]}`, "", nil
		case strings.Contains(joined, "operator fs compare"):
			diff := "diff --git a/a.go b/a.go\nnew file mode 100644\n--- /dev/null\n+++ b/a.go\n@@ -0,0 +1,2 @@\n+package main\n+func f() {}\n"
			out, _ := json.Marshal(map[string]any{"diff": diff, "truncated": false})
			return 0, string(out), "", nil
		case strings.Contains(joined, "operator release"):
			return 0, `{"ok":true,"released":true}`, "", nil
		default:
			return 1, "", "unexpected cmd: " + joined, nil
		}
	})
	initApp(t, app, map[string]any{"repo": repo, "options": map[string]any{"transport": "local"}}, map[string]any{"state_dir": stateDir})

	stRes, perr := rpc(t, app, "workspace.status", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "session_id": "worker-9",
	})
	if perr != nil {
		t.Fatalf("status error: %v", perr)
	}
	leases := stRes["leases"].([]any)
	if len(leases) != 1 || leases[0].(map[string]any)["workspace_id"] != "slot-9" {
		t.Fatalf("unexpected leases: %#v", leases)
	}
	if !strings.Contains(strings.Join(calls[len(calls)-1].cmd, " "), "--session worker-9") {
		t.Fatalf("expected --session worker-9 in status cmd: %v", calls[len(calls)-1].cmd)
	}

	logRes, perr := rpc(t, app, "workspace.commit_log", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "session_id": "worker-9", "base_ref": "main",
	})
	if perr != nil || len(logRes["commits"].([]any)) != 1 || !strings.Contains(calls[len(calls)-1].stdin, `"session_id":"worker-9"`) {
		t.Fatalf("unexpected commit_log: %#v err=%v stdin=%s", logRes, perr, calls[len(calls)-1].stdin)
	}

	cmpRes, perr := rpc(t, app, "workspace.compare_commits", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "session_id": "worker-9",
		"base_oid": baseSHA, "head_oid": headSHA,
	})
	if perr != nil {
		t.Fatalf("compare_commits error: %v", perr)
	}
	files := cmpRes["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["path"] != "a.go" || files[0].(map[string]any)["status"] != "added" {
		t.Fatalf("unexpected compare_commits files: %#v", files)
	}

	relRes, perr := rpc(t, app, "workspace.release", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "holder": "root-1", "session_id": "worker-9", "repo": repo,
	})
	if perr != nil || relRes["released"] != true {
		t.Fatalf("release failed: %#v err=%v", relRes, perr)
	}
	if !strings.Contains(strings.Join(calls[len(calls)-1].cmd, " "), "--session worker-9") {
		t.Fatalf("expected --session worker-9 in release cmd: %v", calls[len(calls)-1].cmd)
	}

	// Circuit breaker blocks non-discard release; discard bypasses it.
	cbDir := filepath.Join(stateDir, "circuit-breakers")
	if err := os.MkdirAll(cbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cbBytes, _ := json.Marshal(map[string]any{"repo": repo, "workspace_id": "slot-9", "pr": 12})
	if err := os.WriteFile(filepath.Join(cbDir, "cb.json"), cbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, perr := rpc(t, app, "workspace.release", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "holder": "root-1", "session_id": "worker-9", "repo": repo,
	}); perr == nil || !strings.Contains(perr.Message, "CIRCUIT_BREAKER") {
		t.Fatalf("expected CIRCUIT_BREAKER, got %#v", perr)
	}
	if relDisc, perr := rpc(t, app, "workspace.release", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "holder": "root-1", "session_id": "worker-9", "discard": true,
	}); perr != nil || relDisc["released"] != true {
		t.Fatalf("discard release failed: %#v err=%v", relDisc, perr)
	}
}

func TestAcquireResumeParkAndProjectClone(t *testing.T) {
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		joined := strings.Join(cmd, " ")
		switch {
		case strings.Contains(joined, "operator acquire"):
			return 0, `{"slot_id":"slot-1","holder":"root-1","state":"active","branch":"main"}`, "", nil
		case strings.Contains(joined, "ipc"):
			return 0, `{"ok":true,"payload":{"slot_id":"slot-ipc","holder":"root-1","state":"active","devcontainer_source":"files"}}`, "", nil
		case strings.Contains(joined, "operator resume"):
			return 0, `{"slot_id":"slot-1","holder":"root-1","state":"active","branch":"feat/a"}`, "", nil
		case strings.Contains(joined, "operator park"):
			return 0, `{"slot_id":"slot-1","state":"parked"}`, "", nil
		case strings.Contains(joined, "project clone"):
			return 0, `{"cloned":true}`, "", nil
		case strings.Contains(joined, "operator status"):
			return 0, `{"slots":[{"slot_id":"slot-1","state":"active","branch":"main","session_sha256":"` + adostate.SHA256Hex("worker-1") + `"}]}`, "", nil
		default:
			return 1, "", "unexpected: " + joined, nil
		}
	})
	initApp(t, app, map[string]any{"repo": "acme/demo", "options": map[string]any{"transport": "docker"}}, map[string]any{})

	if rp, perr := rpc(t, app, "workspace.resolve_project_root", map[string]any{"raw_path": "/projects/demo"}); perr != nil || rp["project_root"] != "acme/demo" {
		t.Fatalf("resolve_project_root failed: %#v err=%v", rp, perr)
	}
	if _, perr := rpc(t, app, "workspace.project_clone", map[string]any{"repo": "acme/demo"}); perr != nil {
		t.Fatalf("project_clone failed: %v", perr)
	}
	if acq, perr := rpc(t, app, "workspace.acquire", map[string]any{
		"holder": "root-1", "session_id": "worker-1", "inline_json": `{"image":"golang:1.24"}`,
	}); perr != nil || acq["workspace_id"] != "slot-1" {
		t.Fatalf("inline acquire failed: %#v err=%v", acq, perr)
	}
	if ipcRes, perr := rpc(t, app, "workspace.acquire", map[string]any{
		"project_root": "acme/demo", "holder": "root-1",
		"devcontainer_files": map[string]any{"devcontainer.json": `{}`},
	}); perr != nil || ipcRes["workspace_id"] != "slot-ipc" {
		t.Fatalf("ipc acquire failed: %#v err=%v", ipcRes, perr)
	}
	if _, perr := rpc(t, app, "workspace.acquire", map[string]any{
		"project_root": "acme/demo", "holder": "root-1",
		"devcontainer_files": map[string]any{".env": "SECRET=1"},
	}); perr == nil || perr.Code != sdk.ErrCodeInvalid {
		t.Fatalf("expected INVALID for .env in devcontainer_files, got %#v", perr)
	}
	if _, perr := rpc(t, app, "workspace.resume", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "holder": "root-1", "session_id": "worker-1",
	}); perr != nil {
		t.Fatalf("resume failed: %v", perr)
	}
	if pk, perr := rpc(t, app, "workspace.park", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "holder": "root-1", "reason": "pause",
	}); perr != nil || pk["state"] != "parked" {
		t.Fatalf("park failed: %#v err=%v", pk, perr)
	}
	if vl, perr := rpc(t, app, "workspace.verify_session_lease", map[string]any{
		"project_root": "acme/demo", "session_id": "worker-1", "head_ref": "main",
	}); perr != nil || vl["valid"] != true {
		t.Fatalf("verify_session_lease failed: %#v err=%v", vl, perr)
	}
}

func TestExecFSGitAndErrorMapping(t *testing.T) {
	secret := strings.Repeat("f", 64)
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		joined := strings.Join(cmd, " ")
		switch {
		case strings.Contains(joined, "operator exec"):
			return 0, `{"exit_code":0,"stdout":"tok=` + secret + `","stderr":""}`, "", nil
		case strings.Contains(joined, "operator fs read"):
			return 0, `{"path":"a.go","content":"hi\n","sha256":"` + strings.Repeat("c", 64) + `","total_lines":1}`, "", nil
		case strings.Contains(joined, "operator fs write"):
			return 0, `{"path":"a.go","sha256":"` + strings.Repeat("d", 64) + `","bytes":2}`, "", nil
		case strings.Contains(joined, "operator fs edit"):
			return 0, `{"path":"a.go","sha256":"` + strings.Repeat("e", 64) + `","replacements":1}`, "", nil
		case strings.Contains(joined, "operator fs grep"):
			return 0, `{"matches":[{"path":"a.go","line":1,"text":"hi"}],"truncated":false}`, "", nil
		case strings.Contains(joined, "operator fs glob"):
			return 0, `{"paths":["a.go"],"truncated":false}`, "", nil
		case strings.Contains(joined, "operator fs diff"):
			return 0, `{"diff":"+hi","truncated":false}`, "", nil
		case strings.Contains(joined, "project clone"):
			return 1, `{"ok":false,"error":{"code":"ERR_RAM_LOCKED","message":"locked","key":"forge"}}`, "", nil
		default:
			return 1, "", "unexpected: " + joined, nil
		}
	})
	initApp(t, app, map[string]any{"repo": "acme/demo", "options": map[string]any{"transport": "local"}}, map[string]any{})

	if ex, perr := rpc(t, app, "workspace.exec", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "command": []any{"go", "version"},
	}); perr != nil || strings.Contains(ex["stdout"].(string), secret) || !strings.Contains(ex["stdout"].(string), "[REDACTED]") {
		t.Fatalf("exec redaction failed: %#v err=%v", ex, perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_read", map[string]any{"project_root": "acme/demo", "workspace_id": "@main", "path": "a.go"}); perr != nil {
		t.Fatalf("fs_read failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_write", map[string]any{"project_root": "acme/demo", "workspace_id": "@main", "path": "a.go", "content": "x"}); perr == nil || perr.Code != sdk.ErrCodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED on @main write, got %#v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_write", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1", "path": "a.go", "content": "hi"}); perr != nil {
		t.Fatalf("fs_write failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_edit", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "path": "a.go",
		"edits": []any{map[string]any{"target": "hi", "replacement": "yo"}},
	}); perr != nil {
		t.Fatalf("fs_edit failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_grep", map[string]any{"project_root": "acme/demo", "workspace_id": "@main", "pattern": "hi"}); perr != nil {
		t.Fatalf("fs_grep failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_glob", map[string]any{"project_root": "acme/demo", "workspace_id": "@main", "pattern": "*.go"}); perr != nil {
		t.Fatalf("fs_glob failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fs_diff", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1"}); perr != nil {
		t.Fatalf("fs_diff failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.fetch", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "ref": "main"}); perr != nil {
		t.Fatalf("fetch failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.checkout", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "branch": "feat/x", "create": true}); perr != nil {
		t.Fatalf("checkout failed: %v", perr)
	}
	if anc, perr := rpc(t, app, "workspace.is_ancestor", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "ancestor_ref": "main"}); perr != nil || anc["is_ancestor"] != true {
		t.Fatalf("is_ancestor failed: %#v err=%v", anc, perr)
	}
	if _, perr := rpc(t, app, "workspace.rebase", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "onto_ref": "main"}); perr != nil {
		t.Fatalf("rebase failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.push", map[string]any{"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "branch": "feat/x"}); perr != nil {
		t.Fatalf("push failed: %v", perr)
	}
	if _, perr := rpc(t, app, "workspace.project_clone", map[string]any{"repo": "acme/demo"}); perr == nil || !strings.Contains(perr.Message, "auth-unlock") {
		t.Fatalf("expected ERR_RAM_LOCKED auth-unlock hint, got %#v", perr)
	}
}

func TestFSEditPreservesWhitespaceOnlyValues(t *testing.T) {
	var payloads []map[string]any
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		var body map[string]any
		if err := json.Unmarshal([]byte(stdin), &body); err == nil {
			payloads = append(payloads, body)
		}
		return 0, `{"path":"a.go","sha256":"` + strings.Repeat("e", 64) + `","replacements":1}`, "", nil
	})
	initApp(t, app, map[string]any{"repo": "acme/demo", "options": map[string]any{"transport": "local"}}, map[string]any{})

	if _, perr := rpc(t, app, "workspace.fs_edit", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "path": "a.go",
		"edits": []any{
			map[string]any{"target": "  ", "replacement": "\t"},
			map[string]any{"target": "foo", "replacement": " "},
		},
	}); perr != nil {
		t.Fatalf("fs_edit failed: %v", perr)
	}
	if len(payloads) != 2 {
		t.Fatalf("expected 2 edit calls, got %d", len(payloads))
	}
	if payloads[0]["old_text"] != "  " || payloads[0]["new_text"] != "\t" {
		t.Fatalf("expected exact whitespace edit[0], got %#v", payloads[0])
	}
	if payloads[1]["old_text"] != "foo" || payloads[1]["new_text"] != " " {
		t.Fatalf("expected exact whitespace edit[1], got %#v", payloads[1])
	}
}
