package install

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToMSYSPath(t *testing.T) {
	got := ToMSYSPath(`C:\work\dg\.delivery-gate\shims`)
	want := "/c/work/dg/.delivery-gate/shims"
	if got != want {
		t.Fatalf("ToMSYSPath() = %q, want %q", got, want)
	}

	gotLower := ToMSYSPath(`d:\tools\shims`)
	wantLower := "/d/tools/shims"
	if gotLower != wantLower {
		t.Fatalf("ToMSYSPath(lower) = %q, want %q", gotLower, wantLower)
	}

	gotPOSIX := ToMSYSPath("/usr/local/bin")
	if gotPOSIX != "/usr/local/bin" {
		t.Fatalf("ToMSYSPath(posix) = %q, want /usr/local/bin", gotPOSIX)
	}
}

func TestPOSIXProfileFormatReplaceAndRemove(t *testing.T) {
	if got := formatProfileLine("/opt/dg/.bashrc", "/opt/dg/.dg/shims"); got != `export PATH="/opt/dg/.dg/shims":"$PATH"` {
		t.Fatalf("formatProfileLine(.bashrc) = %q", got)
	}
	if got := formatProfileLine("/opt/dg/.zshrc", "/opt/dg/my shims"); got != `export PATH="/opt/dg/my shims":"$PATH"` {
		t.Fatalf("formatProfileLine(.zshrc spaces) = %q", got)
	}

	home := t.TempDir()
	profile := filepath.Join(home, ".bashrc")
	initial := "# existing line\nalias ll='ls -la'\n"
	if err := os.WriteFile(profile, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial profile: %v", err)
	}

	shimsV1 := filepath.Join(home, ".dg-v1", "shims")
	if _, existed, err := editProfile(profile, home, shimsV1, false); err != nil {
		t.Fatalf("install editProfile failed: %v", err)
	} else if !existed {
		t.Fatalf("expected existed=true for existing profile")
	}

	raw, err := os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after install: %v", err)
	}
	text := string(raw)
	if !strings.HasPrefix(text, initial) {
		t.Fatalf("existing profile content was modified:\n%s", text)
	}
	if !strings.Contains(text, MarkerBegin) || !strings.Contains(text, MarkerEnd) {
		t.Fatalf("profile missing begin/end markers:\n%s", text)
	}
	wantV1 := formatProfileLine(profile, shimsV1)
	if !strings.Contains(text, wantV1) {
		t.Fatalf("profile missing %q:\n%s", wantV1, text)
	}

	shimsV2 := filepath.Join(home, ".dg-v2", "shims")
	if _, _, err := editProfile(profile, home, shimsV2, false); err != nil {
		t.Fatalf("replace editProfile failed: %v", err)
	}
	raw, err = os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after replace: %v", err)
	}
	text = string(raw)
	if strings.Count(text, MarkerBegin) != 1 || strings.Count(text, MarkerEnd) != 1 {
		t.Fatalf("expected exactly one marker pair after replace:\n%s", text)
	}
	if strings.Contains(text, shimsV1) {
		t.Fatalf("old shims dir remained after replace:\n%s", text)
	}
	if !strings.Contains(text, formatProfileLine(profile, shimsV2)) {
		t.Fatalf("new shims dir missing after replace:\n%s", text)
	}

	if _, _, err := editProfile(profile, home, "", true); err != nil {
		t.Fatalf("remove editProfile failed: %v", err)
	}
	raw, err = os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after remove: %v", err)
	}
	if string(raw) != initial {
		t.Fatalf("profile after remove = %q, want %q", string(raw), initial)
	}
}

func TestPOSIXProfilePreservesNoTrailingEOL(t *testing.T) {
	home := t.TempDir()
	profile := filepath.Join(home, ".profile")
	initial := "export EDITOR=vi"
	if err := os.WriteFile(profile, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial profile: %v", err)
	}

	if _, _, err := editProfile(profile, home, "/tmp/shims", false); err != nil {
		t.Fatalf("install editProfile failed: %v", err)
	}
	if _, _, err := editProfile(profile, home, "", true); err != nil {
		t.Fatalf("remove editProfile failed: %v", err)
	}
	raw, err := os.ReadFile(profile)
	if err != nil {
		t.Fatalf("read profile after remove: %v", err)
	}
	if string(raw) != initial {
		t.Fatalf("profile after remove = %q, want %q", string(raw), initial)
	}
}

func TestCorruptProfileMarkersRejected(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "missing end", body: MarkerBegin + "\nexport PATH=/tmp:$PATH\n"},
		{name: "missing begin", body: "export PATH=/tmp:$PATH\n" + MarkerEnd + "\n"},
		{name: "reversed", body: MarkerEnd + "\n" + MarkerBegin + "\n"},
		{name: "duplicate begin", body: MarkerBegin + "\n" + MarkerBegin + "\n" + MarkerEnd + "\n"},
		{name: "duplicate end", body: MarkerBegin + "\n" + MarkerEnd + "\n" + MarkerEnd + "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			profile := filepath.Join(home, ".bashrc")
			if err := os.WriteFile(profile, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write corrupt profile: %v", err)
			}
			_, _, err := editProfile(profile, home, "/tmp/shims", false)
			var ie *Error
			if !errors.As(err, &ie) || ie.Code != ErrProfileMarkerCorrupt {
				t.Fatalf("expected Error{%s}, got %v", ErrProfileMarkerCorrupt, err)
			}
		})
	}
}

