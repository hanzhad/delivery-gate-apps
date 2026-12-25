package wiring

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/ux"
)

var (
	_ ux.TrustMutator     = cliTrustMutator{}
	_ ux.QuarantineRunner = cliQuarantineRunner{}
)

type cliCallRecord struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
}

var (
	fakeBinOnce sync.Once
	fakeBinPath string
	fakeBinErr  error
)

const fakeDGSource = `package main

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
)

type record struct {
	Args  []string ` + "`json:\"args\"`" + `
	Stdin string   ` + "`json:\"stdin\"`" + `
}

func main() {
	in, _ := io.ReadAll(os.Stdin)
	if logPath := os.Getenv("FAKE_DG_LOG"); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			b, _ := json.Marshal(record{Args: os.Args[1:], Stdin: string(in)})
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
	if out := os.Getenv("FAKE_DG_STDOUT"); out != "" {
		_, _ = io.WriteString(os.Stdout, out)
	}
	if errOut := os.Getenv("FAKE_DG_STDERR"); errOut != "" {
		_, _ = io.WriteString(os.Stderr, errOut)
	}
	code := 0
	if raw := os.Getenv("FAKE_DG_EXIT"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			code = parsed
		}
	}
	os.Exit(code)
}
`

func buildFakeDG(t *testing.T) string {
	t.Helper()
	fakeBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "shell-harness-fake-dg-*")
		if err != nil {
			fakeBinErr = err
			return
		}
		src := filepath.Join(dir, "main.go")
		if err := os.WriteFile(src, []byte(fakeDGSource), 0o600); err != nil {
			fakeBinErr = err
			return
		}
		name := "delivery-gate"
		if goruntime.GOOS == "windows" {
			name += ".exe"
		}
		out := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", out, src)
		if b, err := cmd.CombinedOutput(); err != nil {
			fakeBinErr = &buildError{msg: string(b), err: err}
			return
		}
		fakeBinPath = out
	})
	if fakeBinErr != nil {
		t.Fatalf("build fake delivery-gate binary: %v", fakeBinErr)
	}
	return fakeBinPath
}

type buildError struct {
	msg string
	err error
}

func (e *buildError) Error() string {
	return e.err.Error() + ": " + e.msg
}

func readCallRecords(t *testing.T, logPath string) []cliCallRecord {
	t.Helper()
	f, err := os.Open(logPath)
	if err != nil {
		t.Fatalf("open call log: %v", err)
	}
	defer func() { _ = f.Close() }()
	var recs []cliCallRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r cliCallRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("decode call record: %v", err)
		}
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan call log: %v", err)
	}
	return recs
}

func boolPtr(v bool) *bool { return &v }

