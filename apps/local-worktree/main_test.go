package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/local-worktree/lwstate"
	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	runGit(t, repo, "add", "hello.txt")
	runGit(t, repo, "commit", "-m", "init")
	return repo
}

type lwTestClient struct {
	enc  *json.Encoder
	dec  *json.Decoder
	done chan error
}

func newTestApp(t *testing.T) *lwTestClient {
	t.Helper()
	lw := newApp()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- sdk.Serve(context.Background(), lw, lwMeta(), inR, outW, lw.extraHandlers()...)
		_ = outW.Close()
	}()
	c := &lwTestClient{enc: json.NewEncoder(inW), dec: json.NewDecoder(outR), done: done}
	t.Cleanup(func() { _ = inW.Close(); <-done })
	return c
}

func callApp(t *testing.T, app *lwTestClient, method string, params map[string]any) map[string]any {
	t.Helper()
	resp := callAppRaw(t, app, method, params)
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("%s failed: %#v", method, resp)
	}
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("%s result is not an object: %#v", method, resp["result"])
	}
	return res
}

func callAppRaw(t *testing.T, app *lwTestClient, method string, params map[string]any) map[string]any {
	t.Helper()
	if err := app.enc.Encode(map[string]any{
		"api_version": sdk.APIVersion,
		"id":          1,
		"method":      method,
		"params":      params,
	}); err != nil {
		t.Fatalf("encode %s: %v", method, err)
	}
	var resp map[string]any
	if err := app.dec.Decode(&resp); err != nil {
		t.Fatalf("decode %s: %v", method, err)
	}
	return resp
}

func TestSDKAppContract(t *testing.T) {
	lw := newApp()
	sdktest.RunContract(t, lw, lwMeta(), "app.json", lw.extraHandlers()...)
}

