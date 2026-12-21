package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
	"github.com/hanzhad/delivery-gate-apps/internal/sdk/sdktest"
)

func runRPC(t *testing.T, initParams map[string]any, requests []map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		err := newApp().ServeStdio(inR, outW)
		_ = outW.Close()
		errCh <- err
	}()

	writeFrame := func(frame map[string]any) {
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal frame: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	br := bufio.NewReader(outR)
	readFrame := func() map[string]any {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("unmarshal frame %q: %v", string(line), err)
		}
		return msg
	}

	if initParams == nil {
		initParams = map[string]any{"app": "local-checkout-sync"}
	}
	writeFrame(map[string]any{"api_version": 1, "id": 1, "method": "initialize", "params": initParams})
	initResp := readFrame()
	if ok, _ := initResp["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	responses := make([]map[string]any, 0, len(requests))
	for i, req := range requests {
		frame := map[string]any{"api_version": 1, "id": i + 2}
		for k, v := range req {
			frame[k] = v
		}
		writeFrame(frame)
		responses = append(responses, readFrame())
	}

	writeFrame(map[string]any{"api_version": 1, "id": len(requests) + 2, "method": "shutdown", "params": map[string]any{}})
	shutResp := readFrame()
	if ok, _ := shutResp["ok"].(bool); !ok {
		t.Fatalf("shutdown failed: %#v", shutResp)
	}
	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeStdio returned error: %v", err)
	}
	return initResp, responses
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func setupSyncRepos(t *testing.T) (localDir, remoteHead string) {
	t.Helper()
	root := t.TempDir()
	bareDir := filepath.Join(root, "origin.git")
	seedDir := filepath.Join(root, "seed")
	localDir = filepath.Join(root, "local")

	runGit(t, "", "init", "--bare", "--initial-branch=main", bareDir)
	runGit(t, "", "clone", bareDir, seedDir)
	runGit(t, seedDir, "checkout", "-B", "main")
	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write seed README: %v", err)
	}
	runGit(t, seedDir, "add", "README.md")
	runGit(t, seedDir, "commit", "-m", "initial commit")
	runGit(t, seedDir, "push", "-u", "origin", "main")

	runGit(t, "", "clone", "--branch", "main", bareDir, localDir)

	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("update seed README: %v", err)
	}
	runGit(t, seedDir, "add", "README.md")
	runGit(t, seedDir, "commit", "-m", "upstream merge")
	runGit(t, seedDir, "push", "origin", "main")
	remoteHead = runGit(t, seedDir, "rev-parse", "HEAD")
	return localDir, remoteHead
}

func TestInitializeDescribeAndShutdown(t *testing.T) {
	initResp, resps := runRPC(t, nil, []map[string]any{
		{"method": "action.describe", "params": map[string]any{}},
	})
	initRes := initResp["result"].(map[string]any)
	if initRes["name"] != "local-checkout-sync" {
		t.Fatalf("unexpected app name: %#v", initRes)
	}
	provides, _ := initRes["provides"].([]any)
	if len(provides) != 1 || provides[0] != "hooks" {
		t.Fatalf("expected provides=[hooks], got %#v", provides)
	}
	syncMeta := resps[0]["result"].(map[string]any)["actions"].(map[string]any)["sync"].(map[string]any)
	if syncMeta["read_only"] != false || syncMeta["mutating"] != true {
		t.Fatalf("unexpected sync metadata: %#v", syncMeta)
	}
}

