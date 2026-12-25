package adoguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

)

func TestGuardCLIOperatorSubcommandsBlocked(t *testing.T) {
	ctx := map[string]any{"session_id": "worker-1", "root_session_id": "coord-1"}
	for _, cmd := range []string{
		"devcontainer-orchestrator auth-unlock --key forge",
		"ado auth-unlock --key forge",
		"devcontainer-orchestrator daemon start",
		"ado daemon",
		"ado pause slot-1",
		"devcontainer-orchestrator quota list",
		"ado rescue purge slot-1",
		"ado reap",
		"ado core down",
		"ado core update",
		"ado quiesce --mode rpc",
		"devcontainer-orchestrator quiesce",
	} {
		res := Eval(map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": cmd},
			"context":   ctx,
		}, "")
		if res.Decision == nil || res.Decision.Action != "deny" {
			t.Fatalf("expected deny for operator cmd %q, got %#v", cmd, res.Decision)
		}
	}
}

func TestGuardCoordinatorBarrierMCPAndCLI(t *testing.T) {
	coordCtx := map[string]any{
		"is_coordinator":  true,
		"session_id":      "coord-1",
		"root_session_id": "coord-1",
	}

	// MCP v2 short names and legacy slot_* names must all be denied for coordinator.
	for _, tool := range []string{"write", "edit", "put", "slot_write", "slot_edit", "slot_put"} {
		res := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_id": "slot-1", "path": "a.go", "content": "x"},
			"context":   coordCtx,
		}, "")
		if res.Decision == nil || res.Decision.Action != "deny" {
			t.Fatalf("expected coordinator deny for MCP tool %s, got %#v", tool, res.Decision)
		}
	}

	// MCP exec and slot_exec with mutating command must be denied for coordinator.
	for _, tool := range []string{"exec", "slot_exec"} {
		res := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_id": "slot-1", "command": []any{"git", "commit", "-m", "x"}},
			"context":   coordCtx,
		}, "")
		if res.Decision == nil || res.Decision.Action != "deny" {
			t.Fatalf("expected coordinator deny for MCP %s git commit, got %#v", tool, res.Decision)
		}
	}

	// CLI write/edit/put and mutating exec must be denied for coordinator.
	for _, cmd := range []string{
		"ado write slot-1 --path a.go --content x",
		"devcontainer-orchestrator edit slot-1 --path a.go",
		"ado put slot-1 --path a.go",
		"ado exec slot-1 -- git commit -m x",
	} {
		res := Eval(map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": cmd},
			"context":   coordCtx,
		}, "")
		if res.Decision == nil || res.Decision.Action != "deny" {
			t.Fatalf("expected coordinator deny for CLI %q, got %#v", cmd, res.Decision)
		}
	}

	// Read-only CLI status with matching session is allowed.
	res := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado status --session coord-1"},
		"context":   coordCtx,
	}, "")
	if res.Decision != nil {
		t.Fatalf("expected nil decision for coordinator status with session, got %#v", res.Decision)
	}
}

