package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
	"github.com/hanzhad/delivery-gate/sdk/sdktest"
)

func evalGuard(t *testing.T, params map[string]any) sdk.GuardResult {
	t.Helper()
	var g sdk.Guard = newApp()
	res, err := g.Eval(context.Background(), params)
	if err != nil {
		t.Fatalf("Eval(%#v) returned unexpected error: %v", params, err)
	}
	return res
}

func assertDecisionAction(t *testing.T, label string, res sdk.GuardResult, wantAction string) {
	t.Helper()
	if res.Decision == nil {
		t.Fatalf("%s: got nil decision, want action %q", label, wantAction)
	}
	if res.Decision.Action != wantAction {
		t.Fatalf("%s: got action %q (reason=%q), want %q", label, res.Decision.Action, res.Decision.Reason, wantAction)
	}
	if strings.TrimSpace(res.Decision.Reason) == "" {
		t.Fatalf("%s: expected non-empty reason for action %q", label, wantAction)
	}
}

func assertAllowed(t *testing.T, label string, res sdk.GuardResult) {
	t.Helper()
	if res.Decision != nil && res.Decision.Action != "allow" {
		t.Fatalf("%s: got action %q (reason=%q), want no-match or allow", label, res.Decision.Action, res.Decision.Reason)
	}
}

func TestHostExecDefaultAskMode(t *testing.T) {
	binaries := []string{"node", "npm", "npx", "yarn", "pnpm", "bun", "deno"}
	tools := []struct {
		name   string
		argKey string
	}{
		{name: "Bash", argKey: "command"},
		{name: "run_command", argKey: "CommandLine"},
		{name: "Shell", argKey: "command"},
	}

	for _, tool := range tools {
		for _, bin := range binaries {
			label := tool.name + "/" + bin
			res := evalGuard(t, map[string]any{
				"tool_name": tool.name,
				"tokens":    []string{bin, "--version"},
				"args":      map[string]any{tool.argKey: bin + " --version"},
				"options":   map[string]any{},
			})
			assertDecisionAction(t, label, res, "ask")
		}
	}
}

func TestHostExecDenyMode(t *testing.T) {
	cases := []struct {
		tool   string
		argKey string
		cmd    string
		tokens []string
	}{
		{tool: "Bash", argKey: "command", cmd: "node index.js", tokens: []string{"node", "index.js"}},
		{tool: "run_command", argKey: "CommandLine", cmd: "npm install express", tokens: []string{"npm", "install", "express"}},
		{tool: "Shell", argKey: "command", cmd: "npx vitest run", tokens: []string{"npx", "vitest", "run"}},
		{tool: "Bash", argKey: "command", cmd: "pnpm build", tokens: []string{"pnpm", "build"}},
		{tool: "run_command", argKey: "CommandLine", cmd: "deno test", tokens: []string{"deno", "test"}},
	}

	for _, tc := range cases {
		res := evalGuard(t, map[string]any{
			"tool_name": tc.tool,
			"tokens":    tc.tokens,
			"args":      map[string]any{tc.argKey: tc.cmd},
			"options":   map[string]any{"mode": "deny"},
		})
		assertDecisionAction(t, tc.tool+":"+tc.cmd, res, "deny")
	}
}