func TestStdioLifecycleWorktreeFSAndGuard(t *testing.T) {
	repo := initTestRepo(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	app := newTestApp(t)
	initRes := callApp(t, app, "initialize", map[string]any{
		"app": "local-worktree",
		"config": map[string]any{
			"repo":           "acme/demo",
			"default_branch": "main",
			"project_root":   repo,
			"options":        map[string]any{},
		},
		"env": map[string]any{"state_dir": stateDir},
	})
	if initRes["version"] != "0.9.0" {
		t.Fatalf("version = %v, want 0.3.0", initRes["version"])
	}

	lease := callApp(t, app, "workspace.acquire", map[string]any{
		"project_root": repo,
		"holder":       "agent",
		"session_id":   "sess-1",
	})
	wid, _ := lease["workspace_id"].(string)
	if wid == "" || lease["state"] != "active" {
		t.Fatalf("unexpected acquire lease: %#v", lease)
	}

	// @main read-only inspection
	readMain := callApp(t, app, "workspace.fs_read", map[string]any{
		"project_root": repo,
		"workspace_id": "@main",
		"path":         "hello.txt",
	})
	if readMain["content"] != "hello world\n" {
		t.Fatalf("fs_read @main content = %q", readMain["content"])
	}

	// Write and edit inside isolated worktree with CAS check
	wr := callApp(t, app, "workspace.fs_write", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"path":         "notes.txt",
		"content":      "line one\nline two\n",
	})
	if ok, _ := wr["ok"].(bool); !ok {
		t.Fatalf("fs_write not ok: %#v", wr)
	}
	ed := callApp(t, app, "workspace.fs_edit", map[string]any{
		"project_root":    repo,
		"workspace_id":    wid,
		"path":            "notes.txt",
		"edits":           []map[string]any{{"old_string": "line two", "new_string": "line 2"}},
		"expected_sha256": wr["sha256"],
	})
	if ed["replacements"] != float64(1) {
		t.Fatalf("fs_edit replacements = %v, want 1", ed["replacements"])
	}

	// Grep, glob, and diff inside worktree
	grepRes := callApp(t, app, "workspace.fs_grep", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"pattern":      "line 2",
	})
	matches, _ := grepRes["matches"].([]any)
	if len(matches) != 1 {
		t.Fatalf("expected 1 grep match, got %#v", grepRes)
	}

	globRes := callApp(t, app, "workspace.fs_glob", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"pattern":      "*.txt",
	})
	rawPaths, _ := globRes["paths"].([]any)
	var paths []string
	for _, p := range rawPaths {
		paths = append(paths, p.(string))
	}
	if !slices.Contains(paths, "notes.txt") {
		t.Fatalf("expected notes.txt in glob paths, got %v", paths)
	}

	ex := callApp(t, app, "workspace.exec", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"command":      []string{"git", "checkout", "-b", "feat/demo"},
	})
	if ex["exit_code"] != float64(0) {
		t.Fatalf("workspace.exec failed: %#v", ex)
	}

	vLease := callApp(t, app, "workspace.verify_session_lease", map[string]any{
		"project_root": repo,
		"head_ref":     "feat/demo",
		"session_id":   "sess-1",
	})
	if valid, _ := vLease["valid"].(bool); !valid {
		t.Fatalf("expected valid session lease, got %#v", vLease)
	}

	// Guard denies local-leases and host checkout writes
	gLease := callApp(t, app, "guard.eval", map[string]any{
		"tool_name": "write_file",
		"tokens":    []string{},
		"args":      map[string]any{"TargetFile": filepath.Join(stateDir, "local-leases", wid+".json")},
		"context":   map[string]any{"project_root": repo, "state_dir": stateDir},
	})
	if dec, _ := gLease["decision"].(map[string]any); dec["action"] != "deny" {
		t.Fatalf("expected deny on local-leases, got %#v", gLease)
	}

	gHost := callApp(t, app, "guard.eval", map[string]any{
		"tool_name": "write_file",
		"tokens":    []string{},
		"args":      map[string]any{"TargetFile": filepath.Join(repo, "hello.txt")},
		"context":   map[string]any{"project_root": repo, "state_dir": stateDir},
	})
	if dec, _ := gHost["decision"].(map[string]any); dec["action"] != "deny" {
		t.Fatalf("expected deny on host checkout, got %#v", gHost)
	}

	// Park, resume, and discard-release
	parked := callApp(t, app, "workspace.park", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
		"reason":       "pause",
	})
	if parked["state"] != "parked" {
		t.Fatalf("expected parked state, got %#v", parked)
	}
	resumed := callApp(t, app, "workspace.resume", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
		"session_id":   "sess-2",
	})
	if resumed["state"] != "active" {
		t.Fatalf("expected active state after resume, got %#v", resumed)
	}
	rel := callApp(t, app, "workspace.release", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
		"discard":      true,
	})
	if released, _ := rel["ok"].(bool); !released {
		t.Fatalf("expected released=true, got %#v", rel)
	}
}