func TestEvaluateGuardCLI_SuccessAndStdinPayload(t *testing.T) {
	bin := buildFakeDG(t)
	t.Setenv("DELIVERY_GATE_BIN", bin)

	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "work")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(tmp, "calls.jsonl")
	respJSON := `{
		"action": "ask",
		"reason": "review required",
		"matched_apps": ["alpha-guard"],
		"app_meta": {
			"alpha-guard": {
				"rule_id": "RULE-1",
				"supports_quarantine": true,
				"quarantine_target": "quarantine_clone",
				"allow_override": true,
				"allow_trust_persist": true,
				"trust_suggestion": {
					"config_key": "allowed_sources",
					"op": "append",
					"value": "org-a",
					"display_label": "Trust org-a"
				}
			}
		}
	}`
	env := append(os.Environ(),
		"FAKE_DG_LOG="+logPath,
		"FAKE_DG_STDOUT="+respJSON,
		"FAKE_DG_EXIT=0",
	)
	cls := argv.Classification{
		RawArgv:       []string{"git", "clone", "https://example.invalid/org-a/demo.git"},
		NormalizedCmd: []string{"git", "clone"},
	}

	got := evaluateGuardCLI(context.Background(), homeDir, cls, cwd, env)
	if got.InfraError != nil {
		t.Fatalf("unexpected InfraError: %v", got.InfraError)
	}
	if got.Action != ux.GuardActionAsk {
		t.Fatalf("Action = %q, want %q", got.Action, ux.GuardActionAsk)
	}
	if got.Reason != "review required" {
		t.Fatalf("Reason = %q, want %q", got.Reason, "review required")
	}
	if got.GuardApp != "alpha-guard" {
		t.Fatalf("GuardApp = %q, want %q", got.GuardApp, "alpha-guard")
	}
	if got.Code != "RULE-1" {
		t.Fatalf("Code = %q, want %q", got.Code, "RULE-1")
	}
	if !got.SupportsQuarantine || got.QuarantineApp != "alpha-guard" || got.QuarantineTarget != "quarantine_clone" {
		t.Fatalf("unexpected quarantine metadata: %+v", got)
	}
	if got.AllowOverride == nil || !*got.AllowOverride {
		t.Fatalf("AllowOverride = %v, want true", got.AllowOverride)
	}
	if got.AllowTrustPersist == nil || !*got.AllowTrustPersist {
		t.Fatalf("AllowTrustPersist = %v, want true", got.AllowTrustPersist)
	}
	if got.TrustTarget == nil {
		t.Fatal("TrustTarget is nil, want populated")
	}
	if got.TrustTarget.App != "alpha-guard" || got.TrustTarget.Option != "allowed_sources" || !slices.Equal(got.TrustTarget.Entries, []string{"org-a"}) || got.TrustTarget.DisplayLabel != "Trust org-a" {
		t.Fatalf("unexpected TrustTarget: %+v", got.TrustTarget)
	}

	recs := readCallRecords(t, logPath)
	if len(recs) != 1 {
		t.Fatalf("got %d calls, want 1", len(recs))
	}
	wantArgs := []string{"guard", "check", "--scope", "global", "--stdin-json"}
	if !slices.Equal(recs[0].Args, wantArgs) {
		t.Fatalf("args = %v, want %v", recs[0].Args, wantArgs)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(recs[0].Stdin), &sent); err != nil {
		t.Fatalf("decode stdin payload: %v", err)
	}
	if sent["cwd"] != cwd {
		t.Fatalf("stdin cwd = %v, want %q", sent["cwd"], cwd)
	}
	if _, ok := sent["argv"].([]any); !ok {
		t.Fatalf("stdin argv missing or wrong type: %T", sent["argv"])
	}
	if _, ok := sent["normalized_cmd"].([]any); !ok {
		t.Fatalf("stdin normalized_cmd missing or wrong type: %T", sent["normalized_cmd"])
	}
}

func TestEvaluateGuardCLI_NonZeroExitFailsClosed(t *testing.T) {
	bin := buildFakeDG(t)
	t.Setenv("DELIVERY_GATE_BIN", bin)

	tmp := t.TempDir()
	env := append(os.Environ(),
		"FAKE_DG_STDERR=guard backend unavailable",
		"FAKE_DG_EXIT=1",
	)
	got := evaluateGuardCLI(context.Background(), tmp, argv.Classification{RawArgv: []string{"git", "clone"}}, tmp, env)
	if got.Action != ux.GuardActionDeny {
		t.Fatalf("Action = %q, want %q", got.Action, ux.GuardActionDeny)
	}
	if got.InfraError == nil {
		t.Fatal("InfraError is nil, want non-nil on non-zero exit")
	}
	if !strings.Contains(got.Reason, "guard backend unavailable") {
		t.Fatalf("Reason = %q, want stderr detail", got.Reason)
	}
}

func TestEvaluateGuardCLI_InvalidJSONFailsClosed(t *testing.T) {
	bin := buildFakeDG(t)
	t.Setenv("DELIVERY_GATE_BIN", bin)

	tmp := t.TempDir()
	env := append(os.Environ(),
		"FAKE_DG_STDOUT={not-json",
		"FAKE_DG_EXIT=0",
	)
	got := evaluateGuardCLI(context.Background(), tmp, argv.Classification{RawArgv: []string{"git", "clone"}}, tmp, env)
	if got.Action != ux.GuardActionDeny {
		t.Fatalf("Action = %q, want %q", got.Action, ux.GuardActionDeny)
	}
	if got.InfraError == nil {
		t.Fatal("InfraError is nil, want non-nil on invalid JSON")
	}
}

