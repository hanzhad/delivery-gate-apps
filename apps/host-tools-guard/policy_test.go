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
