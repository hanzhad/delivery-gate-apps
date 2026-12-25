package ux

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

type fakeTrustMutator struct {
	got    TrustMutation
	called bool
	res    TrustMutationResult
	err    error
}

func (f *fakeTrustMutator) AddTrust(_ context.Context, req TrustMutation) (TrustMutationResult, error) {
	f.called = true
	f.got = req
	return f.res, f.err
}

type fakeQuarantineRunner struct {
	got    QuarantineRequest
	called bool
	res    QuarantineResult
	err    error
}

func (f *fakeQuarantineRunner) RunQuarantineClone(_ context.Context, req QuarantineRequest) (QuarantineResult, error) {
	f.called = true
	f.got = req
	return f.res, f.err
}

func boolPtr(v bool) *bool { return &v }

func makePipeFile(t *testing.T, input string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if input != "" {
		if _, err := w.WriteString(input); err != nil {
			_ = w.Close()
			t.Fatalf("write pipe: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close write pipe: %v", err)
	}
	return r
}

func makeStderrFile(t *testing.T) (*os.File, func() string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe stderr: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = w.Close()
		}
		_ = r.Close()
	})
	readAll := func() string {
		if !closed {
			_ = w.Close()
			closed = true
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		return buf.String()
	}
	return w, readAll
}

func TestIsInteractive_RejectsNonTTYAndEnvOverrides(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() {
		_ = r.Close()
		_ = w.Close()
	}()

	if IsInteractive(nil, w, nil) {
		t.Fatalf("expected false for nil stdin")
	}
	if IsInteractive(r, nil, nil) {
		t.Fatalf("expected false for nil stderr")
	}
	if IsInteractive(r, w, nil) {
		t.Fatalf("expected false for regular pipes")
	}

	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "CI=1", env: map[string]string{"CI": "1"}},
		{name: "CI=true", env: map[string]string{"CI": "true"}},
		{name: "TERM=dumb", env: map[string]string{"TERM": "dumb"}},
		{name: "DELIVERY_GATE_NON_INTERACTIVE=1", env: map[string]string{"DELIVERY_GATE_NON_INTERACTIVE": "1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			envFn := func(k string) string { return tc.env[k] }
			if IsInteractive(r, w, envFn) {
				t.Fatalf("expected false when %s", tc.name)
			}
		})
	}
}

func TestDecide_AllowAndInfraError(t *testing.T) {
	t.Run("allow executes natively with no stderr output", func(t *testing.T) {
		stderr, readStderr := makeStderrFile(t)
		out := Decide(context.Background(), DecisionInput{
			Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/a/b.git"},
			Verdict: GuardVerdict{Action: GuardActionAllow},
			IO:      TerminalIO{Stderr: stderr, ForceNonInteractive: true},
		}, ActionPorts{})
		got := readStderr()
		if out.Kind != OutcomeExecNative || out.ChosenAction != "allow" || out.ExitCode != 0 {
			t.Fatalf("unexpected outcome: %+v", out)
		}
		if got != "" {
			t.Fatalf("expected empty stderr, got %q", got)
		}
	})

	t.Run("infra error returns ExitBlockedInfra", func(t *testing.T) {
		stderr, readStderr := makeStderrFile(t)
		out := Decide(context.Background(), DecisionInput{
			Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/a/b.git"},
			Verdict: GuardVerdict{
				Action:     GuardActionAsk,
				GuardApp:   "example-guard",
				Reason:     "helper unavailable",
				InfraError: errors.New("socket timeout"),
			},
			IO: TerminalIO{Stderr: stderr, ForceNonInteractive: true},
		}, ActionPorts{})
		got := readStderr()
		if out.Kind != OutcomeAbort || out.ExitCode != ExitBlockedInfra || out.ChosenAction != "infra_error" {
			t.Fatalf("unexpected outcome: %+v", out)
		}
		if !strings.Contains(got, "[BLOCKED_INFRA]") || !strings.Contains(got, "(example-guard)") || !strings.Contains(got, "socket timeout") {
			t.Fatalf("unexpected stderr output: %q", got)
		}
	})
}