func TestWindowsExtensionsAndQuotedPaths(t *testing.T) {
	cases := []struct {
		name   string
		tool   string
		argKey string
		cmd    string
		tokens []string
		mode   string
	}{
		{
			name:   "node_exe_uppercase",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    "NODE.EXE app.js",
			tokens: []string{"NODE.EXE", "app.js"},
			mode:   "ask",
		},
		{
			name:   "npm_cmd",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    "npm.cmd ci",
			tokens: []string{"npm.cmd", "ci"},
			mode:   "deny",
		},
		{
			name:   "npx_ps1",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    "npx.ps1 eslint .",
			tokens: []string{"npx.ps1", "eslint", "."},
			mode:   "ask",
		},
		{
			name:   "yarn_bat",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    "yarn.bat test",
			tokens: []string{"yarn.bat", "test"},
			mode:   "ask",
		},
		{
			name:   "quoted_windows_path_with_spaces",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    `"C:\Program Files\nodejs\node.exe" script.js`,
			tokens: []string{`C:\Program Files\nodejs\node.exe`, "script.js"},
			mode:   "deny",
		},
		{
			name:   "single_quoted_windows_npm_cmd",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    `'C:\Program Files\nodejs\npm.cmd' run build`,
			tokens: []string{`C:\Program Files\nodejs\npm.cmd`, "run", "build"},
			mode:   "ask",
		},
		{
			name:   "quoted_posix_path_with_spaces",
			tool:   "Bash",
			argKey: "command",
			cmd:    `"/opt/my tools/bin/deno" run main.ts`,
			tokens: []string{"/opt/my tools/bin/deno", "run", "main.ts"},
			mode:   "deny",
		},
		{
			name:   "tokens_fallback_when_args_empty",
			tool:   "Bash",
			argKey: "command",
			cmd:    "",
			tokens: []string{`C:\Tools\bun.exe`, "run", "index.ts"},
			mode:   "ask",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{}
			if tc.cmd != "" {
				args[tc.argKey] = tc.cmd
			}
			res := evalGuard(t, map[string]any{
				"tool_name": tc.tool,
				"tokens":    tc.tokens,
				"args":      args,
				"options":   map[string]any{"mode": tc.mode},
			})
			assertDecisionAction(t, tc.name, res, tc.mode)
		})
	}
}

func TestChainedAndWrappedShellSegments(t *testing.T) {
	blocked := []struct {
		name   string
		cmd    string
		tokens []string
	}{
		{
			name:   "and_chain",
			cmd:    "echo ok && node x.js",
			tokens: []string{"echo", "ok"},
		},
		{
			name:   "semicolon_chain",
			cmd:    "cd /tmp; npm install",
			tokens: []string{"cd", "/tmp"},
		},
		{
			name:   "or_chain",
			cmd:    "false || npx tsc --noEmit",
			tokens: []string{"false"},
		},
		{
			name:   "pipe_chain",
			cmd:    "cat data.json | node transform.js",
			tokens: []string{"cat", "data.json"},
		},
		{
			name:   "chained_quoted_windows_path",
			cmd:    `echo ready && "C:\Program Files\nodejs\node.exe" -e "process.exit(0)"`,
			tokens: []string{"echo", "ready"},
		},
		{
			name:   "env_assignment_prefix",
			cmd:    "NODE_ENV=production node server.js",
			tokens: []string{"NODE_ENV=production", "node", "server.js"},
		},
		{
			name:   "env_wrapper",
			cmd:    "env FOO=bar npm test",
			tokens: []string{"env", "FOO=bar", "npm", "test"},
		},
	}

	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "Bash",
				"tokens":    tc.tokens,
				"args":      map[string]any{"command": tc.cmd},
				"options":   map[string]any{"mode": "deny"},
			})
			assertDecisionAction(t, tc.name, res, "deny")
		})
	}

	benign := []struct {
		name   string
		cmd    string
		tokens []string
	}{
		{name: "echo_mentions_node", cmd: "echo node", tokens: []string{"echo", "node"}},
		{name: "git_commit_mentions_npm", cmd: `git commit -m "update npm lockfile"`, tokens: []string{"git", "commit", "-m", "update npm lockfile"}},
		{name: "grep_mentions_deno", cmd: "grep deno README.md", tokens: []string{"grep", "deno", "README.md"}},
		{name: "go_test", cmd: "go test ./...", tokens: []string{"go", "test", "./..."}},
	}

	for _, tc := range benign {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "Bash",
				"tokens":    tc.tokens,
				"args":      map[string]any{"command": tc.cmd},
				"options":   map[string]any{"mode": "deny"},
			})
			assertAllowed(t, tc.name, res)
		})
	}
}