func TestGuardCLIForceInjectsWorkerSession(t *testing.T) {
	workerCtx := map[string]any{
		"is_coordinator":  false,
		"session_id":      "worker-42",
		"root_session_id": "coord-99",
	}

	// Missing --session on exec with -- separator must inject --session BEFORE --.
	res := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado exec slot-1 -- go test ./..."},
		"context":   workerCtx,
	}, "")
	if res.Decision == nil || res.Decision.Action != "rewrite" {
		t.Fatalf("expected rewrite, got %#v", res.Decision)
	}
	want := "ado exec slot-1 --session worker-42 -- go test ./..."
	if derefStr(res.Decision.RewrittenCommand) != want {
		t.Fatalf("rewritten_command = %q, want %q", derefStr(res.Decision.RewrittenCommand), want)
	}

	// Missing --session on devcontainer-orchestrator write must inject --session worker-42.
	res2 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "devcontainer-orchestrator write slot-1 --path a.go"},
		"context":   workerCtx,
	}, "")
	if res2.Decision == nil || res2.Decision.Action != "rewrite" || !strings.Contains(derefStr(res2.Decision.RewrittenCommand), "--session worker-42") {
		t.Fatalf("expected --session worker-42 rewrite, got %#v", res2.Decision)
	}

	// Spoofed --session must be denied.
	res3 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado write slot-1 --session evil-999 --path a.go"},
		"context":   workerCtx,
	}, "")
	if res3.Decision == nil || res3.Decision.Action != "deny" {
		t.Fatalf("expected deny for spoofed --session, got %#v", res3.Decision)
	}

	// Matching --session already present must pass through (decision == nil).
	res4 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado write slot-1 --session worker-42 --path a.go"},
		"context":   workerCtx,
	}, "")
	if res4.Decision != nil {
		t.Fatalf("expected nil decision when matching --session present, got %#v", res4.Decision)
	}

	// Acquire rewrites generic --holder and injects --session.
	res5 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado acquire --project acme/demo --holder agent"},
		"context":   workerCtx,
	}, "")
	if res5.Decision == nil || res5.Decision.Action != "rewrite" {
		t.Fatalf("expected rewrite on acquire generic holder, got %#v", res5.Decision)
	}
	if !strings.Contains(derefStr(res5.Decision.RewrittenCommand), "--holder coord-99") || !strings.Contains(derefStr(res5.Decision.RewrittenCommand), "--session worker-42") {
		t.Fatalf("unexpected acquire rewrite: %q", derefStr(res5.Decision.RewrittenCommand))
	}
}

func TestGuardSecretsAndMCPSessionBinding(t *testing.T) {
	// lease_token key in args denied.
	res := Eval(map[string]any{
		"tool_name": "exec",
		"args":      map[string]any{"slot_id": "slot-1", "lease_token": "abc"},
		"context":   map[string]any{"session_id": "w1"},
	}, "/tmp/dg-state/agent-devcontainers-tokens")
	if res.Decision == nil || res.Decision.Action != "deny" {
		t.Fatalf("expected deny for lease_token, got %#v", res.Decision)
	}

	// Protected engine path denied.
	res2 := Eval(map[string]any{
		"tool_name": "read_file",
		"args":      map[string]any{"Path": "/var/run/devcontainer-orchestrator/orchestrator.sock"},
		"context":   map[string]any{"session_id": "w1"},
	}, "")
	if res2.Decision == nil || res2.Decision.Action != "deny" {
		t.Fatalf("expected deny for orchestrator.sock, got %#v", res2.Decision)
	}

	// MCP acquire with generic holder rewrites to root_session_id.
	res3 := Eval(map[string]any{
		"tool_name": "acquire",
		"args":      map[string]any{"project": "acme/demo", "holder": "agent"},
		"context":   map[string]any{"session_id": "w1", "root_session_id": "root-1"},
	}, "")
	if res3.Decision == nil || res3.Decision.Action != "rewrite" {
		t.Fatalf("expected rewrite for generic holder, got %#v", res3.Decision)
	}
	if res3.Decision.RewrittenArgs["holder"] != "root-1" || res3.Decision.RewrittenArgs["session_id"] != "root-1" {
		t.Fatalf("unexpected rewritten_args: %#v", res3.Decision.RewrittenArgs)
	}

	// Foreign holder denied.
	res4 := Eval(map[string]any{
		"tool_name": "acquire",
		"args":      map[string]any{"project": "acme/demo", "holder": "foreign-id"},
		"context":   map[string]any{"session_id": "w1", "root_session_id": "root-1"},
	}, "")
	if res4.Decision == nil || res4.Decision.Action != "deny" {
		t.Fatalf("expected deny for foreign holder, got %#v", res4.Decision)
	}
}

