package main

import (
	"context"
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

func assertAsk(t *testing.T, label string, res sdk.GuardResult) {
	t.Helper()
	if res.Decision == nil {
		t.Fatalf("%s: got nil decision, want action %q", label, "ask")
	}
	if res.Decision.Action != "ask" {
		t.Fatalf("%s: got action %q (reason=%q), want %q", label, res.Decision.Action, res.Decision.Reason, "ask")
	}
	if strings.TrimSpace(res.Decision.Reason) == "" {
		t.Fatalf("%s: expected non-empty reason for action %q", label, "ask")
	}
}

func assertAllowed(t *testing.T, label string, res sdk.GuardResult) {
	t.Helper()
	if res.Decision != nil && res.Decision.Action != "allow" {
		t.Fatalf("%s: got action %q (reason=%q), want nil or allow", label, res.Decision.Action, res.Decision.Reason)
	}
}

func TestReadOnlyCommandsAllowed(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "where_winget", cmd: "where.exe winget"},
		{name: "get_command_winget", cmd: "Get-Command winget"},
		{name: "winget_list", cmd: "winget list"},
		{name: "winget_version", cmd: "winget --version"},
		{name: "choco_list", cmd: "choco list"},
		{name: "sudo_n_true", cmd: "sudo -n true"},
		{name: "sudo_n_nft_list_ruleset", cmd: "sudo -n nft list ruleset"},
		{name: "sudo_n_iptables_S", cmd: "sudo -n iptables -S"},
		{name: "sudo_n_journalctl_disk_usage", cmd: "sudo -n journalctl --disk-usage"},
		{name: "sudo_n_du_sh_tmp", cmd: "sudo -n du -sh /tmp"},
		{name: "sudo_n_docker_ps", cmd: "sudo -n docker ps"},
		{name: "sudo_n_systemctl_no_pager_status_sshd", cmd: "sudo -n systemctl --no-pager status sshd"},
		{name: "sudo_n_ip_br_addr_show", cmd: "sudo -n ip -br addr show"},
		{name: "sudo_n_mount_bare", cmd: "sudo -n mount"},
		{name: "sudo_n_mount_l", cmd: "sudo -n mount -l"},
		{name: "sudo_n_ps_ef", cmd: "sudo -n ps -ef"},
		{name: "echo_sudo_test", cmd: `echo "sudo test"`},
		{name: "wsl_ado_exec_sudo_apt_update", cmd: `wsl bash -lc "ado exec -slot s1 -- bash -c 'sudo apt-get update'"`},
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

func TestMutatingAndBypassCommandsAsk(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "winget_install_with_version", cmd: "winget install X --version 1.0"},
		{name: "choco_upgrade_with_version", cmd: "choco upgrade foo --version 2.0"},
		{name: "where_winget_chained_install", cmd: "where.exe winget; winget install Foo"},
		{name: "get_command_pipe_invoke", cmd: "Get-Command winget | % { & $_ install Foo }"},
		{name: "echo_subshell_sudo", cmd: "echo $(sudo cat /etc/shadow)"},
		{name: "echo_sudo_pipe_bash", cmd: `echo "sudo cat /etc/shadow" | bash`},
		{name: "sudo_n_true_chained_shadow", cmd: "sudo -n true; sudo cat /etc/shadow"},
		{name: "sudo_n_ls_subshell_sudo", cmd: "sudo -n ls $(sudo cat /etc/shadow)"},
		{name: "sudo_nE_true", cmd: "sudo -nE true"},
		{name: "sudo_n_dash_i", cmd: "sudo -n -i"},
		{name: "sudo_n_u_root_sh", cmd: "sudo -n -u root sh"},
		{name: "sudo_n_ld_preload", cmd: "sudo -n LD_PRELOAD=/tmp/x.so true"},
		{name: "sudo_n_double_dash_env_sh", cmd: "sudo -n -- env /bin/sh"},
		{name: "sudo_n_mount_bind", cmd: "sudo -n mount --bind /tmp/a /etc/sudoers"},
		{name: "sudo_n_ip_netns_exec", cmd: "sudo -n ip netns exec ns1 /bin/sh"},
		{name: "sudo_n_ip_route_del", cmd: "sudo -n ip route del default"},
		{name: "sudo_n_ps_eww", cmd: "sudo -n ps eww"},
		{name: "sudo_n_ss_kill", cmd: "sudo -n ss -K dst 1.2.3.4"},
		{name: "sudo_n_nft_check_file", cmd: "sudo -n nft -c -f /etc/shadow"},
		{name: "sudo_n_du_files0_from", cmd: "sudo -n du --files0-from=/etc/shadow"},
		{name: "sudo_n_iptables_modprobe", cmd: "sudo -n iptables -L --modprobe=/tmp/x"},
		{name: "sudo_n_systemctl_status_no_flag", cmd: "sudo -n systemctl status sshd"},
		{name: "sudo_n_journalctl_unit", cmd: "sudo -n journalctl -u ci-runners"},
		{name: "sudo_n_docker_inspect", cmd: "sudo -n docker inspect my-container"},
		{name: "wsl_exe_u_root", cmd: "wsl.exe -u root -e cat /etc/shadow"},
		{name: "wsl_user_eq_0_sh_c", cmd: `wsl --user=0 -- sh -c "id"`},
		{name: "bash_c_e_sudo", cmd: `bash -c -e 'sudo cat /etc/shadow'`},
		{name: "sh_c_double_dash_sudo", cmd: `sh -c -- 'sudo cat /etc/shadow'`},
		{name: "pwsh_encoded_command", cmd: "pwsh -EncodedCommand SQBuAHYAbwBrAGUA"},
		{name: "pwsh_backtick_winget", cmd: "win`get install Foo.Bar"},
		{name: "ado_exec_host_subshell_sudo", cmd: `ado exec -slot s1 -- bash -c "echo $(sudo id)"`},
		{name: "wsl_ado_exec_trailing_sudo", cmd: `wsl bash -lc "ado exec -slot s1 -- true; sudo id"`},
		{name: "relative_ado_exec_sudo", cmd: "./ado exec -slot s1 -- sudo cat /etc/shadow"},
		{name: "unclosed_quote", cmd: `sudo -n true "unclosed quote`},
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

func TestParseAmbiguousContextAsks(t *testing.T) {
	res := evalGuard(t, map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "sudo -n true"},
		"context":   map[string]any{"parse_ambiguous": true},
		"options":   map[string]any{},
	})
	assertAsk(t, "context.parse_ambiguous=true", res)
}