func TestDecide_NonInteractiveFallback(t *testing.T) {
	cases := []struct {
		name         string
		verdict      GuardVerdict
		wantExitCode int
		wantContains []string
	}{
		{
			name: "ask fails closed with ExitGuardAskNonTTY",
			verdict: GuardVerdict{
				Action:   GuardActionAsk,
				GuardApp: "example-guard",
				Code:     "UNTRUSTED_SOURCE",
				Reason:   "source is not trusted",
			},
			wantExitCode: ExitGuardAskNonTTY,
			wantContains: []string{"[UNTRUSTED_SOURCE] non-interactive abort (exit 78)", "(example-guard)", "source is not trusted"},
		},
		{
			name: "deny fails closed with ExitGuardDeny",
			verdict: GuardVerdict{
				Action:   GuardActionDeny,
				GuardApp: "example-guard",
				Reason:   "policy denied command",
			},
			wantExitCode: ExitGuardDeny,
			wantContains: []string{"[DENY] non-interactive abort (exit 77)", "(example-guard)", "policy denied command"},
		},
		{
			name: "ask with HardBlock uses ExitGuardDeny and override hint",
			verdict: GuardVerdict{
				Action:    GuardActionAsk,
				GuardApp:  "example-guard",
				HardBlock: true,
				Reason:    "protected perimeter",
			},
			wantExitCode: ExitGuardDeny,
			wantContains: []string{"non-interactive abort (exit 77)", "DELIVERY_GATE_BYPASS=1"},
		},
		{
			name: "malware advisory forces hard block label",
			verdict: GuardVerdict{
				Action:      GuardActionAsk,
				GuardApp:    "example-guard",
				AdvisoryIDs: []string{"MAL-2026-0001"},
				Reason:      "known malicious package",
			},
			wantExitCode: ExitGuardDeny,
			wantContains: []string{"[MALWARE] non-interactive abort (exit 77)", "advisories: MAL-2026-0001", "DELIVERY_GATE_BYPASS=1"},
		},
		{
			name: "AllowOverride false forces hard block",
			verdict: GuardVerdict{
				Action:        GuardActionAsk,
				AllowOverride: boolPtr(false),
				Code:          "TAMPER_DETECTED",
				Reason:        "checksum mismatch",
			},
			wantExitCode: ExitGuardDeny,
			wantContains: []string{"[TAMPER_DETECTED] non-interactive abort (exit 77)", "DELIVERY_GATE_BYPASS=1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stderr, readStderr := makeStderrFile(t)
			out := Decide(context.Background(), DecisionInput{
				Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/org/repo.git"},
				Verdict: tc.verdict,
				IO:      TerminalIO{Stderr: stderr, ForceNonInteractive: true},
			}, ActionPorts{})
			got := readStderr()
			if out.Kind != OutcomeAbort || out.ExitCode != tc.wantExitCode || out.ChosenAction != "non_tty_abort" {
				t.Fatalf("unexpected outcome: %+v", out)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(got, sub) {
					t.Fatalf("expected stderr to contain %q, got %q", sub, got)
				}
			}
		})
	}
}

func TestBuildMenuOptions_MetadataDriven(t *testing.T) {
	opts := buildMenuOptions(false, true, true, true, &TrustTarget{
		App:          "example-guard",
		Option:       "trusted_sources",
		Entries:      []string{"example.com/org"},
		DisplayLabel: "example.com/org",
	})
	want := []string{
		"Abort (default)",
		"Quarantine + Scan",
		"Continue once",
		"Trust & Continue (example.com/org)",
	}
	if len(opts) != len(want) {
		t.Fatalf("got %d options (%+v), want %d", len(opts), opts, len(want))
	}
	for i, w := range want {
		if opts[i].label != w {
			t.Fatalf("option %d label = %q, want %q", i, opts[i].label, w)
		}
	}

	// Without DisplayLabel, label must stay generic "Trust & Continue".
	optsNoLabel := buildMenuOptions(false, false, true, true, &TrustTarget{
		App:     "example-guard",
		Option:  "trusted_sources",
		Entries: []string{"example.com/org"},
	})
	if len(optsNoLabel) != 3 || optsNoLabel[2].label != "Trust & Continue" {
		t.Fatalf("unexpected options without display label: %+v", optsNoLabel)
	}

	// Hard block restricts menu to Abort only.
	optsHard := buildMenuOptions(true, true, true, true, &TrustTarget{
		App:          "example-guard",
		Option:       "trusted_sources",
		Entries:      []string{"example.com/org"},
		DisplayLabel: "example.com/org",
	})
	if len(optsHard) != 1 || optsHard[0].id != "abort" || optsHard[0].label != "Abort (default)" {
		t.Fatalf("hard block must only offer abort, got %+v", optsHard)
	}
}

