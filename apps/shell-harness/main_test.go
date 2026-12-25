package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/install"
	"github.com/hanzhad/delivery-gate-apps/apps/shell-harness/wiring"
	"github.com/hanzhad/delivery-gate/sdk"
)

type fakePathStore struct {
	values map[string]string
	types  map[string]string
	writes []string
}

func (f *fakePathStore) Read(scope string) (string, string, error) {
	t := f.types[scope]
	if t == "" {
		t = "EXPAND_SZ"
	}
	return f.values[scope], t, nil
}

func (f *fakePathStore) Write(scope, value, valueType string) error {
	f.values[scope] = value
	f.types[scope] = valueType
	f.writes = append(f.writes, scope+"="+value)
	return nil
}

func TestShellHarnessRPCLifecycle(t *testing.T) {
	app := newShellHarnessApp()
	if err := app.Initialize(context.Background(), nil); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	homeDir := t.TempDir()
	input := strings.NewReader(
		`{"api_version":1,"id":1,"method":"initialize","params":{}}` + "\n" +
			`{"api_version":1,"id":2,"method":"harness.status","params":{"home_dir":` + mustJSON(homeDir) + `}}` + "\n" +
			`{"api_version":1,"id":3,"method":"harness.install","params":{"home_dir":` + mustJSON(homeDir) + `,"no_profile":true,"intercept_tools":["cargo"]}}` + "\n" +
			`{"api_version":1,"id":4,"method":"harness.status","params":{"home_dir":` + mustJSON(homeDir) + `}}` + "\n" +
			`{"api_version":1,"id":5,"method":"harness.sync_rules","params":{}}` + "\n" +
			`{"api_version":1,"id":6,"method":"harness.uninstall","params":{"home_dir":` + mustJSON(homeDir) + `}}` + "\n" +
			`{"api_version":1,"id":7,"method":"shutdown","params":{}}` + "\n",
	)
	var out bytes.Buffer
	code := sdk.RunCLI(app, appMeta(), nil, input, &out)
	if code != 0 {
		t.Fatalf("RunCLI exit code = %d, want 0; output: %s", code, out.String())
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 {
		t.Fatalf("got %d JSON-RPC responses, want 7:\n%s", len(lines), out.String())
	}
	for i, line := range lines {
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("line %d invalid JSON: %v", i+1, err)
		}
		if resp["ok"] != true {
			t.Errorf("response %d not ok: %v", i+1, resp)
		}
	}
}

func TestShellHarnessRPCUsesPathStoreOnExplicitHome(t *testing.T) {
	store := &fakePathStore{
		values: map[string]string{"hkcu": `C:\Windows\System32`},
		types:  map[string]string{"hkcu": "EXPAND_SZ"},
	}
	origBuild := buildManagerFn
	t.Cleanup(func() { buildManagerFn = origBuild })
	buildManagerFn = func(homeDir string) (install.Manager, error) {
		mgr, err := wiring.BuildManager(homeDir)
		if err != nil {
			return install.Manager{}, err
		}
		mgr.GOOS = "windows"
		mgr.PathStore = store
		return mgr, nil
	}

	app := newShellHarnessApp()
	homeDir := t.TempDir()
	shimsDir := filepath.Join(homeDir, install.ShimsDirName)
	if _, err := app.Install(context.Background(), map[string]any{
		"home_dir":        homeDir,
		"no_profile":      true,
		"intercept_tools": []any{"cargo"},
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if !strings.Contains(store.values["hkcu"], shimsDir) {
		t.Fatalf("hkcu PATH = %q, want to contain %q", store.values["hkcu"], shimsDir)
	}

	if _, err := app.Uninstall(context.Background(), map[string]any{
		"home_dir": homeDir,
	}); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if got := store.values["hkcu"]; got != `C:\Windows\System32` {
		t.Fatalf("hkcu PATH after uninstall = %q, want original backup", got)
	}
}

func TestShellHarnessOwnerConfirmRequired(t *testing.T) {
	app := newShellHarnessApp()
	homeDir := t.TempDir()

	if _, err := app.Install(context.Background(), map[string]any{
		"home_dir":      homeDir,
		"confirm_owner": false,
		"no_profile":    true,
	}); err == nil {
		t.Fatalf("Install with confirm_owner=false must fail")
	} else {
		var ie *install.Error
		if !errors.As(err, &ie) || ie.Code != install.ErrOwnerConfirmRequired {
			t.Errorf("Install error = %v, want code %s", err, install.ErrOwnerConfirmRequired)
		}
	}

	if _, err := app.Uninstall(context.Background(), map[string]any{
		"home_dir":      homeDir,
		"confirm_owner": false,
	}); err == nil {
		t.Fatalf("Uninstall with confirm_owner=false must fail")
	} else {
		var ie *install.Error
		if !errors.As(err, &ie) || ie.Code != install.ErrOwnerConfirmRequired {
			t.Errorf("Uninstall error = %v, want code %s", err, install.ErrOwnerConfirmRequired)
		}
	}
}

func TestShellHarnessCLIStatusAndHelp(t *testing.T) {
	t.Setenv("DELIVERY_GATE_HOME", t.TempDir())

	var out, errBuf bytes.Buffer
	if code := wiring.RunShellHarnessCLI(context.Background(), []string{"--help"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("--help exit code = %d, want 0 (stderr=%q)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := wiring.RunShellHarnessCLI(context.Background(), []string{"status", "--json"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("status --json exit code = %d, want 0 (stderr=%q)", code, errBuf.String())
	}
	var st install.StatusResult
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("invalid status JSON: %v (%s)", err, out.String())
	}
	if st.State != install.StateNotInstalled {
		t.Errorf("state = %q, want %q", st.State, install.StateNotInstalled)
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
