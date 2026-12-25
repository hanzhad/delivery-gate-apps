package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/ux"
)

func boolPtr(b bool) *bool { return &b }

func TestVerdictFromGuardCheckResponseSeam2Metadata(t *testing.T) {
	resp := guardCheckResponse{
		Action:      "ask",
		Reason:      "untrusted repository owner",
		MatchedApps: []string{"repo-guard-sample"},
		AppMeta: map[string]guardMetadata{
			"repo-guard-sample": {
				AllowOverride:      boolPtr(true),
				AllowTrustPersist:  boolPtr(true),
				SupportsQuarantine: true,
				QuarantineTarget:   "clone",
				TrustSuggestion: &trustSuggestionMeta{
					ConfigKey:    "allowed_owners",
					Op:           "append",
					Value:        "example.com/acme",
					DisplayLabel: "Trust example.com/acme",
				},
			},
		},
	}

	v := VerdictFromGuardCheckResponse(resp)
	if v.Action != ux.GuardActionAsk {
		t.Fatalf("Action = %q, want %q", v.Action, ux.GuardActionAsk)
	}
	if v.HardBlock {
		t.Fatalf("HardBlock = true, want false")
	}
	if !v.SupportsQuarantine || v.QuarantineTarget != "clone" || v.QuarantineApp != "repo-guard-sample" {
		t.Fatalf("unexpected quarantine metadata: %+v", v)
	}
	if v.TrustTarget == nil || v.TrustTarget.App != "repo-guard-sample" || v.TrustTarget.Option != "allowed_owners" {
		t.Fatalf("unexpected trust target: %+v", v.TrustTarget)
	}
	if len(v.TrustTarget.Entries) != 1 || v.TrustTarget.Entries[0] != "example.com/acme" {
		t.Fatalf("unexpected trust entries: %+v", v.TrustTarget.Entries)
	}
}

func TestVerdictFromGuardCheckResponseDeniesTrustOnMalware(t *testing.T) {
	resp := guardCheckResponse{
		Action:      "deny",
		Reason:      "blocked by advisory MAL-2026-0001",
		MatchedApps: []string{"pkg-guard-sample"},
		AppMeta: map[string]guardMetadata{
			"pkg-guard-sample": {
				RuleID:            "MAL-2026-0001",
				ThreatIDs:         []string{"MAL-2026-0001"},
				AllowOverride:     boolPtr(false),
				AllowTrustPersist: boolPtr(false),
				TrustSuggestion: &trustSuggestionMeta{
					ConfigKey:    "allowed_packages",
					Op:           "append",
					Value:        "evil-pkg",
					DisplayLabel: "Trust evil-pkg",
				},
			},
		},
	}

	v := VerdictFromGuardCheckResponse(resp)
	if !v.HardBlock {
		t.Fatalf("expected HardBlock=true for MAL-* verdict")
	}
	if v.AllowTrustPersist == nil || *v.AllowTrustPersist {
		t.Fatalf("expected AllowTrustPersist=false, got %v", v.AllowTrustPersist)
	}
	if v.TrustTarget != nil {
		t.Fatalf("expected TrustTarget=nil when allow_trust_persist is false, got %+v", v.TrustTarget)
	}
}

func TestInstallWindowsPowerShellProfiles(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "dg-home")
	userHome := filepath.Join(tmp, "user")
	binPath := filepath.Join(tmp, "shell-harness.exe")
	if err := os.WriteFile(binPath, []byte("fake"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	psProfiles := install.DefaultWindowsPowerShellProfiles(userHome)
	if len(psProfiles) != 2 {
		t.Fatalf("expected 2 PowerShell profile paths, got %d: %v", len(psProfiles), psProfiles)
	}

	mgr := install.Manager{
		HomeDir:        homeDir,
		UserHome:       userHome,
		BinaryPath:     binPath,
		GOOS:           "windows",
		ProfileTargets: psProfiles,
	}
	mf, err := mgr.Install(install.InstallOptions{ConfirmOwner: true, NoUserPath: true})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	wantLine := `$env:PATH = "` + mf.ShimsDir + `;$env:PATH"`
	for _, p := range psProfiles {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read profile %s: %v", p, err)
		}
		text := string(raw)
		if !strings.Contains(text, wantLine) {
			t.Errorf("profile %s missing %q:\n%s", p, wantLine, text)
		}
	}

	if err := mgr.Uninstall(); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	for _, p := range psProfiles {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read profile after uninstall %s: %v", p, err)
		}
		if strings.Contains(string(raw), install.MarkerBegin) {
			t.Errorf("profile %s still contains harness marker after uninstall:\n%s", p, string(raw))
		}
	}
}

func TestHarnessRPCLifecycle(t *testing.T) {
	tmp := t.TempDir()
	app := newShellHarnessApp()
	ctx := context.Background()

	st, err := app.Status(ctx, map[string]any{"home_dir": tmp})
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if m, _ := st.(map[string]any); m["installed"] != false {
		t.Fatalf("expected installed=false before install, got %v", st)
	}

	if _, err := app.Install(ctx, map[string]any{
		"home_dir":      tmp,
		"confirm_owner": true,
		"no_profile":    true,
		"no_user_path":  true,
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	st, err = app.Status(ctx, map[string]any{"home_dir": tmp})
	if err != nil {
		t.Fatalf("Status after install failed: %v", err)
	}
	if m, _ := st.(map[string]any); m["installed"] != true {
		t.Fatalf("expected installed=true after install, got %v", st)
	}

	if _, err := app.Uninstall(ctx, map[string]any{"home_dir": tmp}); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
}

func TestArgvFastPathClassification(t *testing.T) {
	if cls := argv.Classify("git", []string{"status"}); cls.Guarded {
		t.Fatalf("expected git status to be unguarded fast-path")
	}
	if cls := argv.Classify("npm", []string{"--version"}); cls.Guarded {
		t.Fatalf("expected npm --version to be unguarded fast-path")
	}
	if cls := argv.Classify("git", []string{"clone", "https://example.com/org/repo.git"}); !cls.Guarded {
		t.Fatalf("expected git clone to be guarded")
	}
}
