// Package ux provides interactive TTY and non-TTY fail-closed decision UX
// for the system shell harness.
package ux

import (
	"context"
	"io"
	"os"
)

// GuardAction represents a guard verdict action without importing engine internals.
type GuardAction string

const (
	GuardActionAllow   GuardAction = "allow"
	GuardActionAsk     GuardAction = "ask"
	GuardActionDeny    GuardAction = "deny"
	GuardActionRewrite GuardAction = "rewrite"
)

const (
	ExitBlockedInfra   = 7
	ExitGuardDeny      = 77
	ExitGuardAskNonTTY = 78
	ExitUserAbort      = 79
	ExitInterrupted    = 130

	OutcomeAbort      = "abort"
	OutcomeExecNative = "exec_native"
	OutcomeHandled    = "handled"

	KindGitClone     = "git_clone"
	KindGHRepoClone  = "gh_repo_clone"
	KindGitSubmodule = "git_submodule"
	KindPkgInstall   = "pkg_install"
)

// TerminalIO binds streams and environment inspected by the UX layer.
type TerminalIO struct {
	Stdin               *os.File
	Stderr              *os.File
	Env                 func(string) string
	ForceNonInteractive bool
}

// ClassifiedCommand describes the intercepted tool invocation.
type ClassifiedCommand struct {
	Tool       string
	Subcommand string
	Kind       string
	RawArgv    []string
	Target     string
	DestDir    string
	Cwd        string
}

// TrustTarget identifies a metadata-suggested global app option list mutation.
type TrustTarget struct {
	App          string
	Option       string
	Entries      []string
	DisplayLabel string
}

// GuardVerdict summarizes the global guard evaluation result using Seam 2 metadata.
type GuardVerdict struct {
	Action             GuardAction
	GuardApp           string
	RuleName           string
	Code               string
	Reason             string
	AdvisoryIDs        []string
	HardBlock          bool
	AllowOverride      *bool
	AllowTrustPersist  *bool
	SupportsQuarantine bool
	QuarantineApp      string
	QuarantineTarget   string
	TrustTarget        *TrustTarget
	InfraError         error
}

// DecisionInput contains all inputs required to evaluate a UX decision.
type DecisionInput struct {
	Command ClassifiedCommand
	Verdict GuardVerdict
	IO      TerminalIO
}

// DecisionOutcome reports the action chosen by Decide.
type DecisionOutcome struct {
	Kind                string
	ExitCode            int
	ChosenAction        string
	SuppressNestedGuard bool
}

// TrustMutation requests adding entries to a global app option list.
type TrustMutation struct {
	App          string
	Option       string
	Entries      []string
	ConfirmOwner bool
}

// TrustMutationResult reports the outcome of a TrustMutation.
type TrustMutationResult struct {
	Added      []string
	ConfigPath string
}

// QuarantineRequest describes a quarantine clone action.
type QuarantineRequest struct {
	App     string
	Action  string
	RepoURL string
	DestDir string
	Cwd     string
	Stderr  io.Writer
}

// QuarantineResult summarizes a completed quarantine clone action.
type QuarantineResult struct {
	ExitCode    int
	ScanStatus  string
	TargetPath  string
	Quarantined bool
	Summary     string
}

// TrustMutator persists owner-approved trust entries to global configuration.
type TrustMutator interface {
	AddTrust(ctx context.Context, req TrustMutation) (TrustMutationResult, error)
}

// QuarantineRunner executes a quarantine clone and scan through an installed app.
type QuarantineRunner interface {
	RunQuarantineClone(ctx context.Context, req QuarantineRequest) (QuarantineResult, error)
}

// ActionPorts provides optional action handlers invoked by interactive choices.
type ActionPorts struct {
	Trust      TrustMutator
	Quarantine QuarantineRunner
}