func TestManifestAndManagedDocsSwarmCLIContract(t *testing.T) {
	appDir := filepath.Dir(".")
	parentDir := filepath.Join(appDir, "..")
	rawManifest, err := os.ReadFile(filepath.Join(parentDir, "app.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	guard := manifest["guard"].(map[string]any)
	if guard["needs_tickets"] != false {
		t.Fatalf("expected guard.needs_tickets=false, got %#v", guard["needs_tickets"])
	}
	cmds := guard["trigger_commands"].([]any)
	hasADO, hasDO := false, false
	for _, c := range cmds {
		if c == "ado" {
			hasADO = true
		}
		if c == "devcontainer-orchestrator" {
			hasDO = true
		}
	}
	if !hasADO || !hasDO {
		t.Fatalf("expected both ado and devcontainer-orchestrator in trigger_commands: %#v", cmds)
	}

	for _, doc := range []string{"AGENTS.md", "SKILL.md"} {
		body, err := os.ReadFile(filepath.Join(parentDir, doc))
		if err != nil {
			t.Fatal(err)
		}
		txt := string(body)
		if !strings.Contains(txt, "agent-devcontainers-orchestrator_mcp") {
			t.Fatalf("%s must reference agent-devcontainers-orchestrator_mcp", doc)
		}
		if !strings.Contains(txt, "/swarm") || !strings.Contains(txt, "ado") {
			t.Fatalf("%s must document CLI usage for /swarm", doc)
		}
	}
}

func TestGuardChainedShellCommandDoesNotBypassCLI(t *testing.T) {
	coordCtx := map[string]any{"is_coordinator": true, "session_id": "coord-1", "root_session_id": "coord-1"}
	res := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado status --session coord-1 && ado write slot-1 --path a.go"},
		"context":   coordCtx,
	}, "")
	if res.Decision == nil || res.Decision.Action != "deny" {
		t.Fatalf("expected deny for chained coordinator write, got %#v", res.Decision)
	}

	workerCtx := map[string]any{"is_coordinator": false, "session_id": "worker-1", "root_session_id": "coord-1"}
	res2 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado status --session worker-1 && ado auth-unlock --key forge"},
		"context":   workerCtx,
	}, "")
	if res2.Decision == nil || res2.Decision.Action != "deny" {
		t.Fatalf("expected deny for chained operator auth-unlock, got %#v", res2.Decision)
	}
}

func TestGuardCoordinatorBarrierUnwrapsShellExec(t *testing.T) {
	coordCtx := map[string]any{"is_coordinator": true, "session_id": "coord-1", "root_session_id": "coord-1"}

	res := Eval(map[string]any{
		"tool_name": "exec",
		"args":      map[string]any{"slot_id": "slot-1", "command": []any{"sh", "-c", "git commit -m x"}},
		"context":   coordCtx,
	}, "")
	if res.Decision == nil || res.Decision.Action != "deny" {
		t.Fatalf("expected deny for MCP sh -c git commit, got %#v", res.Decision)
	}

	res2 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": `ado exec slot-1 -- sh -c "git commit -m x"`},
		"context":   coordCtx,
	}, "")
	if res2.Decision == nil || res2.Decision.Action != "deny" {
		t.Fatalf("expected deny for CLI sh -c git commit, got %#v", res2.Decision)
	}

	for _, cmd := range []string{
		"ado exec slot-1 rm a.go",
		"ado exec --slot slot-1 rm a.go",
		"ado exec --slot slot-1 git commit -m x",
	} {
		res3 := Eval(map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": cmd},
			"context":   coordCtx,
		}, "")
		if res3.Decision == nil || res3.Decision.Action != "deny" {
			t.Fatalf("expected deny for CLI exec %q without -- separator, got %#v", cmd, res3.Decision)
		}
	}
}

