package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adostate"
	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adotransport"
	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

type recordedIPC struct {
	cmd     []string
	method  string
	payload map[string]any
}

func decodeIPC(t *testing.T, cmd []string, stdin string) (string, map[string]any) {
	t.Helper()
	joined := strings.Join(cmd, " ")
	if strings.Contains(joined, "operator") {
		t.Fatalf("forbidden operator CLI invocation: %v", cmd)
	}
	if len(cmd) == 0 || cmd[len(cmd)-1] != "ipc" {
		t.Fatalf("expected ipc subcommand, got %v", cmd)
	}
	var env struct {
		Method    string         `json:"method"`
		RequestID string         `json:"request_id"`
		Payload   map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(stdin), &env); err != nil {
		t.Fatalf("decode ipc stdin failed: %v (stdin=%q)", err, stdin)
	}
	if env.Method == "" {
		t.Fatalf("empty ipc method in stdin=%q", stdin)
	}
	return env.Method, env.Payload
}

func ipcOK(payload map[string]any) string {
	b, _ := json.Marshal(map[string]any{"ok": true, "payload": payload})
	return string(b)
}

type testAppClient struct {
	enc  *json.Encoder
	dec  *json.Decoder
	inW  *io.PipeWriter
	done chan error
}

func makeApp(t *testing.T, fn func(cmd []string, stdin string) (int, string, string, error)) (*adoApp, *testAppClient) {
	t.Helper()
	var runner adotransport.Runner
	if fn != nil {
		runner = func(cmd []string, stdin string, _ int) (int, string, string, error) {
			return fn(cmd, stdin)
		}
	}
	a := newADOApp(runner)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), a, adoMeta(), inR, outW, a.extraHandlers()...)
		_ = outW.Close()
	}()
	c := &testAppClient{enc: json.NewEncoder(inW), dec: json.NewDecoder(outR), inW: inW, done: done}
	t.Cleanup(func() { _ = inW.Close(); <-done })
	return a, c
}

func initApp(t *testing.T, app *testAppClient, cfg, env map[string]any) {
	t.Helper()
	_, perr := rpc(t, app, "initialize", map[string]any{"app": "agent-devcontainers-orchestrator", "config": cfg, "env": env})
	if perr != nil {
		t.Fatalf("initialize error: %v", perr)
	}
}

func rpc(t *testing.T, app *testAppClient, method string, params map[string]any) (map[string]any, *sdk.Error) {
	t.Helper()
	if err := app.enc.Encode(map[string]any{"api_version": 1, "id": "req-1", "method": method, "params": params}); err != nil {
		t.Fatalf("encode %s: %v", method, err)
	}
	var env struct {
		OK     bool           `json:"ok"`
		Result map[string]any `json:"result"`
		Error  *sdk.Error     `json:"error"`
	}
	if err := app.dec.Decode(&env); err != nil {
		t.Fatalf("decode %s: %v", method, err)
	}
	return env.Result, env.Error
}

