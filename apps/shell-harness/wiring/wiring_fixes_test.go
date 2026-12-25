package wiring

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/argv"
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