func TestGitRPCsAndReadOnlyMainRejection(t *testing.T) {
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "remote.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	runGit(t, bare, "init", "--bare", "-b", "main")

	repo := initTestRepo(t)
	runGit(t, repo, "remote", "add", "origin", bare)
	runGit(t, repo, "push", "-u", "origin", "main")
	baseSHA := runGit(t, repo, "rev-parse", "HEAD")

	stateDir := filepath.Join(tmp, "state")
	app := newTestApp(t)
	callApp(t, app, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "default_branch": "main", "project_root": repo},
		"env":    map[string]any{"state_dir": stateDir},
	})

	// @main rejects mutating workspace RPCs with PERMISSION_DENIED.
	for _, tc := range []struct {
		method string
		params map[string]any
	}{
		{"workspace.fs_write", map[string]any{"project_root": repo, "workspace_id": "@main", "path": "a.txt", "content": "x"}},
		{"workspace.fs_edit", map[string]any{"project_root": repo, "workspace_id": "@main", "path": "hello.txt", "edits": []map[string]any{{"old_string": "hello", "new_string": "hi"}}}},
		{"workspace.checkout", map[string]any{"project_root": repo, "workspace_id": "@main", "branch": "feat/x", "create": true}},
		{"workspace.fetch", map[string]any{"project_root": repo, "workspace_id": "@main", "ref": "main"}},
		{"workspace.rebase", map[string]any{"project_root": repo, "workspace_id": "@main", "onto_ref": "main"}},
		{"workspace.push", map[string]any{"project_root": repo, "workspace_id": "@main", "branch": "main"}},
	} {
		resp := callAppRaw(t, app, tc.method, tc.params)
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("%s on @main should fail", tc.method)
		}
		errObj, _ := resp["error"].(map[string]any)
		if errObj["code"] != sdk.ErrCodePermissionDenied {
			t.Fatalf("%s on @main code = %v, want %s", tc.method, errObj["code"], sdk.ErrCodePermissionDenied)
		}
	}

	lease := callApp(t, app, "workspace.acquire", map[string]any{
		"project_root": repo,
		"holder":       "agent",
		"session_id":   "sess-git",
	})
	wid := lease["workspace_id"].(string)

	callApp(t, app, "workspace.checkout", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"branch":       "feat/git-rpc",
		"create":       true,
	})
	callApp(t, app, "workspace.fs_write", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"path":         "hello.txt",
		"content":      "hello updated\n",
	})
	diffRes := callApp(t, app, "workspace.fs_diff", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
	})
	if !strings.Contains(diffRes["diff"].(string), "+hello updated") {
		t.Fatalf("unexpected fs_diff: %#v", diffRes)
	}
	callApp(t, app, "workspace.exec", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"command":      []string{"git", "add", "hello.txt"},
	})
	callApp(t, app, "workspace.exec", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"command":      []string{"git", "commit", "-m", "feat: update hello"},
	})
	headSHA := runGit(t, lease["workspace_path"].(string), "rev-parse", "HEAD")

	logRes := callApp(t, app, "workspace.commit_log", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"base_ref":     baseSHA,
	})
	commits, _ := logRes["commits"].([]any)
	if len(commits) != 1 || commits[0].(map[string]any)["oid"] != headSHA {
		t.Fatalf("unexpected commit_log: %#v", logRes)
	}

	cmpRes := callApp(t, app, "workspace.compare_commits", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"base_oid":     baseSHA,
		"head_oid":     headSHA,
	})
	files, _ := cmpRes["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["path"] != "hello.txt" {
		t.Fatalf("unexpected compare_commits: %#v", cmpRes)
	}

	ancRes := callApp(t, app, "workspace.is_ancestor", map[string]any{
		"project_root":   repo,
		"workspace_id":   wid,
		"ancestor_ref":   baseSHA,
		"descendant_ref": headSHA,
	})
	if isAnc, _ := ancRes["is_ancestor"].(bool); !isAnc {
		t.Fatalf("expected baseSHA to be ancestor of headSHA: %#v", ancRes)
	}

	callApp(t, app, "workspace.push", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"branch":       "feat/git-rpc",
	})
	callApp(t, app, "workspace.fetch", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"ref":          "main",
	})
	rebRes := callApp(t, app, "workspace.rebase", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"onto_ref":     "origin/main",
	})
	if rebRes["exit_code"] != float64(0) {
		t.Fatalf("rebase failed: %#v", rebRes)
	}

	// Leading '-' in git arg rejected with INVALID.
	badResp := callAppRaw(t, app, "workspace.checkout", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"branch":       "--bad-branch",
	})
	if errObj, _ := badResp["error"].(map[string]any); errObj["code"] != sdk.ErrCodeInvalid {
		t.Fatalf("expected INVALID for leading '-', got %#v", badResp)
	}

	callApp(t, app, "workspace.release", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
		"discard":      true,
	})
}