func TestStdioLifecycleAndGuardWiring(t *testing.T) {
	a := newADOApp(nil)
	in := strings.NewReader(
		`{"api_version":1,"id":"1","method":"initialize","params":{"app":"agent-devcontainers-orchestrator","config":{},"env":{}}}` + "\n" +
			`{"api_version":1,"id":"2","method":"guard.eval","params":{"tool_name":"run_command","args":{"CommandLine":"ado exec slot-1 -- go test ./..."},"context":{"session_id":"w-7","root_session_id":"c-1"}}}` + "\n" +
			`{"api_version":1,"id":"3","method":"shutdown","params":{}}` + "\n",
	)
	var out bytes.Buffer
	if err := sdk.Serve(context.Background(), a, adoMeta(), in, &out, a.extraHandlers()...); err != nil {
		t.Fatalf("Serve failed: %v", err)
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
	if dec["action"] != "rewrite" || dec["rewritten_command"] != "ado exec slot-1 --session w-7 -- go test ./..." {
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

	var calls []recordedIPC
	emptyProjectStatus := false
	truncateCompare := false
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, pl := decodeIPC(t, cmd, stdin)
		calls = append(calls, recordedIPC{cmd: cmd, method: method, payload: pl})
		switch method {
		case "status":
			if emptyProjectStatus && pl["project"] != nil {
				return 0, ipcOK(map[string]any{"slots": []any{}}), "", nil
			}
			return 0, ipcOK(map[string]any{
				"slots": []any{map[string]any{
					"slot_id": "slot-9", "holder": "root-1", "session_sha256": "deadbeef",
					"branch": "feat/x", "state": "active", "head_sha": headSHA, "repo": repo,
				}},
			}), "", nil
		case "fs":
			switch pl["op"] {
			case "log":
				return 0, ipcOK(map[string]any{
					"commits": []any{map[string]any{"sha": headSHA, "message": "feat: demo\n", "parents": []any{baseSHA}}},
				}), "", nil
			case "compare":
				diff := "diff --git a/a.go b/a.go\nnew file mode 100644\n--- /dev/null\n+++ b/a.go\n@@ -0,0 +1,2 @@\n+package main\n+func f() {}\n"
				return 0, ipcOK(map[string]any{"diff": diff, "truncated": truncateCompare}), "", nil
			default:
				return 1, "", "unexpected fs op", nil
			}
		case "release":
			return 0, ipcOK(map[string]any{"slot_id": "slot-9", "state": "released", "released": true}), "", nil
		default:
			return 1, "", "unexpected ipc method: " + method, nil
		}
	})
	initApp(t, app, map[string]any{"repo": repo, "options": map[string]any{"transport": "local"}}, map[string]any{"state_dir": stateDir})

	stRes, perr := rpc(t, app, "workspace.status", map[string]any{
		"project_root": repo, "workspace_id": "", "session_id": "worker-9",
	})
	if perr != nil {
		t.Fatalf("status error: %v", perr)
	}
	leases := stRes["workspaces"].([]any)
	if len(leases) != 1 || leases[0].(map[string]any)["workspace_id"] != "slot-9" {
		t.Fatalf("unexpected leases: %#v", leases)
	}
	last := calls[len(calls)-1]
	if last.method != "status" || last.payload["project"] != repo || last.payload["slot_id"] != nil || last.payload["session_id"] != nil {
		t.Fatalf("unexpected status ipc payload: %#v", last.payload)
	}

	// Single slot-scoped status {"slot_id": wid} call when workspace_id is provided.
	emptyProjectStatus = true
	before := len(calls)
	stByID, perr := rpc(t, app, "workspace.status", map[string]any{
		"project_root": repo, "workspace_id": "slot-9",
	})
	emptyProjectStatus = false
	if perr != nil || len(stByID["workspaces"].([]any)) != 1 {
		t.Fatalf("workspace_id status failed: %#v err=%v", stByID, perr)
	}
	if len(calls)-before != 1 {
		t.Fatalf("expected 1 status call for workspace_id, got %#v", calls[before:])
	}
	gotPayload := calls[len(calls)-1].payload
	if gotPayload["slot_id"] != "slot-9" {
		t.Fatalf("expected status payload slot_id=slot-9, got %#v", gotPayload)
	}
	if _, hasProject := gotPayload["project"]; hasProject || len(gotPayload) != 1 {
		t.Fatalf("expected status payload without project key, got %#v", gotPayload)
	}

	logRes, perr := rpc(t, app, "workspace.commit_log", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "session_id": "worker-9", "base_ref": "main",
	})
	last = calls[len(calls)-1]
	if perr != nil || len(logRes["commits"].([]any)) != 1 || last.method != "fs" ||
		last.payload["op"] != "log" || last.payload["slot_id"] != "slot-9" ||
		last.payload["session_id"] != "worker-9" || last.payload["base_ref"] != "main" || last.payload["target"] != nil {
		t.Fatalf("unexpected commit_log: %#v err=%v payload=%#v", logRes, perr, last.payload)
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

	// Fail closed when compare diff is truncated.
	truncateCompare = true
	if _, perr := rpc(t, app, "workspace.compare_commits", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "session_id": "worker-9",
		"base_oid": baseSHA, "head_oid": headSHA,
	}); perr == nil || !strings.Contains(perr.Message, "truncated") {
		t.Fatalf("expected truncated error, got %#v", perr)
	}
	truncateCompare = false

	relRes, perr := rpc(t, app, "workspace.release", map[string]any{
		"project_root": repo, "workspace_id": "slot-9", "holder": "root-1", "session_id": "worker-9", "repo": repo,
	})
	if perr != nil || relRes["ok"] != true {
		t.Fatalf("release failed: %#v err=%v", relRes, perr)
	}
	last = calls[len(calls)-1]
	if last.method != "release" || last.payload["slot_id"] != "slot-9" || last.payload["session_id"] != "worker-9" {
		t.Fatalf("unexpected release ipc payload: %#v", last.payload)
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
	}); perr != nil || relDisc["ok"] != true {
		t.Fatalf("discard release failed: %#v err=%v", relDisc, perr)
	}
	if calls[len(calls)-1].payload["discard"] != true {
		t.Fatalf("expected discard=true in release ipc payload: %#v", calls[len(calls)-1].payload)
	}
}