func TestDecideInteractive_QuarantineScanFlow(t *testing.T) {
	qr := &fakeQuarantineRunner{
		res: QuarantineResult{
			ExitCode:    0,
			ScanStatus:  "QUARANTINED",
			TargetPath:  "/tmp/quarantine/repo",
			Quarantined: true,
			Summary:     "scan clean",
		},
	}
	var outBuf bytes.Buffer
	stdin := makePipeFile(t, "2\n")
	out := decideInteractive(context.Background(), DecisionInput{
		Command: ClassifiedCommand{
			Tool:       "gh",
			Subcommand: "repo clone",
			Kind:       KindGHRepoClone,
			Target:     "octo/sample",
			DestDir:    "sample",
			Cwd:        "/workspaces/test",
		},
		Verdict: GuardVerdict{
			Action:             GuardActionAsk,
			GuardApp:           "example-guard",
			Reason:             "untrusted repository",
			SupportsQuarantine: true,
			QuarantineApp:      "example-quarantine",
			QuarantineTarget:   "quarantine_clone",
		},
		IO: TerminalIO{Stdin: stdin},
	}, ActionPorts{Quarantine: qr}, &outBuf, false)

	rendered := outBuf.String()
	for _, sub := range []string{
		"delivery-gate: [GUARD] (example-guard)",
		"1) Abort (default)",
		"2) Quarantine + Scan",
		"3) Continue once",
		"delivery-gate: quarantine scan status=QUARANTINED",
		"path: /tmp/quarantine/repo",
		"summary: scan clean",
	} {
		if !strings.Contains(rendered, sub) {
			t.Fatalf("expected output to contain %q, got:\n%s", sub, rendered)
		}
	}
	if !qr.called {
		t.Fatalf("expected quarantine runner to be called")
	}
	if qr.got.App != "example-quarantine" || qr.got.Action != "quarantine_clone" {
		t.Fatalf("unexpected quarantine request metadata: %+v", qr.got)
	}
	if qr.got.RepoURL != "https://github.com/octo/sample.git" {
		t.Fatalf("expected normalized gh repo URL, got %q", qr.got.RepoURL)
	}
	if out.Kind != OutcomeHandled || out.ExitCode != 0 || out.ChosenAction != "quarantine_scan" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
}

func TestDecideInteractive_QuarantineErrorReturnsBlockedInfra(t *testing.T) {
	qr := &fakeQuarantineRunner{err: errors.New("runner failed")}
	var outBuf bytes.Buffer
	stdin := makePipeFile(t, "2\n")
	out := decideInteractive(context.Background(), DecisionInput{
		Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/a/b.git"},
		Verdict: GuardVerdict{
			Action:             GuardActionAsk,
			SupportsQuarantine: true,
			QuarantineApp:      "example-quarantine",
			QuarantineTarget:   "quarantine_clone",
		},
		IO: TerminalIO{Stdin: stdin},
	}, ActionPorts{Quarantine: qr}, &outBuf, false)

	if out.Kind != OutcomeAbort || out.ExitCode != ExitBlockedInfra || out.ChosenAction != "quarantine_scan" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if !strings.Contains(outBuf.String(), "quarantine clone failed") {
		t.Fatalf("expected error message in output, got %q", outBuf.String())
	}
}

func TestDecideInteractive_ContinueOnceAndSuppressNestedGuard(t *testing.T) {
	var outBuf bytes.Buffer
	stdin := makePipeFile(t, "2\n")
	out := decideInteractive(context.Background(), DecisionInput{
		Command: ClassifiedCommand{Tool: "gh", Subcommand: "repo clone", Kind: KindGHRepoClone, Target: "octo/sample"},
		Verdict: GuardVerdict{Action: GuardActionAsk, GuardApp: "example-guard"},
		IO:      TerminalIO{Stdin: stdin},
	}, ActionPorts{}, &outBuf, false)

	if out.Kind != OutcomeExecNative || out.ChosenAction != "continue_once" || !out.SuppressNestedGuard {
		t.Fatalf("unexpected outcome for gh repo clone: %+v", out)
	}

	outBuf.Reset()
	stdin2 := makePipeFile(t, "2\n")
	out2 := decideInteractive(context.Background(), DecisionInput{
		Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/a/b.git"},
		Verdict: GuardVerdict{Action: GuardActionAsk, GuardApp: "example-guard"},
		IO:      TerminalIO{Stdin: stdin2},
	}, ActionPorts{}, &outBuf, false)

	if out2.Kind != OutcomeExecNative || out2.ChosenAction != "continue_once" || out2.SuppressNestedGuard {
		t.Fatalf("unexpected outcome for git clone: %+v", out2)
	}
}