func TestReleaseGuardsDirtyBreakerAndReceipts(t *testing.T) {
	repo := initTestRepo(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	app := newTestApp(t)
	callApp(t, app, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "default_branch": "main", "project_root": repo},
		"env":    map[string]any{"state_dir": stateDir},
	})

	lease := callApp(t, app, "workspace.acquire", map[string]any{
		"project_root": repo,
		"holder":       "agent",
		"session_id":   "sess-rel",
	})
	wid := lease["workspace_id"].(string)
	wt := lease["workspace_path"].(string)

	// Holder mismatch rejected with PERMISSION_DENIED.
	badHolder := callAppRaw(t, app, "workspace.park", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "other-agent",
	})
	if errObj, _ := badHolder["error"].(map[string]any); errObj["code"] != sdk.ErrCodePermissionDenied {
		t.Fatalf("expected PERMISSION_DENIED on holder mismatch, got %#v", badHolder)
	}

	// Dirty worktree blocks non-discard release.
	callApp(t, app, "workspace.fs_write", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"path":         "dirty.txt",
		"content":      "uncommitted\n",
	})
	dirtyResp := callAppRaw(t, app, "workspace.release", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
	})
	if ok, _ := dirtyResp["ok"].(bool); ok {
		t.Fatalf("expected dirty worktree release to fail")
	}

	// Commit on branch -> now RECEIPT_MISSING blocks release.
	callApp(t, app, "workspace.checkout", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"branch":       "feat/rel",
		"create":       true,
	})
	runGit(t, wt, "add", "dirty.txt")
	runGit(t, wt, "commit", "-m", "feat: add dirty")
	headSHA := runGit(t, wt, "rev-parse", "HEAD")

	noReceipt := callAppRaw(t, app, "workspace.release", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
	})
	if errObj, _ := noReceipt["error"].(map[string]any); !strings.Contains(errObj["message"].(string), "RECEIPT_MISSING") {
		t.Fatalf("expected RECEIPT_MISSING, got %#v", noReceipt)
	}

	// Circuit breaker blocks release.
	st := lwstate.NewLocalState(stateDir)
	breakerPath := filepath.Join(st.BreakersDir, "b1.json")
	if _, err := st.WriteJSON(breakerPath, map[string]any{"repo": "acme/demo", "workspace_id": wid, "pr": 42}); err != nil {
		t.Fatalf("write breaker: %v", err)
	}
	cbResp := callAppRaw(t, app, "workspace.release", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
	})
	if errObj, _ := cbResp["error"].(map[string]any); !strings.Contains(errObj["message"].(string), "CIRCUIT_BREAKER") {
		t.Fatalf("expected CIRCUIT_BREAKER, got %#v", cbResp)
	}
	if err := os.Remove(breakerPath); err != nil {
		t.Fatalf("remove breaker: %v", err)
	}

	// Valid receipt unlocks clean release.
	rcPath := filepath.Join(st.ReceiptsDir, lwstate.SHA256Str("acme/demo\n"+headSHA)+".json")
	if _, err := st.WriteJSON(rcPath, map[string]any{
		"repo":          "acme/demo",
		"head_sha":      headSHA,
		"status":        "MERGED",
		"allow_release": true,
	}); err != nil {
		t.Fatalf("write receipt: %v", err)
	}
	rel := callApp(t, app, "workspace.release", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"holder":       "agent",
	})
	if released, _ := rel["ok"].(bool); !released {
		t.Fatalf("expected released=true with valid receipt, got %#v", rel)
	}
}