func TestAcquireResumeParkAndProjectClone(t *testing.T) {
	var calls []recordedIPC
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, pl := decodeIPC(t, cmd, stdin)
		calls = append(calls, recordedIPC{cmd: cmd, method: method, payload: pl})
		switch method {
		case "acquire":
			if pl["devcontainer_files"] != nil {
				return 0, ipcOK(map[string]any{"slot_id": "slot-ipc", "holder": "root-1", "state": "active", "devcontainer_source": "files"}), "", nil
			}
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "holder": "root-1", "state": "active", "branch": "main"}), "", nil
		case "resume":
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "holder": "root-1", "state": "active", "branch": "feat/a"}), "", nil
		case "park":
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "state": "parked"}), "", nil
		case "project_clone":
			return 0, ipcOK(map[string]any{"cloned": true, "repo_root": "/projects/demo"}), "", nil
		case "status":
			return 0, ipcOK(map[string]any{
				"slots": []any{map[string]any{"slot_id": "slot-1", "state": "active", "branch": "main", "session_sha256": adostate.SHA256Hex("worker-1")}},
			}), "", nil
		default:
			return 1, "", "unexpected ipc method: " + method, nil
		}
	})
	initApp(t, app, map[string]any{"repo": "acme/demo", "options": map[string]any{"transport": "docker"}}, map[string]any{})

	if rp, perr := rpc(t, app, "workspace.resolve_project_root", map[string]any{"raw_path": "/projects/demo"}); perr != nil || rp["project_root"] != "acme/demo" {
		t.Fatalf("resolve_project_root failed: %#v err=%v", rp, perr)
	}
	if _, perr := rpc(t, app, "workspace.project_clone", map[string]any{"repo": "acme/demo"}); perr != nil {
		t.Fatalf("project_clone failed: %v", perr)
	}
	if last := calls[len(calls)-1]; last.method != "project_clone" || last.payload["repo"] != "acme/demo" {
		t.Fatalf("unexpected project_clone ipc payload: %#v", last)
	}
	if acq, perr := rpc(t, app, "workspace.acquire", map[string]any{
		"holder": "root-1", "session_id": "worker-1", "inline_json": `{"image":"golang:1.24"}`, "ephemeral": true,
	}); perr != nil || acq["workspace_id"] != "slot-1" {
		t.Fatalf("inline acquire failed: %#v err=%v", acq, perr)
	}
	if last := calls[len(calls)-1]; last.method != "acquire" || last.payload["ephemeral"] != true || last.payload["inline_json"] != `{"image":"golang:1.24"}` {
		t.Fatalf("unexpected inline acquire ipc payload: %#v", last)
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
	if last := calls[len(calls)-1]; last.method != "resume" || last.payload["slot_id"] != "slot-1" || last.payload["session_id"] != "worker-1" {
		t.Fatalf("unexpected resume ipc payload: %#v", last)
	}
	if pk, perr := rpc(t, app, "workspace.park", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "holder": "root-1", "reason": "pause",
	}); perr != nil || pk["state"] != "parked" {
		t.Fatalf("park failed: %#v err=%v", pk, perr)
	}
	if last := calls[len(calls)-1]; last.method != "park" || last.payload["slot_id"] != "slot-1" || last.payload["reason"] != "pause" {
		t.Fatalf("unexpected park ipc payload: %#v", last)
	}
	if vl, perr := rpc(t, app, "workspace.verify_session_lease", map[string]any{
		"project_root": "acme/demo", "session_id": "worker-1", "head_ref": "main",
	}); perr != nil || vl["valid"] != true {
		t.Fatalf("verify_session_lease failed: %#v err=%v", vl, perr)
	}
	if last := calls[len(calls)-1]; last.method != "status" || last.payload["project"] != "acme/demo" || last.payload["session_id"] != nil {
		t.Fatalf("unexpected verify_session_lease ipc payload: %#v", last)
	}
}

