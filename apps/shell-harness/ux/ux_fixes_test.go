package ux

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMalwareReasonTokenIsHardBlock(t *testing.T) {
	verdict := GuardVerdict{
		Action: GuardActionAsk,
		Reason: "advisory MAL-2026-1234 detected",
	}
	if !isHardBlock(verdict) {
		t.Fatalf("expected isHardBlock to return true for MAL- advisory token in Reason")
	}

	out := Decide(context.Background(), DecisionInput{
		Command: ClassifiedCommand{Tool: "npm", Subcommand: "install", RawArgv: []string{"npm", "install", "bad"}},
		Verdict: verdict,
		IO: TerminalIO{
			ForceNonInteractive: true,
		},
	}, ActionPorts{})

	if out.ExitCode != ExitGuardDeny {
		t.Fatalf("exit code = %d, want %d (ExitGuardDeny)", out.ExitCode, ExitGuardDeny)
	}
	if out.Kind != OutcomeAbort {
		t.Fatalf("outcome kind = %v, want %v (OutcomeAbort)", out.Kind, OutcomeAbort)
	}

	opts := buildMenuOptions(isHardBlock(verdict), true, true, true, &TrustTarget{App: "pkg", Option: "allow"})
	if len(opts) != 1 || opts[0].id != "abort" {
		t.Fatalf("menu options = %+v, want only abort", opts)
	}
}

func TestStartLineReaderStopsOnDone(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = r.Close() }()

	// Write more than the old buffer size (4 lines) before reading.
	if _, err := w.WriteString("1\n2\n3\n4\n5\n6\n"); err != nil {
		t.Fatalf("write pipe: %v", err)
	}
	_ = w.Close()

	done := make(chan struct{})
	lines, requestLine := startLineReader(r, done)

	requestLine()
	line, ok, canceled := readNextLine(context.Background(), lines)
	if canceled || !ok || strings.TrimSpace(line) != "1" {
		t.Fatalf("first read = (%q, ok=%v, canceled=%v), want (\"1\", true, false)", line, ok, canceled)
	}

	close(done)
	deadline := time.Now().Add(2 * time.Second)
	closed := false
	for time.Now().Before(deadline) {
		if _, open := <-lines; !open {
			closed = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !closed {
		t.Fatalf("reader channel did not close after done was closed")
	}

	// Confirm remaining lines were not consumed by the reader goroutine.
	rest := make([]byte, 64)
	n, _ := r.Read(rest)
	if got := string(rest[:n]); !strings.HasPrefix(got, "2\n") {
		t.Fatalf("remaining stdin = %q, want prefix %q", got, "2\n")
	}
}