func TestWindowsPowerShellProfileDiscoveryAndRendering(t *testing.T) {
	if got := DefaultWindowsPowerShellProfiles(""); len(got) != 0 {
		t.Fatalf("DefaultWindowsPowerShellProfiles(\"\") = %v, want empty", got)
	}

	userHome := filepath.Join(t.TempDir(), "user")
	profiles := DefaultWindowsPowerShellProfiles(userHome)
	wantPS51 := filepath.Join(userHome, "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")
	wantPS7 := filepath.Join(userHome, "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1")
	if len(profiles) != 2 {
		t.Fatalf("DefaultWindowsPowerShellProfiles returned %d paths: %v", len(profiles), profiles)
	}
	if profiles[0] != wantPS51 || profiles[1] != wantPS7 {
		t.Fatalf("DefaultWindowsPowerShellProfiles = %v, want [%s %s]", profiles, wantPS51, wantPS7)
	}

	if !isPowerShellProfile(wantPS51) || !isPowerShellProfile(wantPS7) || !isPowerShellProfile("PROFILE.PS1") {
		t.Fatalf("expected .ps1 paths to be recognized as PowerShell profiles")
	}
	if isPowerShellProfile(".bashrc") || isPowerShellProfile(".zshrc") || isPowerShellProfile(".profile") {
		t.Fatalf("POSIX profile paths must not be treated as PowerShell profiles")
	}

	shimsDir := `C:\work\dg\.delivery-gate\shims`
	wantLine := `$env:PATH = "` + shimsDir + `;$env:PATH"`
	for _, p := range profiles {
		if got := formatProfileLine(p, shimsDir); got != wantLine {
			t.Fatalf("formatProfileLine(%s) = %q, want %q", p, got, wantLine)
		}
	}

	escapedLine := formatProfileLine(wantPS7, `C:\work\dg\"quoted"\shims`)
	wantEscaped := `$env:PATH = "C:\work\dg\` + "`\"" + `quoted` + "`\"" + `\shims;$env:PATH"`
	if escapedLine != wantEscaped {
		t.Fatalf("formatProfileLine(quoted) = %q, want %q", escapedLine, wantEscaped)
	}

	bom := []byte{0xEF, 0xBB, 0xBF}
	for _, p := range profiles {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("mkdir profile dir: %v", err)
		}
		initial := append(bytes.Clone(bom), []byte("Set-StrictMode -Version Latest\r\n")...)
		if err := os.WriteFile(p, initial, 0o600); err != nil {
			t.Fatalf("write initial ps1 profile: %v", err)
		}

		if _, _, err := editProfile(p, userHome, shimsDir, false); err != nil {
			t.Fatalf("editProfile(%s) install failed: %v", p, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read ps1 profile: %v", err)
		}
		if !bytes.HasPrefix(raw, bom) {
			t.Fatalf("profile %s lost UTF-8 BOM", p)
		}
		text := string(raw)
		if !strings.Contains(text, wantLine) {
			t.Fatalf("profile %s missing %q:\n%s", p, wantLine, text)
		}
		if !strings.Contains(text, "\r\n") {
			t.Fatalf("profile %s did not preserve CRLF line endings", p)
		}
		if strings.Contains(strings.ToLower(text), "executionpolicy") {
			t.Fatalf("profile %s must not mutate ExecutionPolicy:\n%s", p, text)
		}

		if _, _, err := editProfile(p, userHome, "", true); err != nil {
			t.Fatalf("editProfile(%s) remove failed: %v", p, err)
		}
		after, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read ps1 profile after remove: %v", err)
		}
		if !bytes.Equal(after, initial) {
			t.Fatalf("profile %s after remove = %q, want %q", p, string(after), string(initial))
		}
	}
}

func TestInstallPackagePurityAndNoExecutionPolicyMutation(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	forbiddenSiblings := []string{
		"untrusted-repo-guard",
		"osv-pkg-guard",
		"socket-pkg-guard",
		"lockfile-integrity-guard",
		"archive-ingress-guard",
		"host-shell-exec-guard",
		"host-tools-guard",
		"host-node-guard",
		"ai-config-guard",
		"destructive-cmd-guard",
		"secrets-guard",
		"ssh-guard",
		"engine-self-protection",
		"coordinator-barrier",
		"host-barrier",
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports of %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, "internal/") || strings.HasSuffix(path, "/internal") {
				t.Errorf("%s imports forbidden internal package %q", name, path)
			}
		}
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		lower := strings.ToLower(string(raw))
		for _, sibling := range forbiddenSiblings {
			if strings.Contains(lower, sibling) {
				t.Errorf("%s mentions sibling app %q", name, sibling)
			}
		}
		if strings.Contains(lower, "executionpolicy") {
			t.Errorf("%s references ExecutionPolicy", name)
		}
	}
}