func TestExecFSGitAndErrorMapping(t *testing.T) {
	secret := strings.Repeat("f", 64)
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, pl := decodeIPC(t, cmd, stdin)
		switch method {
		case "exec":
			return 0, ipcOK(map[string]any{"exit_code": 0, "stdout": "tok=" + secret, "stderr": ""}), "", nil
		case "fs":
			switch pl["op"] {
			case "read":
				return 0, ipcOK(map[string]any{"path": "a.go", "content": "hi\n", "sha256": strings.Repeat("c", 64), "total_lines": 1, "lease_token": secret}), "", nil
			case "write":
				return 0, ipcOK(map[string]any{"path": "a.go", "sha256": strings.Repeat("d", 64), "size_bytes": 2}), "", nil
			case "edit":
				return 0, ipcOK(map[string]any{"path": "a.go", "sha256": strings.Repeat("e", 64), "replacements": 1}), "", nil
			case "grep":
				return 0, ipcOK(map[string]any{"matches": []any{"a.go:1:hi"}, "truncated": false}), "", nil
			case "glob":
				return 0, ipcOK(map[string]any{"matches": []any{"a.go"}, "truncated": false}), "", nil
			case "diff":
				return 0, ipcOK(map[string]any{"diff": "+hi", "truncated": false}), "", nil
			default:
				return 1, "", "unexpected fs op", nil
			}
		case "project_clone":
			return 1, `{"ok":false,"error":{"code":"ERR_RAM_LOCKED","message":"locked","key":"forge"}}`, "", nil
		default:
			return 1, "", "unexpected ipc method: " + method, nil
		}
	})
	initApp(t, app, map[string]any{"repo": "acme/demo", "options": map[string]any{"transport": "local"}}, map[string]any{})

	if ex, perr := rpc(t, app, "workspace.exec", map[string]any{
		"project_root": "acme/demo", "workspace_id": "slot-1", "session_id": "w-1", "command": []any{"go", "version"},
	}); perr != nil || strings.Contains(ex["stdout"].(string), secret) || !strings.Contains(ex["stdout"].(string), "[REDACTED]") {
		t.Fatalf("exec redaction failed: %#v err=%v", ex, perr)
	}
	if rd, perr := rpc(t, app, "workspace.fs_read", map[string]any{"project_root": "acme/demo", "workspace_id": "@main", "path": "a.go"}); perr != nil || rd["lease_token"] != nil {
		t.Fatalf("fs_read failed: %#v err=%v", rd, perr)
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
		method, pl := decodeIPC(t, cmd, stdin)
		if method != "fs" || pl["op"] != "edit" {
			t.Fatalf("expected fs edit ipc call, got method=%q payload=%#v", method, pl)
		}
		payloads = append(payloads, pl)
		return 0, ipcOK(map[string]any{"path": "a.go", "sha256": strings.Repeat("e", 64), "replacements": 2}), "", nil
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
	if len(payloads) != 1 {
		t.Fatalf("expected 1 atomic edit call, got %d", len(payloads))
	}
	if payloads[0]["target"] != nil {
		t.Fatalf("unexpected top-level target colliding with SlotFSRequest.EditTarget: %#v", payloads[0])
	}
	edits, ok := payloads[0]["edits"].([]any)
	if !ok || len(edits) != 2 {
		t.Fatalf("expected 2 edits in SlotFSRequest.edits, got %#v", payloads[0]["edits"])
	}
	e0 := edits[0].(map[string]any)
	e1 := edits[1].(map[string]any)
	if e0["target"] != "  " || e0["replacement"] != "\t" {
		t.Fatalf("expected exact whitespace edit[0], got %#v", e0)
	}
	if e1["target"] != "foo" || e1["replacement"] != " " {
		t.Fatalf("expected exact whitespace edit[1], got %#v", e1)
	}
}