func TestDecideInteractive_TrustAndContinue(t *testing.T) {
	tm := &fakeTrustMutator{
		res: TrustMutationResult{
			Added:      []string{"example.com/org"},
			ConfigPath: "/home/user/.delivery-gate/config.json",
		},
	}
	var outBuf bytes.Buffer
	stdin := makePipeFile(t, "3\n")
	out := decideInteractive(context.Background(), DecisionInput{
		Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/org/repo.git"},
		Verdict: GuardVerdict{
			Action:   GuardActionAsk,
			GuardApp: "example-guard",
			TrustTarget: &TrustTarget{
				App:          "example-guard",
				Option:       "trusted_sources",
				Entries:      []string{"  example.com/org  ", ""},
				DisplayLabel: "example.com/org",
			},
		},
		IO: TerminalIO{Stdin: stdin},
	}, ActionPorts{Trust: tm}, &outBuf, false)

	if !tm.called || !tm.got.ConfirmOwner {
		t.Fatalf("expected AddTrust called with ConfirmOwner=true, got %+v", tm)
	}
	if tm.got.App != "example-guard" || tm.got.Option != "trusted_sources" {
		t.Fatalf("unexpected trust mutation target: %+v", tm.got)
	}
	if len(tm.got.Entries) != 1 || tm.got.Entries[0] != "example.com/org" {
		t.Fatalf("expected trimmed non-empty entries, got %+v", tm.got.Entries)
	}
	if out.Kind != OutcomeExecNative || out.ChosenAction != "trust_and_continue" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if !strings.Contains(outBuf.String(), "3) Trust & Continue (example.com/org)") {
		t.Fatalf("expected trust menu label, got:\n%s", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "updated trust config at /home/user/.delivery-gate/config.json") {
		t.Fatalf("expected config path confirmation, got:\n%s", outBuf.String())
	}
}

func TestDecideInteractive_TrustDisabledByMetadata(t *testing.T) {
	tm := &fakeTrustMutator{}
	var outBuf bytes.Buffer
	stdin := makePipeFile(t, "1\n")
	_ = decideInteractive(context.Background(), DecisionInput{
		Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone, Target: "https://example.com/org/repo.git"},
		Verdict: GuardVerdict{
			Action:            GuardActionAsk,
			AllowTrustPersist: boolPtr(false),
			TrustTarget: &TrustTarget{
				App:     "example-guard",
				Option:  "trusted_sources",
				Entries: []string{"example.com/org"},
			},
		},
		IO: TerminalIO{Stdin: stdin},
	}, ActionPorts{Trust: tm}, &outBuf, false)

	if strings.Contains(outBuf.String(), "Trust & Continue") {
		t.Fatalf("trust option must be hidden when AllowTrustPersist=false, got:\n%s", outBuf.String())
	}
}

func TestDecideInteractive_TrustErrorClassification(t *testing.T) {
	cases := []struct {
		errMsg   string
		wantExit int
	}{
		{"TAMPER_DETECTED: checksum mismatch", ExitBlockedInfra},
		{"context deadline exceeded", ExitBlockedInfra},
		{"permission denied", 1},
	}
	for _, tc := range cases {
		t.Run(tc.errMsg, func(t *testing.T) {
			tm := &fakeTrustMutator{err: errors.New(tc.errMsg)}
			var outBuf bytes.Buffer
			stdin := makePipeFile(t, "3\n")
			out := decideInteractive(context.Background(), DecisionInput{
				Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone},
				Verdict: GuardVerdict{
					Action: GuardActionAsk,
					TrustTarget: &TrustTarget{
						App:     "example-guard",
						Option:  "trusted_sources",
						Entries: []string{"example.com/org"},
					},
				},
				IO: TerminalIO{Stdin: stdin},
			}, ActionPorts{Trust: tm}, &outBuf, false)

			if out.Kind != OutcomeAbort || out.ExitCode != tc.wantExit || out.ChosenAction != "trust_and_continue" {
				t.Fatalf("got %+v, want exit %d", out, tc.wantExit)
			}
		})
	}
}