func TestWritableRootsAndStdioRoundtrip(t *testing.T) {
	tmp := t.TempDir()
	repo := initTestRepo(t)
	stateDir := filepath.Join(tmp, "state")

	// Default worktrees dir
	appDef := newTestApp(t)
	callApp(t, appDef, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "project_root": repo, "options": map[string]any{}},
		"env":    map[string]any{"state_dir": stateDir},
	})
	wrDef := callApp(t, appDef, "workspace.writable_roots", map[string]any{"project_root": repo})
	wantDef, _ := lwstate.RealPathBestEffort(filepath.Join(stateDir, "worktrees"))
	if got := wrDef["writable_roots"].([]any)[0].(string); got != wantDef {
		t.Fatalf("default writable_roots = %q, want %q", got, wantDef)
	}

	// Relative worktrees_dir
	appRel := newTestApp(t)
	callApp(t, appRel, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "options": map[string]any{"worktrees_dir": ".wt"}},
		"env":    map[string]any{"state_dir": stateDir},
	})
	wrRel := callApp(t, appRel, "workspace.writable_roots", map[string]any{"project_root": repo})
	wantRel, _ := lwstate.RealPathBestEffort(filepath.Join(repo, ".wt"))
	if got := wrRel["writable_roots"].([]any)[0].(string); got != wantRel {
		t.Fatalf("relative writable_roots = %q, want %q", got, wantRel)
	}

	// Absolute worktrees_dir
	absWt := filepath.Join(tmp, "custom-wt")
	appAbs := newTestApp(t)
	callApp(t, appAbs, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "options": map[string]any{"worktrees_dir": absWt}},
		"env":    map[string]any{"state_dir": stateDir},
	})
	wrAbs := callApp(t, appAbs, "workspace.writable_roots", map[string]any{"project_root": repo})
	wantAbs, _ := lwstate.RealPathBestEffort(absWt)
	if got := wrAbs["writable_roots"].([]any)[0].(string); got != wantAbs {
		t.Fatalf("absolute writable_roots = %q, want %q", got, wantAbs)
	}

	// Full stdio RunCLI roundtrip
	var inBuf bytes.Buffer
	for _, f := range []map[string]any{
		{"api_version": 1, "id": 1, "method": "initialize", "params": map[string]any{}},
		{"api_version": 1, "id": 2, "method": "workspace.resolve_project_root", "params": map[string]any{"raw_path": "."}},
		{"api_version": 1, "id": 3, "method": "shutdown", "params": map[string]any{}},
	} {
		b, _ := json.Marshal(f)
		inBuf.Write(b)
		inBuf.WriteByte('\n')
	}
	var outBuf bytes.Buffer
	if code := sdk.RunCLI(newApp(), lwMeta(), []string{"--stdio"}, &inBuf, &outBuf, newApp().extraHandlers()...); code != 0 {
		t.Fatalf("RunCLI exited with %d", code)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d: %s", len(lines), outBuf.String())
	}
}

func TestWritableRootsDefaultStateDirAndConfiguredWorktreesDir(t *testing.T) {
	repo := initTestRepo(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	// Default: $STATE_DIR/worktrees.
	appDefault := newTestApp(t)
	callApp(t, appDefault, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "project_root": repo, "default_branch": "main"},
		"env":    map[string]any{"state_dir": stateDir},
	})
	wrDefault := callApp(t, appDefault, "workspace.writable_roots", map[string]any{"project_root": repo})
	rootsDefault, _ := wrDefault["writable_roots"].([]any)
	wantDefault, _ := lwstate.RealPathBestEffort(filepath.Join(stateDir, "worktrees"))
	if len(rootsDefault) != 1 || rootsDefault[0].(string) != wantDefault {
		t.Fatalf("default writable_roots = %#v, want [%q]", rootsDefault, wantDefault)
	}

	// Configured absolute worktrees_dir.
	customAbs := filepath.Join(t.TempDir(), "custom-worktrees")
	appAbs := newTestApp(t)
	callApp(t, appAbs, "initialize", map[string]any{
		"app": "local-worktree",
		"config": map[string]any{
			"repo": "acme/demo", "project_root": repo, "default_branch": "main",
			"options": map[string]any{"worktrees_dir": customAbs},
		},
		"env": map[string]any{"state_dir": stateDir},
	})
	wrAbs := callApp(t, appAbs, "workspace.writable_roots", map[string]any{"project_root": repo})
	rootsAbs, _ := wrAbs["writable_roots"].([]any)
	wantAbs, _ := lwstate.RealPathBestEffort(customAbs)
	if len(rootsAbs) != 1 || rootsAbs[0].(string) != wantAbs {
		t.Fatalf("configured absolute writable_roots = %#v, want [%q]", rootsAbs, wantAbs)
	}

	// Configured relative worktrees_dir resolves against project_root.
	appRel := newTestApp(t)
	callApp(t, appRel, "initialize", map[string]any{
		"app": "local-worktree",
		"config": map[string]any{
			"repo": "acme/demo", "project_root": repo, "default_branch": "main",
			"options": map[string]any{"worktrees_dir": ".custom-wt"},
		},
		"env": map[string]any{"state_dir": stateDir},
	})
	wrRel := callApp(t, appRel, "workspace.writable_roots", map[string]any{"project_root": repo})
	rootsRel, _ := wrRel["writable_roots"].([]any)
	wantRel, _ := lwstate.RealPathBestEffort(filepath.Join(repo, ".custom-wt"))
	if len(rootsRel) != 1 || rootsRel[0].(string) != wantRel {
		t.Fatalf("configured relative writable_roots = %#v, want [%q]", rootsRel, wantRel)
	}
}