func TestAcquireAndResumePopulateRepoFromSlot(t *testing.T) {
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, _ := decodeIPC(t, cmd, stdin)
		switch method {
		case "acquire":
			return 0, ipcOK(map[string]any{
				"slot_id": "slot-cross-1",
				"holder":  "root-1",
				"state":   "active",
				"repos": []any{
					map[string]any{"mode": "ro", "remote_url": "https://github.com/hanzhad/handbook.git"},
					map[string]any{"mode": "rw", "remote_url": "https://github.com/hanzhad/delivery-gate-apps.git", "branch": "fix/ado"},
				},
			}), "", nil
		case "resume":
			return 0, ipcOK(map[string]any{
				"slot_id":   "slot-cross-1",
				"holder":    "root-1",
				"state":     "active",
				"repo_root": "/projects/hanzhad/delivery-gate-apps",
			}), "", nil
		default:
			return 1, "", "unexpected ipc method: " + method, nil
		}
	})
	initApp(t, app, map[string]any{"repo": "acme/host", "options": map[string]any{"transport": "docker"}}, map[string]any{})

	acq, perr := rpc(t, app, "workspace.acquire", map[string]any{
		"project_root": "hanzhad/delivery-gate-apps", "holder": "root-1", "session_id": "w-1",
	})
	if perr != nil || acq["repo"] != "hanzhad/delivery-gate-apps" {
		t.Fatalf("acquire repo mismatch: got=%#v err=%v", acq, perr)
	}

	res, perr := rpc(t, app, "workspace.resume", map[string]any{
		"project_root": "hanzhad/delivery-gate-apps", "workspace_id": "slot-cross-1", "holder": "root-1", "session_id": "w-1",
	})
	if perr != nil || res["repo"] != "hanzhad/delivery-gate-apps" {
		t.Fatalf("resume repo mismatch: got=%#v err=%v", res, perr)
	}
}

func TestSDKAppContract(t *testing.T) {
	a := newADOApp(nil)
	sdktest.RunContract(t, a, adoMeta(), "app.json", a.extraHandlers()...)
}

func TestGuardStopRPCActiveSlotsAndInfraFailOpen(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	slotState := "active"
	failStatus := false

	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, _ := decodeIPC(t, cmd, stdin)
		if method != "status" {
			t.Fatalf("unexpected ipc method %q", method)
		}
		if failStatus {
			return 1, "", "daemon unreachable", nil
		}
		return 0, ipcOK(map[string]any{
			"slots": []any{
				map[string]any{
					"slot_id": "slot-live-1",
					"holder":  "root-stop-1",
					"state":   slotState,
					"project": "acme/demo",
					"branch":  "feat/139",
				},
			},
		}), "", nil
	})
	initApp(t, app, map[string]any{
		"repo": "acme/demo", "project_root": "acme/demo",
		"options": map[string]any{"engine_bin": "ado"},
	}, map[string]any{"state_dir": stateDir})

	stopParams := map[string]any{
		"project_root":    "acme/demo",
		"session_id":      "worker-1",
		"root_session_id": "root-stop-1",
		"head_sha":        "sha-1",
		"max_retries":     2,
	}

	// Active slot denies on calls 1..2, then allows on call 3.
	r1, perr := rpc(t, app, "guard.stop", stopParams)
	if perr != nil {
		t.Fatalf("guard.stop call 1 error: %v", perr)
	}
	d1, _ := r1["decision"].(map[string]any)
	if d1 == nil || d1["action"] != "deny" || !strings.Contains(d1["reason"].(string), "slot-live-1") {
		t.Fatalf("guard.stop call 1: expected deny slot-live-1 (1/2), got %#v", r1)
	}

	r2, perr := rpc(t, app, "guard.stop", stopParams)
	if perr != nil {
		t.Fatalf("guard.stop call 2 error: %v", perr)
	}
	d2, _ := r2["decision"].(map[string]any)
	if d2 == nil || d2["action"] != "deny" {
		t.Fatalf("guard.stop call 2: expected deny (2/2), got %#v", r2)
	}

	r3, perr := rpc(t, app, "guard.stop", stopParams)
	if perr != nil {
		t.Fatalf("guard.stop call 3 error: %v", perr)
	}
	d3, _ := r3["decision"].(map[string]any)
	if d3 == nil || d3["action"] != "allow" || !strings.Contains(strings.ToLower(d3["reason"].(string)), "retry limit") {
		t.Fatalf("guard.stop call 3: expected allow on retry limit, got %#v", r3)
	}

	// Parked slot allows stop even on a new head_sha.
	slotState = "parked"
	rParked, perr := rpc(t, app, "guard.stop", map[string]any{
		"project_root":    "acme/demo",
		"session_id":      "worker-1",
		"root_session_id": "root-stop-1",
		"head_sha":        "sha-2",
		"max_retries":     2,
	})
	if perr != nil {
		t.Fatalf("guard.stop parked error: %v", perr)
	}
	dParked, _ := rParked["decision"].(map[string]any)
	if dParked == nil || dParked["action"] != "allow" || !strings.Contains(strings.ToLower(dParked["reason"].(string)), "no open workspace leases") {
		t.Fatalf("guard.stop parked: expected allow (no open leases), got %#v", rParked)
	}

	// Daemon failure fails open with allow + warning reason.
	slotState = "active"
	failStatus = true
	rFail, perr := rpc(t, app, "guard.stop", map[string]any{
		"project_root":    "acme/demo",
		"session_id":      "worker-1",
		"root_session_id": "root-stop-1",
		"head_sha":        "sha-3",
		"max_retries":     2,
	})
	if perr != nil {
		t.Fatalf("guard.stop infra fail should fail open, got error: %v", perr)
	}
	dFail, _ := rFail["decision"].(map[string]any)
	if dFail == nil || dFail["action"] != "allow" || !strings.Contains(strings.ToLower(dFail["reason"].(string)), "warning") {
		t.Fatalf("guard.stop infra fail: expected allow with warning, got %#v", rFail)
	}
}