func TestGuardCLISessionRewriteDoesNotBypassDenyOrAsk(t *testing.T) {
	workerCtx := map[string]any{"is_coordinator": false, "session_id": "worker-42", "root_session_id": "coord-99"}

	res := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado exec slot-1 --lease-token tok -- ls"},
		"context":   workerCtx,
	}, "")
	if res.Decision == nil || res.Decision.Action != "deny" {
		t.Fatalf("expected deny for exec --lease-token without --session, got %#v", res.Decision)
	}

	res2 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado release slot-1 --discard"},
		"context":   workerCtx,
	}, "")
	if res2.Decision == nil || res2.Decision.Action != "ask" {
		t.Fatalf("expected ask for release --discard without --session, got %#v", res2.Decision)
	}

	res3 := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado park slot-1"},
		"context":   workerCtx,
	}, "")
	if res3.Decision == nil || res3.Decision.Action != "ask" {
		t.Fatalf("expected ask for park without --reason or --session, got %#v", res3.Decision)
	}
}

func TestGuardMCPSessionIDInjectionAllTools(t *testing.T) {
	tools := []string{
		"exec", "write", "edit", "put", "read", "grep", "glob", "diff", "park", "release",
		"slot_exec", "slot_write", "slot_edit", "slot_put", "slot_read", "slot_grep", "slot_glob", "slot_diff", "slot_park", "slot_release",
		"mcp_agent_devcontainers_orchestrator_exec",
	}
	holderTools := map[string]bool{
		"park": true, "release": true, "slot_park": true, "slot_release": true,
	}
	workerCtx := map[string]any{
		"is_coordinator":  false,
		"session_id":      "worker-42",
		"root_session_id": "root-99",
	}
	fallbackCtx := map[string]any{
		"is_coordinator": false,
		"session_id":     "solo-7",
	}

	for _, tool := range tools {
		t.Run(tool+"/omitted_injects_root_session", func(t *testing.T) {
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      map[string]any{"slot_id": "slot-1"},
				"context":   workerCtx,
			}, "")
			if res.Decision == nil || res.Decision.Action != "rewrite" {
				t.Fatalf("expected rewrite for %s with omitted session_id, got %#v", tool, res.Decision)
			}
			if got := res.Decision.RewrittenArgs["session_id"]; got != "root-99" {
				t.Fatalf("rewritten session_id for %s = %#v, want %q", tool, got, "root-99")
			}
		})

		t.Run(tool+"/ctx_session_rewrites_to_root_session", func(t *testing.T) {
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      map[string]any{"slot_id": "slot-1", "session_id": "worker-42"},
				"context":   workerCtx,
			}, "")
			if res.Decision == nil || res.Decision.Action != "rewrite" {
				t.Fatalf("expected rewrite for %s with ctx session_id, got %#v", tool, res.Decision)
			}
			if got := res.Decision.RewrittenArgs["session_id"]; got != "root-99" {
				t.Fatalf("rewritten session_id for %s = %#v, want %q", tool, got, "root-99")
			}
		})

		t.Run(tool+"/fallback_to_session_id_without_root", func(t *testing.T) {
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      map[string]any{"slot_id": "slot-1"},
				"context":   fallbackCtx,
			}, "")
			if res.Decision == nil || res.Decision.Action != "rewrite" {
				t.Fatalf("expected rewrite for %s with fallback session_id, got %#v", tool, res.Decision)
			}
			if got := res.Decision.RewrittenArgs["session_id"]; got != "solo-7" {
				t.Fatalf("rewritten session_id for %s = %#v, want %q", tool, got, "solo-7")
			}
		})

		t.Run(tool+"/matching_root_session_passes_through", func(t *testing.T) {
			args := map[string]any{"slot_id": "slot-1", "session_id": "root-99"}
			if holderTools[tool] {
				args["holder"] = "root-99"
			}
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      args,
				"context":   workerCtx,
			}, "")
			if res.Decision != nil {
				t.Fatalf("expected nil decision for %s with matching root session_id, got %#v", tool, res.Decision)
			}
		})
	}
}

