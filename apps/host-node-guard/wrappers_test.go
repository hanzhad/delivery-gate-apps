package main

import "testing"

func TestNestedShellsSubshellsAndLauncherWrappers(t *testing.T) {
	blocked := []struct {
		name   string
		tool   string
		argKey string
		cmd    string
		tokens []string
	}{
		{
			name:   "bash_dash_c",
			tool:   "Bash",
			argKey: "command",
			cmd:    `bash -c "node x.js"`,
			tokens: []string{"bash", "-c", "node x.js"},
		},
		{
			name:   "sh_dash_c_single_quoted",
			tool:   "Bash",
			argKey: "command",
			cmd:    `sh -c 'npm i'`,
			tokens: []string{"sh", "-c", "npm i"},
		},
		{
			name:   "subshell_parens",
			tool:   "Bash",
			argKey: "command",
			cmd:    "(node x.js)",
			tokens: []string{"(node", "x.js)"},
		},
		{
			name:   "brace_group",
			tool:   "Bash",
			argKey: "command",
			cmd:    "{ pnpm build; }",
			tokens: []string{"{", "pnpm", "build;", "}"},
		},
		{
			name:   "command_substitution_dollar_parens",
			tool:   "Bash",
			argKey: "command",
			cmd:    "echo $(node -v)",
			tokens: []string{"echo", "$(node", "-v)"},
		},
		{
			name:   "command_substitution_backticks",
			tool:   "Bash",
			argKey: "command",
			cmd:    "`npm i`",
			tokens: []string{"`npm", "i`"},
		},
		{
			name:   "sudo_wrapper",
			tool:   "Bash",
			argKey: "command",
			cmd:    "sudo npm i",
			tokens: []string{"sudo", "npm", "i"},
		},
		{
			name:   "sudo_with_value_flag",
			tool:   "Bash",
			argKey: "command",
			cmd:    "sudo -u deploy node server.js",
			tokens: []string{"sudo", "-u", "deploy", "node", "server.js"},
		},
		{
			name:   "xargs_wrapper",
			tool:   "Bash",
			argKey: "command",
			cmd:    "xargs node",
			tokens: []string{"xargs", "node"},
		},
		{
			name:   "xargs_with_value_flags",
			tool:   "Bash",
			argKey: "command",
			cmd:    "xargs -n 1 -I {} node {}",
			tokens: []string{"xargs", "-n", "1", "-I", "{}", "node", "{}"},
		},
		{
			name:   "cmd_slash_c",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    `cmd /c "npm run build"`,
			tokens: []string{"cmd", "/c", "npm run build"},
		},
		{
			name:   "pwsh_dash_command",
			tool:   "run_command",
			argKey: "CommandLine",
			cmd:    `pwsh -Command "node index.js"`,
			tokens: []string{"pwsh", "-Command", "node index.js"},
		},
		{
			name:   "exec_wrapper",
			tool:   "Bash",
			argKey: "command",
			cmd:    "exec -a custom node app.js",
			tokens: []string{"exec", "-a", "custom", "node", "app.js"},
		},
		{
			name:   "command_wrapper_exec",
			tool:   "Bash",
			argKey: "command",
			cmd:    "command -- node app.js",
			tokens: []string{"command", "--", "node", "app.js"},
		},
	}

	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": tc.tool,
				"tokens":    tc.tokens,
				"args":      map[string]any{tc.argKey: tc.cmd},
				"options":   map[string]any{"mode": "deny"},
			})
			assertDecisionAction(t, tc.name, res, "deny")
		})
	}
}

func TestCommandLookupOnlyAllowed(t *testing.T) {
	cases := []struct {
		name   string
		cmd    string
		tokens []string
	}{
		{name: "command_dash_v_node", cmd: "command -v node", tokens: []string{"command", "-v", "node"}},
		{name: "command_dash_V_npm", cmd: "command -V npm", tokens: []string{"command", "-V", "npm"}},
		{name: "command_dash_pv_node", cmd: "command -pv node", tokens: []string{"command", "-pv", "node"}},
	}

	for _, tc := range cases {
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