func TestAcquirePreservesDevcontainerMetadata(t *testing.T) {
	wantSHA := strings.Repeat("c", 64)
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, _ := decodeIPC(t, cmd, stdin)
		if method != "acquire" {
			t.Fatalf("unexpected ipc method %q", method)
		}
		return 0, ipcOK(map[string]any{
			"slot_id":             "slot-meta-1",
			"holder":              "root-1",
			"state":               "active",
			"devcontainer_source": "files",
			"devcontainer_sha256": wantSHA,
		}), "", nil
	})
	initApp(t, app, map[string]any{"options": map[string]any{"transport": "docker"}}, map[string]any{})
	res, perr := rpc(t, app, "workspace.acquire", map[string]any{
		"project_root": "acme/demo",
		"holder":       "root-1",
		"session_id":   "w-1",
	})
	if perr != nil {
		t.Fatalf("workspace.acquire failed: %v", perr)
	}
	if res["devcontainer_source"] != "files" {
		t.Errorf("devcontainer_source = %#v, want %q", res["devcontainer_source"], "files")
	}
	if res["devcontainer_sha256"] != wantSHA {
		t.Errorf("devcontainer_sha256 = %#v, want %q", res["devcontainer_sha256"], wantSHA)
	}
}

func TestStatusWithWorkspaceIDUsesSlotIDPayload(t *testing.T) {
	var calls []recordedIPC
	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		method, pl := decodeIPC(t, cmd, stdin)
		calls = append(calls, recordedIPC{cmd: cmd, method: method, payload: pl})
		if method != "status" {
			t.Fatalf("unexpected ipc method %q", method)
		}
		if len(pl) != 1 || pl["slot_id"] != "slot-xrepo-1" || pl["project"] != nil {
			return 0, ipcOK(map[string]any{"slots": []any{}}), "", nil
		}
		return 0, ipcOK(map[string]any{
			"slots": []any{
				map[string]any{
					"slot_id":        "slot-xrepo-1",
					"holder":         "root-1",
					"session_sha256": "deadbeef",
					"branch":         "fix/185-ado-skill-guard-sync",
					"state":          "active",
					"repo":           "hanzhad/delivery-gate-apps",
				},
			},
		}), "", nil
	})
	initApp(t, app, map[string]any{"options": map[string]any{"transport": "docker"}}, map[string]any{})

	res, perr := rpc(t, app, "workspace.status", map[string]any{
		"project_root": "hanzhad/delivery-gate",
		"workspace_id": "slot-xrepo-1",
	})
	if perr != nil {
		t.Fatalf("workspace.status failed: %v", perr)
	}
	if len(calls) != 1 {
		t.Fatalf("expected 1 status IPC call, got %d: %#v", len(calls), calls)
	}
	if calls[0].payload["slot_id"] != "slot-xrepo-1" {
		t.Fatalf("expected status payload slot_id=slot-xrepo-1, got %#v", calls[0].payload)
	}
	if _, hasProject := calls[0].payload["project"]; hasProject {
		t.Fatalf("expected status payload without project key, got %#v", calls[0].payload)
	}
	if len(calls[0].payload) != 1 {
		t.Fatalf("expected single-key status payload {slot_id: slot-xrepo-1}, got %#v", calls[0].payload)
	}
	leases, ok := res["workspaces"].([]any)
	if !ok || len(leases) != 1 {
		t.Fatalf("expected 1 matching lease, got %#v", res["workspaces"])
	}
	lease := leases[0].(map[string]any)
	if lease["branch"] != "fix/185-ado-skill-guard-sync" {
		t.Errorf("branch = %#v, want %q", lease["branch"], "fix/185-ado-skill-guard-sync")
	}
	if lease["repo"] != "hanzhad/delivery-gate-apps" {
		t.Errorf("repo = %#v, want %q", lease["repo"], "hanzhad/delivery-gate-apps")
	}
}