func TestGuardMCPSessionIDRejectsForeignAndMissingContext(t *testing.T) {
	tools := []string{
		"exec", "write", "edit", "put", "read", "grep", "glob", "diff", "park", "release",
		"slot_exec", "slot_write", "slot_edit", "slot_put", "slot_read", "slot_grep", "slot_glob", "slot_diff", "slot_park", "slot_release",
	}
	workerCtx := map[string]any{
		"is_coordinator":  false,
		"session_id":      "worker-42",
		"root_session_id": "root-99",
	}

	for _, tool := range tools {
		t.Run(tool+"/foreign_session_denied", func(t *testing.T) {
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      map[string]any{"slot_id": "slot-1", "session_id": "foreign-999"},
				"context":   workerCtx,
			}, "")
			if res.Decision == nil || res.Decision.Action != "deny" {
				t.Fatalf("expected deny for %s with foreign session_id, got %#v", tool, res.Decision)
			}
		})

		t.Run(tool+"/missing_context_session_denied", func(t *testing.T) {
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      map[string]any{"slot_id": "slot-1"},
				"context":   map[string]any{"is_coordinator": false},
			}, "")
			if res.Decision == nil || res.Decision.Action != "deny" {
				t.Fatalf("expected deny for %s with empty context session, got %#v", tool, res.Decision)
			}
		})
	}
}

func TestEvalStopActiveLeasesRetryCountingAndTerminalStates(t *testing.T) {
	stateDir := t.TempDir()

	// No open leases -> allow.
	emptyRes := EvalStop(map[string]any{
		"session_id": "sess-a",
		"head_sha":   "sha-a",
		"events":     []any{},
	}, stateDir)
	if emptyRes.Decision == nil || emptyRes.Decision.Action != "allow" || !strings.Contains(strings.ToLower(emptyRes.Decision.Reason), "no open workspace leases") {
		t.Fatalf("expected allow with no open leases, got %#v", emptyRes.Decision)
	}

	// Active slot denies until max_retries is reached, then allows.
	openParams := map[string]any{
		"session_id":  "sess-a",
		"head_sha":    "sha-a",
		"max_retries": 2,
		"events": []any{
			map[string]any{"workspace_id": "slot-1", "action": "acquire", "stop_status": ""},
		},
	}
	res1 := EvalStop(openParams, stateDir)
	if res1.Decision == nil || res1.Decision.Action != "deny" || !strings.Contains(res1.Decision.Reason, "slot-1")  {
		t.Fatalf("call 1: expected deny for slot-1 (1/2), got %#v", res1.Decision)
	}
	res2 := EvalStop(openParams, stateDir)
	if res2.Decision == nil || res2.Decision.Action != "deny" || !strings.Contains(res2.Decision.Reason, "slot-1")  {
		t.Fatalf("call 2: expected deny for slot-1 (2/2), got %#v", res2.Decision)
	}
	res3 := EvalStop(openParams, stateDir)
	if res3.Decision == nil || res3.Decision.Action != "allow" || !strings.Contains(strings.ToLower(res3.Decision.Reason), "retry limit") {
		t.Fatalf("call 3: expected allow on retry limit, got %#v", res3.Decision)
	}

	// Verify retry counter persisted under stateDir/stop-retries.
	matches, _ := filepath.Glob(filepath.Join(stateDir, "stop-retries-*.json"))
	if len(matches) == 0 {
		t.Fatalf("expected retry state file under %s", filepath.Join(stateDir, "stop-retries"))
	}

	// New head_sha resets retry count.
	resNewSHA := EvalStop(map[string]any{
		"session_id":  "sess-a",
		"head_sha":    "sha-b",
		"max_retries": 2,
		"events": []any{
			map[string]any{"workspace_id": "slot-1", "action": "acquire", "stop_status": ""},
		},
	}, stateDir)
	if resNewSHA.Decision == nil || resNewSHA.Decision.Action != "deny"  {
		t.Fatalf("new head_sha: expected deny (1/2), got %#v", resNewSHA.Decision)
	}

	// Closed / terminal leases allow stop.
	closedRes := EvalStop(map[string]any{
		"session_id": "sess-a",
		"head_sha":   "sha-c",
		"events": []any{
			map[string]any{"workspace_id": "slot-1", "action": "acquire", "stop_status": ""},
			map[string]any{"workspace_id": "slot-1", "action": "release", "stop_status": ""},
			map[string]any{"workspace_id": "slot-2", "action": "acquire"},
			map[string]any{"workspace_id": "slot-2", "action": "park"},
		},
	}, stateDir)
	if closedRes.Decision == nil || closedRes.Decision.Action != "allow" || !strings.Contains(strings.ToLower(closedRes.Decision.Reason), "no open workspace leases") {
		t.Fatalf("closed slots: expected allow, got %#v", closedRes.Decision)
	}
}