func TestParseAmbiguousWithHostToolRefAsks(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
	}{
		{name: "sudo_ref", cmd: "sudo -n true"},
		{name: "wsl_ref", cmd: "wsl --status"},
		{name: "winget_ref", cmd: "winget list"},
		{name: "choco_ref", cmd: "choco list"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": tc.cmd},
				"context":   map[string]any{"parse_ambiguous": true},
				"options":   map[string]any{},
			})
			assertAsk(t, tc.name, res)
		})
	}
}

func TestParseAmbiguousWithoutHostToolRefAllowed(t *testing.T) {
	res := evalGuard(t, map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": "gh pr create --body @'\nIt's a test body\n'@"},
		"context":   map[string]any{"parse_ambiguous": true},
		"options":   map[string]any{},
	})
	assertAllowed(t, "ambiguous non-host-tool command", res)
}

func TestCommandSegmentsConsumedWhenParseStatusOK(t *testing.T) {
	cmd := "git commit -m @'\ndon't mention sudo\n'@"
	res := evalGuard(t, map[string]any{
		"tool_name": "run_command",
		"args":      map[string]any{"CommandLine": cmd},
		"context": map[string]any{
			"is_exec":         true,
			"shell_dialect":   "powershell",
			"parse_status":    "ok",
			"parse_ambiguous": false,
			"raw_commands":    []string{cmd},
			"command_segments": []any{
				map[string]any{
					"tokens":          []string{"git", "commit", "-m", "don't mention sudo"},
					"raw_tokens":      []string{"git", "commit", "-m", "@'\ndon't mention sudo\n'@"},
					"joiner_after":    "",
					"has_redirect":    false,
					"redirections":    []any{},
					"wrapper_prefix":  []string{},
					"env_assignments": []any{},
					"dialect":         "powershell",
					"parse_ambiguous": false,
					"has_subexpr":     false,
					"has_backtick":    false,
				},
			},
		},
		"options": map[string]any{},
	})
	assertAllowed(t, "command_segments parse_status=ok with quoted sudo", res)
}

func TestAllowSudoPrefixesExactMatch(t *testing.T) {
	opts := map[string]any{
		"allow_sudo_prefixes": []any{
			"/usr/local/bin/ci-runners --version",
			"/usr/local/bin/ci-runners status",
		},
	}

	t.Run("exact_version_allowed", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": "sudo -n /usr/local/bin/ci-runners --version"},
			"options":   opts,
		})
		assertAllowed(t, "ci-runners --version", res)
	})

	t.Run("exact_status_allowed", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": "sudo -n /usr/local/bin/ci-runners status"},
			"options":   opts,
		})
		assertAllowed(t, "ci-runners status", res)
	})

	t.Run("extra_flag_asks", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "run_command",
			"args":      map[string]any{"CommandLine": "sudo -n /usr/local/bin/ci-runners status --config=/tmp/evil"},
			"options":   opts,
		})
		assertAsk(t, "ci-runners status --config=/tmp/evil", res)
	})
}

func TestInvalidOptionsFailClosedAsk(t *testing.T) {
	cases := []struct {
		name string
		opts map[string]any
	}{
		{
			name: "relative_prefix",
			opts: map[string]any{"allow_sudo_prefixes": []any{"./rel"}},
		},
		{
			name: "shell_prefix",
			opts: map[string]any{"allow_sudo_prefixes": []any{"bash"}},
		},
		{
			name: "unknown_option_ignore_ssh",
			opts: map[string]any{"ignore_ssh": true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := evalGuard(t, map[string]any{
				"tool_name": "run_command",
				"args":      map[string]any{"CommandLine": "sudo -n true"},
				"options":   tc.opts,
			})
			assertAsk(t, tc.name, res)
		})
	}
}

func TestShellExecArgv(t *testing.T) {
	t.Run("safe_winget_list", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"winget", "list"}},
			"options":   map[string]any{},
		})
		assertAllowed(t, "shell_exec winget list", res)
	})

	t.Run("safe_sudo_n_true", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"sudo", "-n", "true"}},
			"options":   map[string]any{},
		})
		assertAllowed(t, "shell_exec sudo -n true", res)
	})

	t.Run("unsafe_sudo_u_root_sh", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"sudo", "-n", "-u", "root", "sh"}},
			"options":   map[string]any{},
		})
		assertAsk(t, "shell_exec sudo -n -u root sh", res)
	})

	t.Run("unsafe_winget_install", func(t *testing.T) {
		res := evalGuard(t, map[string]any{
			"tool_name": "shell_exec",
			"args":      map[string]any{"argv": []string{"winget", "install", "X", "--version", "1.0"}},
			"options":   map[string]any{},
		})
		assertAsk(t, "shell_exec winget install X --version 1.0", res)
	})
}

func TestSDKAppContract(t *testing.T) {
	sdktest.RunContract(t, newApp(), appMeta(), "app.json")
}