func TestVerdictFromGuardCheckResponse_MetadataMapping(t *testing.T) {
	t.Run("allow_override false sets hard block", func(t *testing.T) {
		v := VerdictFromGuardCheckResponse(guardCheckResponse{
			Action:      "deny",
			Reason:      "blocked by policy",
			MatchedApps: []string{"beta-guard"},
			AppMeta: map[string]guardMetadata{
				"beta-guard": {
					RuleID:        "POL-9",
					AllowOverride: boolPtr(false),
				},
			},
		})
		if !v.HardBlock {
			t.Fatal("HardBlock = false, want true")
		}
		if v.AllowOverride == nil || *v.AllowOverride {
			t.Fatalf("AllowOverride = %v, want false", v.AllowOverride)
		}
	})

	t.Run("allow_trust_persist false clears trust target", func(t *testing.T) {
		v := VerdictFromGuardCheckResponse(guardCheckResponse{
			Action:      "ask",
			Reason:      "review",
			MatchedApps: []string{"beta-guard"},
			AppMeta: map[string]guardMetadata{
				"beta-guard": {
					AllowTrustPersist: boolPtr(false),
					TrustSuggestion: &trustSuggestionMeta{
						ConfigKey: "allowed_sources",
						Op:        "append",
						Value:     "org-x",
					},
				},
			},
		})
		if v.TrustTarget != nil {
			t.Fatalf("TrustTarget = %+v, want nil when allow_trust_persist is false", v.TrustTarget)
		}
	})

	t.Run("MAL threat id sets hard block and advisory ids", func(t *testing.T) {
		v := VerdictFromGuardCheckResponse(guardCheckResponse{
			Action:      "deny",
			Reason:      "advisory hit",
			MatchedApps: []string{"pkg-check-guard"},
			AppMeta: map[string]guardMetadata{
				"pkg-check-guard": {
					ThreatIDs: []string{"MAL-2026-0001"},
				},
			},
		})
		if !v.HardBlock {
			t.Fatal("HardBlock = false, want true for MAL- threat id")
		}
		if !slices.Contains(v.AdvisoryIDs, "MAL-2026-0001") {
			t.Fatalf("AdvisoryIDs = %v, want MAL-2026-0001", v.AdvisoryIDs)
		}
	})

	t.Run("decision fallback and non-append trust op", func(t *testing.T) {
		v := VerdictFromGuardCheckResponse(guardCheckResponse{
			Decision: "ask",
			AppMeta: map[string]guardMetadata{
				"custom-guard": {
					SupportsQuarantine: true,
					QuarantineTarget:   "scan_clone",
					TrustSuggestion: &trustSuggestionMeta{
						ConfigKey: "allowed_sources",
						Op:        "replace",
						Value:     "org-y",
					},
				},
			},
		})
		if v.Action != ux.GuardActionAsk {
			t.Fatalf("Action = %q, want %q", v.Action, ux.GuardActionAsk)
		}
		if v.GuardApp != "custom-guard" {
			t.Fatalf("GuardApp = %q, want custom-guard", v.GuardApp)
		}
		if !v.SupportsQuarantine || v.QuarantineApp != "custom-guard" || v.QuarantineTarget != "scan_clone" {
			t.Fatalf("unexpected quarantine fields: %+v", v)
		}
		if v.TrustTarget != nil {
			t.Fatalf("TrustTarget = %+v, want nil for non-append op", v.TrustTarget)
		}
	})
}

func TestCLITrustMutator_AddTrust(t *testing.T) {
	bin := buildFakeDG(t)
	t.Setenv("DELIVERY_GATE_BIN", bin)

	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "trust.jsonl")
	env := append(os.Environ(),
		"FAKE_DG_LOG="+logPath,
		"FAKE_DG_EXIT=0",
	)
	m := cliTrustMutator{homeDir: tmp, env: env}
	res, err := m.AddTrust(context.Background(), ux.TrustMutation{
		App:          "alpha-guard",
		Option:       "allowed_sources",
		Entries:      []string{"org-a", "org-b"},
		ConfirmOwner: true,
	})
	if err != nil {
		t.Fatalf("AddTrust error: %v", err)
	}
	if !slices.Equal(res.Added, []string{"org-a", "org-b"}) {
		t.Fatalf("Added = %v, want [org-a org-b]", res.Added)
	}
	wantPath := filepath.Join(tmp, "config.json")
	if res.ConfigPath != wantPath {
		t.Fatalf("ConfigPath = %q, want %q", res.ConfigPath, wantPath)
	}
	recs := readCallRecords(t, logPath)
	if len(recs) != 2 {
		t.Fatalf("got %d calls, want 2", len(recs))
	}
	want0 := []string{"config", "trust-append", "--global", "--app", "alpha-guard", "--key", "allowed_sources", "--value", "org-a"}
	want1 := []string{"config", "trust-append", "--global", "--app", "alpha-guard", "--key", "allowed_sources", "--value", "org-b"}
	if !slices.Equal(recs[0].Args, want0) {
		t.Fatalf("call 0 args = %v, want %v", recs[0].Args, want0)
	}
	if !slices.Equal(recs[1].Args, want1) {
		t.Fatalf("call 1 args = %v, want %v", recs[1].Args, want1)
	}

	t.Run("failure returns error", func(t *testing.T) {
		failEnv := append(os.Environ(), "FAKE_DG_STDERR=permission denied", "FAKE_DG_EXIT=1")
		_, err := cliTrustMutator{homeDir: tmp, env: failEnv}.AddTrust(context.Background(), ux.TrustMutation{
			App:     "alpha-guard",
			Option:  "allowed_sources",
			Entries: []string{"org-c"},
		})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("err = %v, want permission denied", err)
		}
	})
}