func TestGuardStopRPCActiveLeaseAndReleaseFlow(t *testing.T) {
	repo := initTestRepo(t)
	stateDir := filepath.Join(t.TempDir(), "state")

	app := newTestApp(t)
	callApp(t, app, "initialize", map[string]any{
		"app":    "local-worktree",
		"config": map[string]any{"repo": "acme/demo", "project_root": repo, "default_branch": "main"},
		"env":    map[string]any{"state_dir": stateDir},
	})

	// Acquire an active worktree lease for sess-stop-1.
	acq := callApp(t, app, "workspace.acquire", map[string]any{
		"project_root": repo,
		"holder":       "worker-1",
		"session_id":   "sess-stop-1",
	})
	wid := acq["workspace_id"].(string)

	// Other session is not blocked by sess-stop-1's lease.
	otherRes := callApp(t, app, "guard.stop", map[string]any{
		"project_root": repo,
		"session_id":   "other-session",
		"head_sha":     "sha-1",
		"max_retries":  2,
	})
	otherDec, _ := otherRes["decision"].(map[string]any)
	if otherDec == nil || otherDec["action"] != "allow" {
		t.Fatalf("other session should be allowed, got %#v", otherRes)
	}

	// Same session is denied for calls 1..2, then allowed on call 3.
	stopParams := map[string]any{
		"project_root": repo,
		"session_id":   "sess-stop-1",
		"head_sha":     "sha-1",
		"max_retries":  2,
	}
	r1 := callApp(t, app, "guard.stop", stopParams)
	d1, _ := r1["decision"].(map[string]any)
	if d1 == nil || d1["action"] != "deny" || !strings.Contains(d1["reason"].(string), wid) {
		t.Fatalf("guard.stop call 1: expected deny for %s (1/2), got %#v", wid, r1)
	}
	r2 := callApp(t, app, "guard.stop", stopParams)
	d2, _ := r2["decision"].(map[string]any)
	if d2 == nil || d2["action"] != "deny" {
		t.Fatalf("guard.stop call 2: expected deny (2/2), got %#v", r2)
	}
	r3 := callApp(t, app, "guard.stop", stopParams)
	d3, _ := r3["decision"].(map[string]any)
	if d3 == nil || d3["action"] != "allow" || !strings.Contains(strings.ToLower(d3["reason"].(string)), "retry limit") {
		t.Fatalf("guard.stop call 3: expected allow on retry limit, got %#v", r3)
	}

	// Parking the lease allows stop even on a new head_sha.
	callApp(t, app, "workspace.park", map[string]any{
		"project_root": repo,
		"workspace_id": wid,
		"reason":       "done",
	})
	afterPark := callApp(t, app, "guard.stop", map[string]any{
		"project_root": repo,
		"session_id":   "sess-stop-1",
		"head_sha":     "sha-2",
		"max_retries":  2,
	})
	dPark, _ := afterPark["decision"].(map[string]any)
	if dPark == nil || dPark["action"] != "allow" || !strings.Contains(strings.ToLower(dPark["reason"].(string)), "no open workspace leases") {
		t.Fatalf("guard.stop after park: expected allow (no open leases), got %#v", afterPark)
	}
}