func TestGuardDedicatedSlotAskRuleMCPAndCLI(t *testing.T) {
	workerCtx := map[string]any{
		"is_coordinator":  false,
		"session_id":      "worker-42",
		"root_session_id": "root-99",
	}

	// MCP acquire and slot_acquire with slot_class="dedicated" must return ask
	// even when holder/session_id are omitted (rewrite must not bypass ask).
	for _, tool := range []string{"acquire", "slot_acquire", "mcp_agent_devcontainers_orchestrator_acquire"} {
		for _, val := range []string{"dedicated", "DEDICATED", "  dedicated  "} {
			res := Eval(map[string]any{
				"tool_name": tool,
				"args":      map[string]any{"slot_class": val},
				"context":   workerCtx,
			}, "")
			if res.Decision == nil || res.Decision.Action != "ask" {
				t.Fatalf("expected ask for %s slot_class=%q (omitted session), got %#v", tool, val, res.Decision)
			}

			resBound := Eval(map[string]any{
				"tool_name": tool,
				"args": map[string]any{
					"slot_class": val,
					"holder":     "root-99",
					"session_id": "root-99",
				},
				"context": workerCtx,
			}, "")
			if resBound.Decision == nil || resBound.Decision.Action != "ask" {
				t.Fatalf("expected ask for %s slot_class=%q (matching session), got %#v", tool, val, resBound.Decision)
			}
		}

		// Deny checks must run before ask on dedicated acquire/slot_acquire.
		resEmptyCtx := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_class": "dedicated"},
			"context":   map[string]any{"is_coordinator": false},
		}, "")
		if resEmptyCtx.Decision == nil || resEmptyCtx.Decision.Action != "deny" {
			t.Fatalf("expected deny for %s slot_class=dedicated with empty context, got %#v", tool, resEmptyCtx.Decision)
		}

		resForeignHolder := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_class": "dedicated", "holder": "foreign-holder", "session_id": "root-99"},
			"context":   workerCtx,
		}, "")
		if resForeignHolder.Decision == nil || resForeignHolder.Decision.Action != "deny" {
			t.Fatalf("expected deny for %s slot_class=dedicated with foreign holder, got %#v", tool, resForeignHolder.Decision)
		}

		resForeignSession := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_class": "dedicated", "holder": "root-99", "session_id": "foreign-session"},
			"context":   workerCtx,
		}, "")
		if resForeignSession.Decision == nil || resForeignSession.Decision.Action != "deny" {
			t.Fatalf("expected deny for %s slot_class=dedicated with foreign session_id, got %#v", tool, resForeignSession.Decision)
		}
	}

	// Non-dedicated slot_class values and unrelated keys containing "dedicated" must NOT ask.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"standard", map[string]any{"slot_class": "standard", "holder": "root-99", "session_id": "root-99"}},
		{"ephemeral", map[string]any{"slot_class": "ephemeral", "holder": "root-99", "session_id": "root-99"}},
		{"omitted", map[string]any{"project": "acme/demo", "holder": "root-99", "session_id": "root-99"}},
		{"project_named_dedicated", map[string]any{"project": "acme/dedicated", "holder": "root-99", "session_id": "root-99"}},
		{"holder_named_dedicated_no_slot_class", map[string]any{"inline_json": `{"name":"dedicated"}`, "holder": "root-99", "session_id": "root-99"}},
		{"substring_not_dedicated", map[string]any{"slot_class": "dedicated-ish", "holder": "root-99", "session_id": "root-99"}},
	} {
		t.Run("no_ask/"+tc.name, func(t *testing.T) {
			res := Eval(map[string]any{
				"tool_name": "acquire",
				"args":      tc.args,
				"context":   workerCtx,
			}, "")
			if res.Decision != nil && res.Decision.Action == "ask" {
				t.Fatalf("unexpected ask for %s: %#v", tc.name, res.Decision)
			}
		})
	}

	// CLI acquire with --slot-class dedicated must return ask before rewrite.
	for _, cmd := range []string{
		"ado acquire --slot-class dedicated",
		"ado acquire --slot-class=dedicated",
		`devcontainer-orchestrator acquire --slot-class "dedicated"`,
		"ado acquire --slot-class 'DEDICATED' --project acme/demo",
	} {
		res := Eval(map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": cmd},
			"context":   workerCtx,
		}, "")
		if res.Decision == nil || res.Decision.Action != "ask" {
			t.Fatalf("expected ask for CLI %q, got %#v", cmd, res.Decision)
		}
	}

	// CLI acquire with --slot-class standard must NOT ask.
	resStd := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado acquire --slot-class standard --session worker-42"},
		"context":   workerCtx,
	}, "")
	if resStd.Decision != nil {
		t.Fatalf("expected nil decision for CLI standard acquire, got %#v", resStd.Decision)
	}
}