func TestMCPAndExemptToolsAllowed(t *testing.T) {
	cases := []struct {
		name    string
		tool    string
		args    map[string]any
		options map[string]any
	}{
		{
			name:    "default_exec_exempt",
			tool:    "exec",
			args:    map[string]any{"command": "node index.js"},
			options: map[string]any{"mode": "deny"},
		},
		{
			name:    "default_slot_exec_exempt",
			tool:    "slot_exec",
			args:    map[string]any{"command": "npm test"},
			options: map[string]any{"mode": "deny"},
		},
		{
			name:    "mcp_prefixed_exec_always_exempt",
			tool:    "mcp_container_exec",
			args:    map[string]any{"command": "node index.js"},
			options: map[string]any{"mode": "deny", "exempt_tools": []string{}},
		},
		{
			name:    "mcp_prefixed_run_always_exempt",
			tool:    "mcp_sandbox_run",
			args:    map[string]any{"command": "pnpm install"},
			options: map[string]any{"mode": "deny", "exempt_tools": []string{}},
		},
		{
			name: "wrapped_call_mcp_tool_exempt",
			tool: "call_mcp_tool",
			args: map[string]any{
				"ToolName":  "mcp_container_exec",
				"Arguments": map[string]any{"command": "node index.js"},
			},
			options: map[string]any{"mode": "deny"},
		},
		{
			name:    "custom_exempt_tool",
			tool:    "custom_sandbox_exec",
			args:    map[string]any{"command": "yarn build"},
			options: map[string]any{"mode": "deny", "exempt_tools": []string{"custom_sandbox_exec"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": tc.tool,
				"tokens":    []string{"node", "index.js"},
				"args":      tc.args,
				"options":   tc.options,
			})
			assertAllowed(t, tc.name, res)
		})
	}
}

func TestNonExecToolsAllowed(t *testing.T) {
	cases := []struct {
		tool string
		args map[string]any
	}{
		{tool: "write_file", args: map[string]any{"path": "node.js", "content": "npm install"}},
		{tool: "read_file", args: map[string]any{"path": "package.json", "command": "node index.js"}},
		{tool: "edit_file", args: map[string]any{"path": "script.sh", "replacement": "npx vitest"}},
	}

	for _, tc := range cases {
		res := evalGuard(t, map[string]any{
			"tool_name": tc.tool,
			"tokens":    []string{"node", "index.js"},
			"args":      tc.args,
			"options":   map[string]any{"mode": "deny"},
		})
		assertAllowed(t, tc.tool, res)
	}
}

func TestCustomBinariesOption(t *testing.T) {
	opts := map[string]any{
		"mode":     "deny",
		"binaries": []string{"node", "tsx"},
	}

	resMatch := evalGuard(t, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"tsx", "src/main.ts"},
		"args":      map[string]any{"command": "tsx src/main.ts"},
		"options":   opts,
	})
	assertDecisionAction(t, "custom_binary_tsx", resMatch, "deny")

	resNonMatch := evalGuard(t, map[string]any{
		"tool_name": "Bash",
		"tokens":    []string{"npm", "install"},
		"args":      map[string]any{"command": "npm install"},
		"options":   opts,
	})
	assertAllowed(t, "excluded_binary_npm", resNonMatch)
}

