package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adostate"
)

func TestStaticNoOperatorInvocationInMain(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}

	ipcCalls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Op":
					pos := fset.Position(sel.Pos())
					t.Errorf("main.go:%d invokes forbidden TTY-gated Op() helper", pos.Line)
				case "IPC":
					ipcCalls++
				}
			}
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				val, unqErr := strconv.Unquote(node.Value)
				if unqErr != nil {
					return true
				}
				if val == "operator" || val == "--slot" || val == "--session" {
					pos := fset.Position(node.Pos())
					t.Errorf("main.go:%d contains forbidden CLI token %q", pos.Line, val)
				}
			}
		}
		return true
	})

	if ipcCalls == 0 {
		t.Fatalf("expected main.go to invoke client.IPC(), found 0 calls")
	}
}

func TestMockTransportContractAllWorkspaceRPCs(t *testing.T) {
	headSHA := strings.Repeat("a", 40)
	baseSHA := strings.Repeat("b", 40)
	repo := "acme/demo"

	var totalCalls int
	var methodsSeen []string

	_, app := makeApp(t, func(cmd []string, stdin string) (int, string, string, error) {
		totalCalls++
		for _, arg := range cmd {
			if arg == "operator" {
				t.Errorf("forbidden operator subcommand in cmd: %v", cmd)
			}
			if arg == "--slot" || arg == "--session" {
				t.Errorf("forbidden flag %q in cmd: %v", arg, cmd)
			}
		}
		if len(cmd) == 0 || cmd[len(cmd)-1] != "ipc" {
			t.Fatalf("expected final CLI arg to be ipc, got %v", cmd)
		}

		var env struct {
			Method    string         `json:"method"`
			RequestID string         `json:"request_id"`
			Payload   map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(stdin), &env); err != nil {
			t.Fatalf("invalid IPC stdin JSON: %v (raw=%q)", err, stdin)
		}
		if env.Method == "" || !strings.HasPrefix(env.RequestID, "dg-") {
			t.Fatalf("invalid IPC envelope header: method=%q request_id=%q", env.Method, env.RequestID)
		}
		if env.Payload == nil {
			t.Fatalf("IPC payload must be a JSON object for method %q", env.Method)
		}
		if _, leaked := env.Payload["lease_token"]; leaked {
			t.Errorf("IPC method %q leaked lease_token in payload: %#v", env.Method, env.Payload)
		}

		if env.Method == "status" {
			for _, badKey := range []string{"slot", "session_id", "session", "--slot", "--session"} {
				if _, exists := env.Payload[badKey]; exists {
					t.Errorf("status IPC payload must not include %q: %#v", badKey, env.Payload)
				}
			}
		}

		methodsSeen = append(methodsSeen, env.Method)
		switch env.Method {
		case "project_clone":
			return 0, ipcOK(map[string]any{"cloned": true}), "", nil
		case "acquire":
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "holder": "root-1", "state": "active", "branch": "main"}), "", nil
		case "resume":
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "holder": "root-1", "state": "active", "branch": "feat/x"}), "", nil
		case "status":
			return 0, ipcOK(map[string]any{
				"slots": []any{map[string]any{
					"slot_id": "slot-1", "holder": "root-1", "state": "active",
					"branch": "feat/x", "head_sha": headSHA,
					"session_sha256": adostate.SHA256Hex("worker-1"),
				}},
			}), "", nil
		case "exec":
			return 0, ipcOK(map[string]any{"exit_code": 0, "stdout": "ok", "stderr": ""}), "", nil
		case "fs":
			switch env.Payload["op"] {
			case "read":
				return 0, ipcOK(map[string]any{"path": "a.go", "content": "package main\n", "sha256": strings.Repeat("c", 64), "total_lines": 1}), "", nil
			case "grep":
				return 0, ipcOK(map[string]any{"matches": []any{}, "truncated": false}), "", nil
			case "glob":
				return 0, ipcOK(map[string]any{"matches": []any{"a.go"}, "truncated": false}), "", nil
			case "diff":
				return 0, ipcOK(map[string]any{"diff": "", "truncated": false}), "", nil
			case "write":
				return 0, ipcOK(map[string]any{"path": "a.go", "sha256": strings.Repeat("d", 64), "bytes": 1}), "", nil
			case "edit":
				return 0, ipcOK(map[string]any{"path": "a.go", "sha256": strings.Repeat("e", 64), "replacements": 1}), "", nil
			case "log":
				return 0, ipcOK(map[string]any{"commits": []any{}}), "", nil
			case "compare":
				return 0, ipcOK(map[string]any{"diff": "", "truncated": false}), "", nil
			default:
				t.Fatalf("unexpected fs op: %#v", env.Payload)
			}
		case "park":
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "state": "parked"}), "", nil
		case "release":
			return 0, ipcOK(map[string]any{"slot_id": "slot-1", "released": true}), "", nil
		default:
			t.Fatalf("unexpected IPC method: %q", env.Method)
		}
		return 1, "", "unreachable", nil
	})

	initApp(t, app, map[string]any{"repo": repo, "options": map[string]any{"transport": "docker"}}, map[string]any{})

	calls := []struct {
		method string
		params map[string]any
	}{
		{"workspace.project_clone", map[string]any{"repo": repo}},
		{"workspace.acquire", map[string]any{"project_root": repo, "holder": "root-1", "session_id": "worker-1"}},
		{"workspace.resume", map[string]any{"project_root": repo, "workspace_id": "slot-1", "holder": "root-1", "session_id": "worker-1"}},
		{"workspace.status", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1"}},
		{"workspace.verify_session_lease", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "head_ref": "feat/x"}},
		{"workspace.exec", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "command": []any{"true"}}},
		{"workspace.fs_read", map[string]any{"project_root": repo, "workspace_id": "@main", "path": "a.go"}},
		{"workspace.fs_grep", map[string]any{"project_root": repo, "workspace_id": "@main", "pattern": "main"}},
		{"workspace.fs_glob", map[string]any{"project_root": repo, "workspace_id": "@main", "pattern": "*.go"}},
		{"workspace.fs_diff", map[string]any{"project_root": repo, "workspace_id": "slot-1"}},
		{"workspace.fs_write", map[string]any{"project_root": repo, "workspace_id": "slot-1", "path": "a.go", "content": "x"}},
		{"workspace.fs_edit", map[string]any{"project_root": repo, "workspace_id": "slot-1", "path": "a.go", "edits": []any{map[string]any{"target": "x", "replacement": "y"}}}},
		{"workspace.commit_log", map[string]any{"project_root": repo, "workspace_id": "slot-1", "base_ref": "main"}},
		{"workspace.compare_commits", map[string]any{"project_root": repo, "workspace_id": "slot-1", "base_oid": baseSHA, "head_oid": headSHA}},
		{"workspace.fetch", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "ref": "main"}},
		{"workspace.checkout", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "branch": "feat/x"}},
		{"workspace.is_ancestor", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "ancestor_ref": "main"}},
		{"workspace.rebase", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "onto_ref": "main"}},
		{"workspace.push", map[string]any{"project_root": repo, "workspace_id": "slot-1", "session_id": "worker-1", "branch": "feat/x"}},
		{"workspace.park", map[string]any{"project_root": repo, "workspace_id": "slot-1", "holder": "root-1"}},
		{"workspace.release", map[string]any{"project_root": repo, "workspace_id": "slot-1", "holder": "root-1", "discard": true}},
	}

	for _, c := range calls {
		if _, perr := rpc(t, app, c.method, c.params); perr != nil {
			t.Fatalf("RPC %s returned error: %v", c.method, perr)
		}
	}

	if totalCalls != len(calls) {
		t.Fatalf("expected %d IPC calls, got %d", len(calls), totalCalls)
	}
	for _, want := range []string{"project_clone", "acquire", "resume", "status", "exec", "fs", "park", "release"} {
		if !slices.Contains(methodsSeen, want) {
			t.Fatalf("expected IPC method %q to be exercised, saw %v", want, methodsSeen)
		}
	}
}