func TestGuardRenewRegisteredAndSessionBound(t *testing.T) {
	if got := normToolName("mcp_agent_devcontainers_orchestrator_renew"); got != "renew" {
		t.Fatalf("normToolName(renew) = %q, want %q", got, "renew")
	}
	if got := normToolName("mcp_agent_devcontainers_orchestrator_slot_renew"); got != "slot_renew" {
		t.Fatalf("normToolName(slot_renew) = %q, want %q", got, "slot_renew")
	}

	workerCtx := map[string]any{
		"is_coordinator":  false,
		"session_id":      "worker-42",
		"root_session_id": "root-99",
	}

	for _, tool := range []string{"renew", "slot_renew"} {
		res := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_id": "slot-1"},
			"context":   workerCtx,
		}, "")
		if res.Decision == nil || res.Decision.Action != "rewrite" {
			t.Fatalf("expected rewrite for %s with omitted holder/session_id, got %#v", tool, res.Decision)
		}
		if res.Decision.RewrittenArgs["holder"] != "root-99" || res.Decision.RewrittenArgs["session_id"] != "root-99" {
			t.Fatalf("unexpected rewritten_args for %s: %#v", tool, res.Decision.RewrittenArgs)
		}

		resForeign := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_id": "slot-1", "holder": "foreign-1", "session_id": "root-99"},
			"context":   workerCtx,
		}, "")
		if resForeign.Decision == nil || resForeign.Decision.Action != "deny" {
			t.Fatalf("expected deny for %s with foreign holder, got %#v", tool, resForeign.Decision)
		}

		resOK := Eval(map[string]any{
			"tool_name": tool,
			"args":      map[string]any{"slot_id": "slot-1", "holder": "root-99", "session_id": "root-99"},
			"context":   workerCtx,
		}, "")
		if resOK.Decision != nil {
			t.Fatalf("expected nil decision for %s with matching holder/session_id, got %#v", tool, resOK.Decision)
		}
	}

	// CLI renew injects --session and blocks spoofed --session.
	resCLI := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado renew slot-1 --ttl 3600"},
		"context":   workerCtx,
	}, "")
	if resCLI.Decision == nil || resCLI.Decision.Action != "rewrite" || !strings.Contains(derefStr(resCLI.Decision.RewrittenCommand), "--session worker-42") {
		t.Fatalf("expected --session worker-42 rewrite for CLI renew, got %#v", resCLI.Decision)
	}

	resSpoof := Eval(map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "ado renew slot-1 --session evil-9"},
		"context":   workerCtx,
	}, "")
	if resSpoof.Decision == nil || resSpoof.Decision.Action != "deny" {
		t.Fatalf("expected deny for spoofed --session on CLI renew, got %#v", resSpoof.Decision)
	}
}

