package ux

import (
	"context"
	"io"
	"testing"
)

func TestGuardActionConstants(t *testing.T) {
	cases := []struct {
		name string
		got  GuardAction
		want string
	}{
		{name: "allow", got: GuardActionAllow, want: "allow"},
		{name: "ask", got: GuardActionAsk, want: "ask"},
		{name: "deny", got: GuardActionDeny, want: "deny"},
		{name: "rewrite", got: GuardActionRewrite, want: "rewrite"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if string(tc.got) != tc.want {
				t.Fatalf("GuardAction %s = %q, want %q", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestExitAndOutcomeConstants(t *testing.T) {
	exits := []struct {
		name string
		got  int
		want int
	}{
		{name: "ExitBlockedInfra", got: ExitBlockedInfra, want: 7},
		{name: "ExitGuardDeny", got: ExitGuardDeny, want: 77},
		{name: "ExitGuardAskNonTTY", got: ExitGuardAskNonTTY, want: 78},
		{name: "ExitUserAbort", got: ExitUserAbort, want: 79},
		{name: "ExitInterrupted", got: ExitInterrupted, want: 130},
	}
	for _, tc := range exits {
		if tc.got != tc.want {
			t.Fatalf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}

	outcomes := []struct {
		name string
		got  string
		want string
	}{
		{name: "OutcomeAbort", got: OutcomeAbort, want: "abort"},
		{name: "OutcomeExecNative", got: OutcomeExecNative, want: "exec_native"},
		{name: "OutcomeHandled", got: OutcomeHandled, want: "handled"},
	}
	for _, tc := range outcomes {
		if tc.got != tc.want {
			t.Fatalf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	kinds := []struct {
		name string
		got  string
		want string
	}{
		{name: "KindGitClone", got: KindGitClone, want: "git_clone"},
		{name: "KindGHRepoClone", got: KindGHRepoClone, want: "gh_repo_clone"},
		{name: "KindGitSubmodule", got: KindGitSubmodule, want: "git_submodule"},
		{name: "KindPkgInstall", got: KindPkgInstall, want: "pkg_install"},
	}
	for _, tc := range kinds {
		if tc.got != tc.want {
			t.Fatalf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

type stubTrustPort struct {
	req TrustMutation
}

func (s *stubTrustPort) AddTrust(_ context.Context, req TrustMutation) (TrustMutationResult, error) {
	s.req = req
	return TrustMutationResult{Added: req.Entries, ConfigPath: "/tmp/config.json"}, nil
}

type stubQuarantinePort struct {
	req QuarantineRequest
}

func (s *stubQuarantinePort) RunQuarantineClone(_ context.Context, req QuarantineRequest) (QuarantineResult, error) {
	s.req = req
	return QuarantineResult{ExitCode: 0, ScanStatus: "CLEAN", Quarantined: true}, nil
}

func TestActionPortsAndDecisionTypes(t *testing.T) {
	allowOverride := true
	allowTrust := false
	in := DecisionInput{
		Command: ClassifiedCommand{
			Tool:       "git",
			Subcommand: "clone",
			Kind:       KindGitClone,
			RawArgv:    []string{"git", "clone", "https://example.com/org/repo.git"},
			Target:     "https://example.com/org/repo.git",
			DestDir:    "repo",
			Cwd:        "/workspaces/sample",
		},
		Verdict: GuardVerdict{
			Action:             GuardActionAsk,
			GuardApp:           "example-guard",
			RuleName:           "untrusted_source",
			Code:               "UNTRUSTED",
			Reason:             "source is not trusted",
			AdvisoryIDs:        []string{"ADV-1"},
			HardBlock:          false,
			AllowOverride:      &allowOverride,
			AllowTrustPersist:  &allowTrust,
			SupportsQuarantine: true,
			QuarantineApp:      "example-quarantine",
			QuarantineTarget:   "quarantine_clone",
			TrustTarget: &TrustTarget{
				App:          "example-guard",
				Option:       "trusted_sources",
				Entries:      []string{"example.com/org"},
				DisplayLabel: "example.com/org",
			},
		},
		IO: TerminalIO{ForceNonInteractive: true},
	}

	if in.Command.Kind != KindGitClone || in.Verdict.TrustTarget == nil {
		t.Fatalf("unexpected DecisionInput: %+v", in)
	}
	if in.Verdict.AllowOverride == nil || !*in.Verdict.AllowOverride {
		t.Fatalf("expected AllowOverride=true")
	}
	if in.Verdict.AllowTrustPersist == nil || *in.Verdict.AllowTrustPersist {
		t.Fatalf("expected AllowTrustPersist=false")
	}

	tp := &stubTrustPort{}
	qp := &stubQuarantinePort{}
	ports := ActionPorts{Trust: tp, Quarantine: qp}

	tres, err := ports.Trust.AddTrust(context.Background(), TrustMutation{
		App:          "example-guard",
		Option:       "trusted_sources",
		Entries:      []string{"example.com/org"},
		ConfirmOwner: true,
	})
	if err != nil || len(tres.Added) != 1 || !tp.req.ConfirmOwner {
		t.Fatalf("unexpected trust result: res=%+v err=%v req=%+v", tres, err, tp.req)
	}

	qres, err := ports.Quarantine.RunQuarantineClone(context.Background(), QuarantineRequest{
		App:     "example-quarantine",
		Action:  "quarantine_clone",
		RepoURL: in.Command.Target,
		DestDir: in.Command.DestDir,
		Cwd:     in.Command.Cwd,
		Stderr:  io.Discard,
	})
	if err != nil || !qres.Quarantined || qp.req.App != "example-quarantine" {
		t.Fatalf("unexpected quarantine result: res=%+v err=%v req=%+v", qres, err, qp.req)
	}

	out := DecisionOutcome{
		Kind:                OutcomeHandled,
		ExitCode:            qres.ExitCode,
		ChosenAction:        "quarantine_scan",
		SuppressNestedGuard: true,
	}
	if out.Kind != OutcomeHandled || !out.SuppressNestedGuard {
		t.Fatalf("unexpected DecisionOutcome: %+v", out)
	}
}