func runHeadless(t *testing.T, bin string, args []string, stdin string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s %v timed out: %v", bin, args, ctx.Err())
	}
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("spawn %s %v failed: %v", bin, args, err)
	return -1, "", ""
}

func TestLiveBinaryContractHeadless(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("ADO_CONTRACT_BIN"))
	if bin == "" {
		t.Log("ADO_CONTRACT_BIN not set; live binary contract check not requested")
		return
	}

	// Verify headless help output for root and ipc subcommand.
	for _, args := range [][]string{{"--help"}, {"ipc", "--help"}} {
		rc, out, errOut := runHeadless(t, bin, args, "")
		if rc != 0 {
			t.Fatalf("%s %v exited %d: stdout=%q stderr=%q", bin, args, rc, out, errOut)
		}
		if strings.TrimSpace(out+errOut) == "" {
			t.Fatalf("%s %v produced empty help output", bin, args)
		}
	}

	// Verify headless IPC envelope response for an unknown method returns structured JSON error.
	req, _ := json.Marshal(map[string]any{
		"method":     "__contract_unknown_method__",
		"request_id": "dg-contract-1",
		"payload":    map[string]any{},
	})
	_, out, errOut := runHeadless(t, bin, []string{"ipc"}, string(req)+"\n")
	raw := strings.TrimSpace(out)
	if !strings.HasPrefix(raw, "{") {
		t.Fatalf("expected JSON IPC response on stdout, got stdout=%q stderr=%q", out, errOut)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal IPC response failed: %v (stdout=%q)", err, out)
	}
	if okFlag, exists := resp["ok"].(bool); !exists || okFlag {
		t.Fatalf("expected ok=false for unknown IPC method, got %#v", resp)
	}
	if _, hasErr := resp["error"]; !hasErr {
		t.Fatalf("expected error field in IPC response, got %#v", resp)
	}
}