func TestManifestDedicatedAskRulesAndRenewRegistration(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "app.json"))
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var manifest struct {
		Guard struct {
			MCPToolSuffixes []string `json:"mcp_tool_suffixes"`
			TriggerTools    []string `json:"trigger_tools"`
			AskRules        []struct {
				Action  string   `json:"action"`
				Target  string   `json:"target"`
				Tools   []string `json:"tools"`
				Pattern string   `json:"pattern"`
				Reason  string   `json:"reason"`
			} `json:"ask_rules"`
		} `json:"guard"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}

	for _, tool := range []string{"renew", "slot_renew"} {
		if !slices.Contains(manifest.Guard.MCPToolSuffixes, tool) {
			t.Errorf("mcp_tool_suffixes missing %q", tool)
		}
		if !slices.Contains(manifest.Guard.TriggerTools, tool) {
			t.Errorf("trigger_tools missing %q", tool)
		}
	}

	var mcpRe, cliRe *regexp.Regexp
	for _, r := range manifest.Guard.AskRules {
		if r.Action != "ask" {
			t.Errorf("expected ask action on rule %q, got %q", r.Pattern, r.Action)
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			t.Fatalf("invalid regex %q: %v", r.Pattern, err)
		}
		if r.Target == "all_args" && slices.Contains(r.Tools, "acquire") && slices.Contains(r.Tools, "slot_acquire") {
			mcpRe = re
		}
		if r.Target == "exec" {
			cliRe = re
		}
	}
	if mcpRe == nil {
		t.Fatalf("missing all_args ask rule for acquire/slot_acquire in app.json")
	}
	if cliRe == nil {
		t.Fatalf("missing exec ask rule in app.json")
	}

	for _, s := range []string{"dedicated", "DEDICATED", "  dedicated  "} {
		if !mcpRe.MatchString(s) {
			t.Errorf("mcp ask rule should match %q", s)
		}
	}
	for _, s := range []string{"standard", "ephemeral", "dedicated-vm", "my-dedicated"} {
		if mcpRe.MatchString(s) {
			t.Errorf("mcp ask rule must NOT match %q", s)
		}
	}

	for _, s := range []string{
		"ado acquire --slot-class dedicated",
		"ado acquire --slot-class=dedicated",
		"devcontainer-orchestrator acquire --slot-class 'dedicated'",
		`devcontainer-orchestrator acquire --slot-class "dedicated"`,
		`ado acquire --slot-class " dedicated "`,
		`echo '{"slot_class":"dedicated"}' | ado ipc`,
		`echo '{"slot_class":" dedicated "}' | ado ipc`,
		`ado acquire --stdin-json '{"slot_class": "dedicated"}'`,
		"ado ipc <<'EOF'\n{\"slot_class\": \"dedicated\"}\nEOF",
	} {
		if !cliRe.MatchString(s) {
			t.Errorf("cli ask rule should match %q", s)
		}
	}
	for _, s := range []string{
		"ado acquire --slot-class standard",
		"ado acquire --slot-class dedicated-vm",
		"ado acquire --slot-class=dedicated-ish",
		"ado acquire --project acme/dedicated",
		`echo '{"slot_class":"standard"}' | ado ipc`,
		`echo '{"slot_class":"dedicated-vm"}' | ado ipc`,
	} {
		if cliRe.MatchString(s) {
			t.Errorf("cli ask rule must NOT match %q", s)
		}
	}
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
