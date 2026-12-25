package wiring

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/ux"
)

func TestVerdictFromGuardCheckResponse_EmptyActionFailsClosed(t *testing.T) {
	v := VerdictFromGuardCheckResponse(guardCheckResponse{})
	if v.Action != ux.GuardActionDeny {
		t.Fatalf("Action = %q, want %q", v.Action, ux.GuardActionDeny)
	}
	if v.InfraError == nil {
		t.Fatal("InfraError is nil, want non-nil on empty action and decision")
	}
}

func TestVerdictFromGuardCheckResponse_FalseFlagsAreStickyAcrossApps(t *testing.T) {
	v := VerdictFromGuardCheckResponse(guardCheckResponse{
		Action:      "ask",
		Reason:      "multi-app hit",
		MatchedApps: []string{"strict-guard", "lenient-guard"},
		AppMeta: map[string]guardMetadata{
			"strict-guard": {
				AllowOverride:     boolPtr(false),
				AllowTrustPersist: boolPtr(false),
			},
			"lenient-guard": {
				AllowOverride:     boolPtr(true),
				AllowTrustPersist: boolPtr(true),
				TrustSuggestion: &trustSuggestionMeta{
					ConfigKey: "allowed_sources",
					Op:        "append",
					Value:     "org-x",
				},
			},
		},
	})
	if !v.HardBlock {
		t.Fatal("HardBlock = false, want true")
	}
	if v.AllowOverride == nil || *v.AllowOverride {
		t.Fatalf("AllowOverride = %v, want false (sticky)", v.AllowOverride)
	}
	if v.AllowTrustPersist == nil || *v.AllowTrustPersist {
		t.Fatalf("AllowTrustPersist = %v, want false (sticky)", v.AllowTrustPersist)
	}
	if v.TrustTarget != nil {
		t.Fatalf("TrustTarget = %+v, want nil when any app denies trust persistence", v.TrustTarget)
	}
}

func TestCLIQuarantineRunner_InvalidJSONReturnsError(t *testing.T) {
	bin := buildFakeDG(t)
	t.Setenv("DELIVERY_GATE_BIN", bin)

	tmp := t.TempDir()
	env := append(os.Environ(),
		"FAKE_DG_STDOUT={malformed",
		"FAKE_DG_EXIT=0",
	)
	r := cliQuarantineRunner{
		homeDir: tmp,
		env:     env,
		cls: argv.Classification{
			ActionKind: argv.ActionGHRepoClone,
			CloneURL:   "octo/demo",
		},
	}
	_, err := r.RunQuarantineClone(context.Background(), ux.QuarantineRequest{
		App:    "alpha-guard",
		Action: "quarantine_clone",
		Cwd:    tmp,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid quarantine JSON response") {
		t.Fatalf("err = %v, want invalid quarantine JSON response error", err)
	}
}

func TestBuildManager_PropagatesPathStoreError(t *testing.T) {
	wantErr := errors.New("registry unavailable")
	orig := defaultPathStoreFn
	defaultPathStoreFn = func() (install.PathStore, error) { return nil, wantErr }
	t.Cleanup(func() { defaultPathStoreFn = orig })

	tmp := t.TempDir()
	manifestPath := filepath.Join(tmp, install.ManifestName)
	const origManifest = `{"state":"installed"}`
	if err := os.WriteFile(manifestPath, []byte(origManifest), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := buildManager(tmp); !errors.Is(err, wantErr) {
		t.Fatalf("buildManager err = %v, want %v", err, wantErr)
	}

	t.Setenv("DELIVERY_GATE_HOME", tmp)
	var stdout, stderr bytes.Buffer
	code := RunShellHarnessCLI(context.Background(), []string{"uninstall", "--confirm-owner"}, nil, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("RunShellHarnessCLI exit code = 0, want non-zero (stdout=%q stderr=%q)", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), wantErr.Error()) {
		t.Fatalf("stderr = %q, want %q", stderr.String(), wantErr.Error())
	}
	gotManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("manifest missing after failed uninstall: %v", err)
	}
	if string(gotManifest) != origManifest {
		t.Fatalf("manifest changed: got %q, want %q", string(gotManifest), origManifest)
	}
}