func TestStatusWithWorkspaceIDHandlesSingleSlotPayload(t *testing.T) {
	cases := []struct {
		name     string
		wid      string
		response map[string]any
		wantBr   string
		wantRepo string
	}{
		{
			name: "root slot_id with nested branches and repos",
			wid:  "slot-single-1",
			response: map[string]any{
				"slot_id":        "slot-single-1",
				"holder":         "root-1",
				"session_sha256": "deadbeef",
				"state":          "active",
				"repo_root":      "/projects/hanzhad/delivery-gate-apps",
				"branches":       map[string]any{"delivery-gate-apps": "fix/ado-single-slot"},
				"repos": []any{
					map[string]any{"mode": "ro", "remote_url": "https://github.com/hanzhad/handbook.git", "branch": "main"},
					map[string]any{"mode": "rw", "remote_url": "https://github.com/hanzhad/delivery-gate-apps.git", "branch": "fix/ado-single-slot"},
				},
			},
			wantBr:   "fix/ado-single-slot",
			wantRepo: "hanzhad/delivery-gate-apps",
		},
		{
			name: "root slot alias with flat branch and repo",
			wid:  "slot-single-2",
			response: map[string]any{
				"slot":           "slot-single-2",
				"holder":         "root-2",
				"session_sha256": "cafebabe",
				"state":          "parked",
				"branch":         "feat/slot-alias",
				"repo":           "acme/slot-repo",
			},
			wantBr:   "feat/slot-alias",
			wantRepo: "acme/slot-repo",
		},
		{
			name: "root id alias with flat branch and repo",
			wid:  "slot-single-3",
			response: map[string]any{
				"id":             "slot-single-3",
				"holder":         "root-3",
				"session_sha256": "01234567",
				"state":          "creating",
				"branch":         "feat/id-alias",
				"repo":           "acme/id-repo",
			},
			wantBr:   "feat/id-alias",
			wantRepo: "acme/id-repo",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []recordedIPC
			_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
				method, pl := decodeIPC(t, cmd, stdin)
				calls = append(calls, recordedIPC{cmd: cmd, method: method, payload: pl})
				if method != "status" {
					t.Fatalf("unexpected ipc method %q", method)
				}
				return 0, ipcOK(tc.response), "", nil
			})
			initApp(t, app, map[string]any{"options": map[string]any{"transport": "docker"}}, map[string]any{})

			res, perr := rpc(t, app, "workspace.status", map[string]any{
				"project_root": "hanzhad/delivery-gate",
				"workspace_id": tc.wid,
			})
			if perr != nil {
				t.Fatalf("workspace.status failed: %v", perr)
			}
			if len(calls) != 1 || calls[0].payload["slot_id"] != tc.wid || len(calls[0].payload) != 1 {
				t.Fatalf("expected single {slot_id: %q} status IPC call, got %#v", tc.wid, calls)
			}
			leases, ok := res["workspaces"].([]any)
			if !ok || len(leases) != 1 {
				t.Fatalf("expected 1 lease, got %#v", res["workspaces"])
			}
			lease := leases[0].(map[string]any)
			if lease["workspace_id"] != tc.wid {
				t.Errorf("workspace_id = %#v, want %q", lease["workspace_id"], tc.wid)
			}
			if lease["branch"] != tc.wantBr {
				t.Errorf("branch = %#v, want %q", lease["branch"], tc.wantBr)
			}
			if lease["repo"] != tc.wantRepo {
				t.Errorf("repo = %#v, want %q", lease["repo"], tc.wantRepo)
			}
		})
	}
}