func TestDecideInteractive_AbortInvalidInputsEOFAndCancel(t *testing.T) {
	t.Run("three invalid inputs abort", func(t *testing.T) {
		var outBuf bytes.Buffer
		stdin := makePipeFile(t, "9\nx\n0\n")
		out := decideInteractive(context.Background(), DecisionInput{
			Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone},
			Verdict: GuardVerdict{Action: GuardActionAsk},
			IO:      TerminalIO{Stdin: stdin},
		}, ActionPorts{}, &outBuf, false)

		if out.Kind != OutcomeAbort || out.ExitCode != ExitUserAbort || out.ChosenAction != "abort" {
			t.Fatalf("unexpected outcome: %+v", out)
		}
		if !strings.Contains(outBuf.String(), "Too many invalid inputs. Aborting.") {
			t.Fatalf("expected invalid input limit message, got:\n%s", outBuf.String())
		}
	})

	t.Run("EOF aborts with ExitUserAbort", func(t *testing.T) {
		var outBuf bytes.Buffer
		stdin := makePipeFile(t, "")
		out := decideInteractive(context.Background(), DecisionInput{
			Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone},
			Verdict: GuardVerdict{Action: GuardActionAsk},
			IO:      TerminalIO{Stdin: stdin},
		}, ActionPorts{}, &outBuf, false)

		if out.Kind != OutcomeAbort || out.ExitCode != ExitUserAbort {
			t.Fatalf("unexpected outcome: %+v", out)
		}
		if !strings.Contains(outBuf.String(), "Aborted (EOF).") {
			t.Fatalf("expected EOF abort message, got:\n%s", outBuf.String())
		}
	})

	t.Run("canceled context returns ExitInterrupted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var outBuf bytes.Buffer
		stdin := makePipeFile(t, "")
		out := decideInteractive(ctx, DecisionInput{
			Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone},
			Verdict: GuardVerdict{Action: GuardActionAsk},
			IO:      TerminalIO{Stdin: stdin},
		}, ActionPorts{}, &outBuf, false)

		if out.Kind != OutcomeAbort || out.ExitCode != ExitInterrupted || out.ChosenAction != "interrupted" {
			t.Fatalf("unexpected outcome: %+v", out)
		}
	})

	t.Run("empty enter and q abort cleanly", func(t *testing.T) {
		for _, inp := range []string{"\n", "a\n", "q\n"} {
			var outBuf bytes.Buffer
			stdin := makePipeFile(t, inp)
			out := decideInteractive(context.Background(), DecisionInput{
				Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone},
				Verdict: GuardVerdict{Action: GuardActionAsk},
				IO:      TerminalIO{Stdin: stdin},
			}, ActionPorts{}, &outBuf, false)
			if out.Kind != OutcomeAbort || out.ExitCode != ExitUserAbort {
				t.Fatalf("input %q produced unexpected outcome: %+v", inp, out)
			}
		}
	})

	t.Run("hard block prompt hides continue and trust", func(t *testing.T) {
		var outBuf bytes.Buffer
		stdin := makePipeFile(t, "1\n")
		out := decideInteractive(context.Background(), DecisionInput{
			Command: ClassifiedCommand{Tool: "git", Subcommand: "clone", Kind: KindGitClone},
			Verdict: GuardVerdict{
				Action:             GuardActionAsk,
				HardBlock:          true,
				SupportsQuarantine: true,
				QuarantineApp:      "example-quarantine",
				QuarantineTarget:   "quarantine_clone",
				TrustTarget: &TrustTarget{
					App:     "example-guard",
					Option:  "trusted_sources",
					Entries: []string{"example.com/org"},
				},
			},
			IO: TerminalIO{Stdin: stdin},
		}, ActionPorts{Quarantine: &fakeQuarantineRunner{}, Trust: &fakeTrustMutator{}}, &outBuf, true)

		rendered := outBuf.String()
		if out.Kind != OutcomeAbort || out.ExitCode != ExitUserAbort {
			t.Fatalf("unexpected outcome: %+v", out)
		}
		if strings.Contains(rendered, "Quarantine + Scan") || strings.Contains(rendered, "Continue once") || strings.Contains(rendered, "Trust & Continue") {
			t.Fatalf("hard block must not render override options, got:\n%s", rendered)
		}
	})
}

func TestHasMalwareAdvisoryToken(t *testing.T) {
	if !hasMalwareAdvisoryToken("advisory MAL-2026-1234 detected") {
		t.Fatalf("expected true for MAL-2026-1234 token")
	}
	if hasMalwareAdvisoryToken("NORMAL-1234 safe") {
		t.Fatalf("expected false when MAL- is not at word boundary")
	}
	if hasMalwareAdvisoryToken("MAL-ABC no digit") {
		t.Fatalf("expected false when MAL- is not followed by digit")
	}
}
