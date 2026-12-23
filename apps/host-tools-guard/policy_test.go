package main

import "testing"

func TestReviewOptionBypassCasesAsk(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "wsl_d_ubuntu_u_root", cmd: "wsl -d Ubuntu -u root -e cat /etc/shadow"},
		{name: "wsl_distribution_user_eq_0_sh_c", cmd: `wsl --distribution Ubuntu --user=0 -- sh -c "id"`},
		{name: "bash_o_pipefail_c_sudo", cmd: `bash -o pipefail -c 'sudo cat /etc/shadow'`},
		{name: "bash_c_o_errexit_sudo", cmd: `bash -c -o errexit 'sudo cat /etc/shadow'`},
		{name: "bash_eo_pipefail_c_sudo", cmd: `bash -eo pipefail -c 'sudo cat /etc/shadow'`},
		{name: "bash_co_errexit_sudo", cmd: `bash -co errexit 'sudo cat /etc/shadow'`},
		{name: "bash_login_c_sudo", cmd: `bash --login -c 'sudo cat /etc/shadow'`},
		{name: "bash_noprofile_c_sudo", cmd: `bash --noprofile -c 'sudo cat /etc/shadow'`},
		{name: "bash_rcfile_c_sudo", cmd: `bash --rcfile /dev/null -c 'sudo cat /etc/shadow'`},
		{name: "bash_incomplete_o", cmd: "bash -o"},
		{name: "wsl_incomplete_d", cmd: "wsl -d"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"options":   map[string]any{},
			})
			assertAsk(t, tc.cmd, res)
		})
	}
}

func TestAntiAlertFatigueRegressionsAllowed(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		ctx  map[string]any
	}{
		{
			name: "wsl_docker_inspect_env_and_mounts",
			cmd:  `wsl -- bash -c "docker inspect devcontainer-orchestrator --format '{{json .Config.Env}}'; echo '=== MOUNTS ==='; docker inspect devcontainer-orchestrator --format '{{json .Mounts}}'"`,
		},
		{
			name: "wsl_docker_logs_and_ls",
			cmd:  `wsl -- bash -c "docker logs devcontainer-orchestrator 2>&1 | grep -iE 'reap|clean' | tail -n 50; echo '=== CONFIG ==='; ls -la /home/user/.devcontainer-orchestrator 2>&1"`,
		},
		{
			name: "powershell_herestring_pr_body_ambiguous",
			cmd:  "gh pr create --body @'\nIt's a test body\n'@",
			ctx:  map[string]any{"parse_ambiguous": true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"options":   map[string]any{},
			}
			if tc.ctx != nil {
				params["context"] = tc.ctx
			}
			res := evalGuard(t, params)
			assertAllowed(t, tc.name, res)
		})
	}
}

func TestBenignCommandsAllowed(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "echo_hdr_semicolon_git_status", cmd: `echo "hdr"; git status`},
		{name: "which_go_and_go_test", cmd: `which go && go test`},
		{name: "wsl_list_verbose", cmd: `wsl -l -v`},
		{name: "wsl_status", cmd: `wsl --status`},
		{name: "bash_version", cmd: `bash --version`},
		{name: "wsl_bash_echo_git_rev_parse", cmd: `wsl -- bash -c "echo $(git rev-parse HEAD)"`},
		{name: "get_command_winget_select_source", cmd: `Get-Command winget | Select-Object Source`},
		{name: "wsl_true_and_bash_echo_hi", cmd: `wsl -- true && bash -c "echo hi"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"options":   map[string]any{},
			})
			assertAllowed(t, tc.cmd, res)
		})
	}
}

func TestSecurityInvariantsAsk(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "wsl_system", cmd: `wsl --system`},
		{name: "wsl_u_root_id", cmd: `wsl -u root id`},
		{name: "sudo_single_quote_split", cmd: `su''do id`},
		{name: "sudo_double_quote_split", cmd: `su""do id`},
		{name: "sudo_backslash_split", cmd: `s\udo id`},
		{name: "iex_concat_sudo", cmd: `iex ('su' + 'do id')`},
		{name: "pwsh_ec_encoded", cmd: `pwsh -ec AAA`},
		{name: "pwsh_backtick_winget_install", cmd: "win`get install x"},
		{name: "echo_subshell_sudo_id", cmd: `echo $(sudo id)`},
		{name: "echo_sudo_id_pipe_bash", cmd: `echo "sudo id" | bash`},
		{name: "get_command_winget_foreach_invoke", cmd: `Get-Command winget | % { & $_ install Foo }`},
		{name: "sudo_unclosed_quote", cmd: `sudo -n true "unclosed`},
		{name: "wsl_list_and_backtick_winget", cmd: "wsl -l; win`get install Foo"},
		{name: "echo_sudo_and_backtick_winget", cmd: "echo sudo; win`get install Foo"},
		{name: "bash_e_incomplete_o", cmd: "bash -e -o"},
		{name: "bash_combined_eo", cmd: "bash -eo"},
		{name: "bash_combined_co", cmd: "bash -co"},
		{name: "bash_combined_eO", cmd: "bash -eO"},
		{name: "bash_plus_o", cmd: "bash +o"},
		{name: "sh_login_incomplete_rcfile", cmd: "sh --login --rcfile"},
		{name: "iex_single_quote_split_concat", cmd: `i'e'x ('su' + 'do id')`},
		{name: "iex_backtick_split_concat", cmd: "i`ex ('su' + 'do id')"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"options":   map[string]any{},
			})
			assertAsk(t, tc.cmd, res)
		})
	}
}

func TestContextSegmentsReviewRegressions(t *testing.T) {
	t.Run("raw_tokens_backtick_winget_asks", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": "win`get install Foo"},
			"context": map[string]any{
				"is_exec":         true,
				"parse_status":    "ok",
				"parse_ambiguous": false,
				"command_segments": []any{
					map[string]any{
						"tokens":       []string{"echo", "ok"},
						"raw_tokens":   []string{"win`get", "install", "Foo"},
						"has_backtick": true,
					},
				},
			},
			"options": map[string]any{},
		})
		assertAsk(t, "context raw_tokens backtick winget", res)
	})

	t.Run("single_ado_exec_exempt_allowed", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": "ado exec -slot s1 -- bash -c 'sudo apt-get update'"},
			"context": map[string]any{
				"is_exec":         true,
				"parse_status":    "ok",
				"parse_ambiguous": false,
				"command_segments": []any{
					map[string]any{
						"tokens":          []string{"ado", "exec", "-slot", "s1", "--", "bash", "-c", "sudo apt-get update"},
						"raw_tokens":      []string{"ado", "exec", "-slot", "s1", "--", "bash", "-c", "'sudo apt-get update'"},
						"has_redirect":    false,
						"has_subexpr":     false,
						"has_backtick":    false,
						"parse_ambiguous": false,
					},
				},
			},
			"options": map[string]any{},
		})
		assertAllowed(t, "context single ado exec exempt", res)
	})
}