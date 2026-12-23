package main

import "testing"

func TestExtractShellPayloadWithPostCOptions(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		want string
	}{
		{name: "bash_c_e_deny", cmd: "bash -c -e 'rm -rf /'", want: "deny"},
		{name: "sh_c_dashdash_deny", cmd: "sh -c -- 'rm -rf /'", want: "deny"},
		{name: "bash_c_o_pipefail_deny", cmd: "bash -c -o pipefail -e 'rm -rf /'", want: "deny"},
		{name: "bash_lc_e_deny", cmd: "bash -lc -e 'rm -rf /'", want: "deny"},
		{name: "bash_c_e_safe", cmd: "bash -c -e 'git status'", want: "allow"},
		{name: "sh_c_dashdash_safe", cmd: "sh -c -- 'ls -la'", want: "allow"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"options":   map[string]any{},
			})
			if tc.want == "deny" {
				assertDecisionAction(t, tc.cmd, res, "deny")
			} else {
				assertAllowed(t, tc.cmd, res)
			}
		})
	}
}