func TestSyncFastForwardsCleanCheckoutOnAfterMerge(t *testing.T) {
	localDir, remoteHead := setupSyncRepos(t)

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "sync",
				"event": map[string]any{
					"stage":        "merge",
					"when":         "after",
					"project_root": localDir,
					"base_branch":  "main",
					"read_only":    false,
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("expected ok response, got %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("expected continue with nil verdict, got %#v", res)
	}
	gotHead := runGit(t, localDir, "rev-parse", "HEAD")
	if gotHead != remoteHead {
		t.Fatalf("expected local checkout HEAD %s, got %s", remoteHead, gotHead)
	}
}

func TestSyncReturnsWarningNeverErrorOnDirtyTree(t *testing.T) {
	localDir, remoteHead := setupSyncRepos(t)
	beforeHead := runGit(t, localDir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(localDir, "README.md"), []byte("local uncommitted edit\n"), 0o644); err != nil {
		t.Fatalf("dirty local checkout: %v", err)
	}

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "sync",
				"event": map[string]any{
					"stage":        "merge",
					"when":         "after",
					"project_root": localDir,
					"base_branch":  "main",
					"read_only":    false,
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("dirty checkout must return warning, never RPC error: %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("dirty checkout must continue without tightening, got %#v", res)
	}
	reason, _ := res["reason"].(string)
	if strings.TrimSpace(reason) == "" || !strings.Contains(strings.ToLower(reason), "dirty") {
		t.Fatalf("expected warning reason mentioning dirty tree, got %#v", res)
	}
	gotHead := runGit(t, localDir, "rev-parse", "HEAD")
	if gotHead != beforeHead || gotHead == remoteHead {
		t.Fatalf("dirty checkout should not advance HEAD: before=%s got=%s remote=%s", beforeHead, gotHead, remoteHead)
	}
}

func TestSyncReturnsWarningNeverErrorOnDivergedTree(t *testing.T) {
	localDir, remoteHead := setupSyncRepos(t)
	if err := os.WriteFile(filepath.Join(localDir, "LOCAL.txt"), []byte("diverged\n"), 0o644); err != nil {
		t.Fatalf("write LOCAL.txt: %v", err)
	}
	runGit(t, localDir, "add", "LOCAL.txt")
	runGit(t, localDir, "commit", "-m", "local diverged commit")
	divergedHead := runGit(t, localDir, "rev-parse", "HEAD")

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "sync",
				"event": map[string]any{
					"stage":        "merge",
					"when":         "after",
					"project_root": localDir,
					"base_branch":  "main",
					"read_only":    false,
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("diverged checkout must return warning, never RPC error: %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("diverged checkout must continue without tightening, got %#v", res)
	}
	reason, _ := res["reason"].(string)
	if strings.TrimSpace(reason) == "" {
		t.Fatalf("expected non-empty warning reason on diverged tree, got %#v", res)
	}
	gotHead := runGit(t, localDir, "rev-parse", "HEAD")
	if gotHead != divergedHead || gotHead == remoteHead {
		t.Fatalf("diverged checkout should stay at %s, got %s", divergedHead, gotHead)
	}
}

func TestSyncSkipsOnReadOnlyOrNonDefaultBranch(t *testing.T) {
	localDir, remoteHead := setupSyncRepos(t)
	beforeHead := runGit(t, localDir, "rev-parse", "HEAD")

	_, resps := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "sync",
				"event": map[string]any{
					"stage":        "merge",
					"when":         "after",
					"project_root": localDir,
					"base_branch":  "main",
					"read_only":    true,
				},
			},
		},
	})
	if ok, _ := resps[0]["ok"].(bool); !ok {
		t.Fatalf("read_only sync failed: %#v", resps[0])
	}
	res := resps[0]["result"].(map[string]any)
	if res["decision"] != "continue" || res["verdict"] != nil {
		t.Fatalf("expected continue on read_only, got %#v", res)
	}
	if got := runGit(t, localDir, "rev-parse", "HEAD"); got != beforeHead || got == remoteHead {
		t.Fatalf("read_only sync must not mutate checkout: got %s", got)
	}

	runGit(t, localDir, "checkout", "-b", "feat/other")
	_, resps2 := runRPC(t, nil, []map[string]any{
		{
			"method": "action.run",
			"params": map[string]any{
				"action": "sync",
				"event": map[string]any{
					"stage":        "merge",
					"when":         "after",
					"project_root": localDir,
					"base_branch":  "main",
					"read_only":    false,
				},
			},
		},
	})
	if ok, _ := resps2[0]["ok"].(bool); !ok {
		t.Fatalf("branch mismatch sync must return warning, got %#v", resps2[0])
	}
	res2 := resps2[0]["result"].(map[string]any)
	if res2["decision"] != "continue" || res2["verdict"] != nil {
		t.Fatalf("expected continue on branch mismatch, got %#v", res2)
	}
	if reason, _ := res2["reason"].(string); strings.TrimSpace(reason) == "" {
		t.Fatalf("expected warning reason on branch mismatch, got %#v", res2)
	}
}

func TestUnknownActionReturnsError(t *testing.T) {
	_, resps := runRPC(t, nil, []map[string]any{
		{"method": "action.run", "params": map[string]any{"action": "other", "event": map[string]any{}}},
		{"method": "action.run", "params": map[string]any{"action": "", "event": map[string]any{}}},
	})
	for i, r := range resps {
		if ok, _ := r["ok"].(bool); ok {
			t.Fatalf("case %d expected error, got %#v", i, r)
		}
		if r["error"].(map[string]any)["code"] != "UNKNOWN_ACTION" {
			t.Fatalf("case %d expected UNKNOWN_ACTION, got %#v", i, r["error"])
		}
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunSDKAppContract(t, ".", func() *sdk.App {
		return newApp()
	})
}