func TestCLIQuarantineRunner_RunQuarantineClone(t *testing.T) {
	bin := buildFakeDG(t)
	t.Setenv("DELIVERY_GATE_BIN", bin)

	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "quarantine.jsonl")
	env := append(os.Environ(),
		"FAKE_DG_LOG="+logPath,
		`FAKE_DG_STDOUT={"scan_status":"SUSPICIOUS","quarantine_path":"out","summary":"flagged"}`,
		"FAKE_DG_EXIT=10",
	)
	r := cliQuarantineRunner{
		homeDir: tmp,
		env:     env,
		cls: argv.Classification{
			ActionKind: argv.ActionGHRepoClone,
			CloneURL:   "octo/demo",
		},
	}
	res, err := r.RunQuarantineClone(context.Background(), ux.QuarantineRequest{
		App:     "alpha-guard",
		Action:  "quarantine_clone",
		DestDir: "out",
		Cwd:     tmp,
	})
	if err != nil {
		t.Fatalf("RunQuarantineClone error: %v", err)
	}
	if res.ExitCode != 10 || res.ScanStatus != "SUSPICIOUS" || res.TargetPath != "out" || !res.Quarantined || res.Summary != "flagged" {
		t.Fatalf("unexpected QuarantineResult: %+v", res)
	}
	recs := readCallRecords(t, logPath)
	if len(recs) != 1 {
		t.Fatalf("got %d calls, want 1", len(recs))
	}
	wantArgs := []string{"app", "run", "--global", "alpha-guard", "quarantine_clone", "https://github.com/octo/demo.git", "out"}
	if !slices.Equal(recs[0].Args, wantArgs) {
		t.Fatalf("args = %v, want %v", recs[0].Args, wantArgs)
	}

	t.Run("missing app or action returns error", func(t *testing.T) {
		if _, err := r.RunQuarantineClone(context.Background(), ux.QuarantineRequest{Action: "quarantine_clone"}); err == nil {
			t.Fatal("expected error when app is empty")
		}
		if _, err := r.RunQuarantineClone(context.Background(), ux.QuarantineRequest{App: "alpha-guard"}); err == nil {
			t.Fatal("expected error when action is empty")
		}
	})
}

func TestNormalizeQuarantineURL(t *testing.T) {
	cases := []struct {
		name string
		cls  argv.Classification
		want string
	}{
		{
			name: "gh shorthand",
			cls:  argv.Classification{ActionKind: argv.ActionGHRepoClone, CloneURL: "octo/demo"},
			want: "https://github.com/octo/demo.git",
		},
		{
			name: "gh shorthand with .git",
			cls:  argv.Classification{ActionKind: argv.ActionGHRepoClone, CloneURL: "octo/demo.git"},
			want: "https://github.com/octo/demo.git",
		},
		{
			name: "full url unchanged",
			cls:  argv.Classification{ActionKind: argv.ActionGHRepoClone, CloneURL: "https://example.invalid/octo/demo.git"},
			want: "https://example.invalid/octo/demo.git",
		},
		{
			name: "git clone shorthand unchanged",
			cls:  argv.Classification{ActionKind: argv.ActionClone, CloneURL: "octo/demo"},
			want: "octo/demo",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeQuarantineURL(tc.cls); got != tc.want {
				t.Fatalf("NormalizeQuarantineURL() = %q, want %q", got, tc.want)
			}
		})
	}
}