func TestSkillAndAgentsDocsSyncWithCurrentADOCLI(t *testing.T) {
	agentsRaw, err := os.ReadFile("AGENTS.md")
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	agents := string(agentsRaw)
	for _, want := range []string{
		"ado project_clone",
		"ado auth-unlock --key",
		".devcontainer/agent-devcontainer/profile.json",
	} {
		if !strings.Contains(agents, want) {
			t.Errorf("AGENTS.md must contain %q", want)
		}
	}
	for _, forbidden := range []string{
		"ado project clone",
		"profiles.json",
		"devcontainer-orchestrator auth-unlock",
	} {
		if strings.Contains(agents, forbidden) {
			t.Errorf("AGENTS.md must not contain stale token %q", forbidden)
		}
	}

	skillRaw, err := os.ReadFile("SKILL.md")
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	skill := string(skillRaw)
	if !strings.Contains(skill, "ado auth-unlock --key") {
		t.Errorf("SKILL.md must contain %q", "ado auth-unlock --key")
	}
	if strings.Contains(skill, "devcontainer-orchestrator auth-unlock") {
		t.Errorf("SKILL.md must not contain stale token %q", "devcontainer-orchestrator auth-unlock")
	}
}

func TestWorkspaceIDKeysPriorityInAppJSON(t *testing.T) {
	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var manifest struct {
		Guard struct {
			PayloadMapping struct {
				WorkspaceIDKeys []string `json:"workspace_id_keys"`
			} `json:"payload_mapping"`
		} `json:"guard"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	keys := manifest.Guard.PayloadMapping.WorkspaceIDKeys
	slotIdx := slices.Index(keys, "slot_id")
	wsIdx := slices.Index(keys, "workspace_id")
	targetIdx := slices.Index(keys, "target")
	if slotIdx < 0 || wsIdx < 0 || targetIdx < 0 {
		t.Fatalf("workspace_id_keys must contain slot_id, workspace_id, and target, got %v", keys)
	}
	if slotIdx >= targetIdx {
		t.Errorf("workspace_id_keys must list slot_id (index %d) before target (index %d): %v", slotIdx, targetIdx, keys)
	}
	if wsIdx >= targetIdx {
		t.Errorf("workspace_id_keys must list workspace_id (index %d) before target (index %d): %v", wsIdx, targetIdx, keys)
	}
}