func TestStdioGuardEvalProtocol(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		err := sdk.Serve(context.Background(), newApp(), appMeta(), inR, outW)
		_ = outW.Close()
		errCh <- err
	}()

	writeFrame := func(frame map[string]any) {
		t.Helper()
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
		t.Helper()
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

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          1,
		"method":      "initialize",
		"params":      map[string]any{"app": "host-node-guard"},
	})
	initResp := readFrame()
	if ok, _ := initResp["ok"].(bool); !ok {
		t.Fatalf("initialize failed: %#v", initResp)
	}

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          2,
		"method":      "guard.eval",
		"params": map[string]any{
			"tool_name": "run_command",
			"tokens":    []string{"echo", "ok"},
			"args":      map[string]any{"CommandLine": "echo ok && node x.js"},
			"options":   map[string]any{},
		},
	})
	askResp := readFrame()
	if ok, _ := askResp["ok"].(bool); !ok {
		t.Fatalf("guard.eval ask failed: %#v", askResp)
	}
	askRes, _ := askResp["result"].(map[string]any)
	askDec, _ := askRes["decision"].(map[string]any)
	if askDec["action"] != "ask" {
		t.Fatalf("guard.eval default mode decision = %#v, want ask", askDec)
	}

	writeFrame(map[string]any{
		"api_version": 1,
		"id":          3,
		"method":      "guard.eval",
		"params": map[string]any{
			"tool_name": "slot_exec",
			"tokens":    []string{"node", "x.js"},
			"args":      map[string]any{"command": "node x.js"},
			"options":   map[string]any{"mode": "deny"},
		},
	})
	allowResp := readFrame()
	if ok, _ := allowResp["ok"].(bool); !ok {
		t.Fatalf("guard.eval slot_exec failed: %#v", allowResp)
	}
	allowRes, _ := allowResp["result"].(map[string]any)
	if dec, ok := allowRes["decision"].(map[string]any); ok && dec != nil && dec["action"] != "allow" {
		t.Fatalf("guard.eval slot_exec decision = %#v, want nil or allow", dec)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("sdk.Serve exited with error: %v", err)
	}
}

func TestDefaultExemptToolsIncludeShellExec(t *testing.T) {
	want := []string{"exec", "slot_exec", "shell_exec"}
	codeSet := mapSet(defaultExemptTools, func(s string) string { return strings.ToLower(strings.TrimSpace(s)) })
	for _, tool := range want {
		if !codeSet[tool] {
			t.Fatalf("defaultExemptTools = %v, missing %q", defaultExemptTools, tool)
		}
	}

	raw, err := os.ReadFile("app.json")
	if err != nil {
		t.Fatalf("read app.json: %v", err)
	}
	var manifest struct {
		Agent struct {
			OptionsSchema struct {
				Properties struct {
					ExemptTools struct {
						Default []string `json:"default"`
					} `json:"exempt_tools"`
				} `json:"properties"`
			} `json:"options_schema"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal app.json: %v", err)
	}
	schemaSet := mapSet(manifest.Agent.OptionsSchema.Properties.ExemptTools.Default, func(s string) string { return strings.ToLower(strings.TrimSpace(s)) })
	for _, tool := range want {
		if !schemaSet[tool] {
			t.Fatalf("app.json exempt_tools.default = %v, missing %q", manifest.Agent.OptionsSchema.Properties.ExemptTools.Default, tool)
		}
	}
}

func TestShellExecExemptWhileHostExecStaysGuarded(t *testing.T) {
	for _, mode := range []string{"ask", "deny"} {
		for _, exemptTool := range []string{"exec", "slot_exec", "shell_exec"} {
			res := evalGuard(t, map[string]any{
				"tool_name": exemptTool,
				"tokens":    []string{"node", "index.js"},
				"args":      map[string]any{"command": "node index.js"},
				"options":   map[string]any{"mode": mode},
			})
			assertAllowed(t, exemptTool+"/"+mode, res)
		}

		for _, hostTool := range []struct {
			name   string
			argKey string
		}{
			{name: "Bash", argKey: "command"},
			{name: "run_command", argKey: "CommandLine"},
			{name: "Shell", argKey: "command"},
		} {
			res := evalGuard(t, map[string]any{
				"tool_name": hostTool.name,
				"tokens":    []string{"node", "index.js"},
				"args":      map[string]any{hostTool.argKey: "node index.js"},
				"options":   map[string]any{"mode": mode},
			})
			assertDecisionAction(t, hostTool.name+"/"+mode, res, mode)
		}
	}
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newApp(), appMeta(), "app.json")
}
