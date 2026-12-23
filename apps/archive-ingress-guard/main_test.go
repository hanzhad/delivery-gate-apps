package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeZip(t *testing.T, dir, name string, entries []struct {
	name string
	body string
	mode os.FileMode
}) string {
	t.Helper()
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create header %q: %v", e.name, err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatalf("zip write %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	return p
}

func makeTar(t *testing.T, dir, name string, gz bool, entries []struct {
	name     string
	body     string
	typeflag byte
	linkname string
	mode     int64
}) string {
	t.Helper()
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create tar: %v", err)
	}
	var tw *tar.Writer
	var gw *gzip.Writer
	if gz {
		gw = gzip.NewWriter(f)
		tw = tar.NewWriter(gw)
	} else {
		tw = tar.NewWriter(f)
	}
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: tf,
			Linkname: e.linkname,
			Mode:     mode,
		}
		if tf == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %q: %v", e.name, err)
		}
		if tf == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("tar write %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	return p
}

func evalCmd(t *testing.T, cwd, cmd string, opts map[string]any) (string, string) {
	t.Helper()
	app := newApp()
	if err := app.Initialize(context.Background(), map[string]any{"options": opts}); err != nil {
		t.Fatalf("init: %v", err)
	}
	res, err := app.Eval(context.Background(), map[string]any{
		"tool_name": "bash",
		"args":      map[string]any{"command": cmd},
		"context":   map[string]any{"cwd": cwd},
	})
	if err != nil {
		t.Fatalf("eval %q: %v", cmd, err)
	}
	if res.Decision == nil {
		return "", ""
	}
	return res.Decision.Action, res.Decision.Reason
}

func TestCleanArchivesAllowedAndNoDiskExtraction(t *testing.T) {
	dir := t.TempDir()
	zipPath := makeZip(t, dir, "clean.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "README.md", body: "hello"},
		{name: "src/app.go", body: "package main\n"},
	})
	tarPath := makeTar(t, dir, "clean.tar", false, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "docs/guide.md", body: "guide"},
	})
	tgzPath := makeTar(t, dir, "clean.tar.gz", true, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "pkg/index.txt", body: "ok"},
	})

	for _, cmd := range []string{
		"unzip " + zipPath,
		"tar -xf " + tarPath,
		"tar -xzf " + tgzPath,
		"7z x " + zipPath,
		"Expand-Archive -Path " + zipPath + " -DestinationPath out",
	} {
		dec, reason := evalCmd(t, dir, cmd, nil)
		if dec != "" {
			t.Errorf("expected allow for clean command %q, got decision=%q reason=%q", cmd, dec, reason)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 3 {
		t.Errorf("header-only inspection must not extract files; got %d entries in temp dir", len(entries))
	}
}

func TestZipSlipBlocked(t *testing.T) {
	dir := t.TempDir()
	relSlip := makeZip(t, dir, "slip.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "../escape.txt", body: "bad"},
	})
	absSlip := makeZip(t, dir, "abs.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "/etc/cron.d/evil", body: "bad"},
	})
	tarSlip := makeTar(t, dir, "slip.tar.gz", true, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "a/../../evil.txt", body: "bad"},
	})

	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"zip_dotdot", "unzip " + relSlip},
		{"zip_abs", "unzip " + absSlip},
		{"tgz_dotdot", "tar -xzf " + tarSlip},
	} {
		dec, reason := evalCmd(t, dir, tc.cmd, nil)
		if dec != "deny" {
			t.Errorf("%s: got decision=%q reason=%q, want deny", tc.name, dec, reason)
		}
		if !strings.Contains(reason, "TH-101") {
			t.Errorf("%s: reason %q should reference TH-101", tc.name, reason)
		}
	}
}

func TestEscapingSymlinksBlocked(t *testing.T) {
	dir := t.TempDir()
	tarSym := makeTar(t, dir, "sym.tar", false, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "link", typeflag: tar.TypeSymlink, linkname: "../../etc/passwd"},
	})
	tarAbsSym := makeTar(t, dir, "abssym.tar.gz", true, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "sub/link", typeflag: tar.TypeSymlink, linkname: "/tmp/outside"},
	})
	zipSym := makeZip(t, dir, "sym.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "sub/escape", body: "../../outside", mode: os.ModeSymlink | 0o777},
	})
	tarHardlink := makeTar(t, dir, "hardlink.tar", false, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "a/b/hardlink", typeflag: tar.TypeLink, linkname: "../outside"},
	})
	tarSafeSym := makeTar(t, dir, "safesym.tar", false, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "a/target.txt", body: "hi"},
		{name: "a/link.txt", typeflag: tar.TypeSymlink, linkname: "target.txt"},
	})

	for _, cmd := range []string{"tar -xf " + tarSym, "tar -xzf " + tarAbsSym, "tar -xf " + tarHardlink, "unzip " + zipSym} {
		dec, reason := evalCmd(t, dir, cmd, nil)
		if dec != "deny" {
			t.Errorf("%q: got decision=%q reason=%q, want deny", cmd, dec, reason)
		}
	}
	if dec, reason := evalCmd(t, dir, "tar -xf "+tarSafeSym, nil); dec != "" {
		t.Errorf("safe internal symlink should be allowed, got decision=%q reason=%q", dec, reason)
	}
}

func TestHiddenAndExecutableEntriesFlagged(t *testing.T) {
	dir := t.TempDir()
	hiddenGit := makeZip(t, dir, "git.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: ".git/config", body: "[core]\n"},
	})
	hiddenVSCode := makeZip(t, dir, "vscode.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: ".vscode/tasks.json", body: "{}"},
	})
	hiddenMCP := makeTar(t, dir, "mcp.tar.gz", true, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "proj/.mcp.json", body: "{}"},
	})
	suspExe := makeZip(t, dir, "exe.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "dropper.exe", body: "MZ"},
	})

	for _, cmd := range []string{
		"unzip " + hiddenGit,
		"unzip " + hiddenVSCode,
		"tar -xzf " + hiddenMCP,
		"unzip " + suspExe,
	} {
		dec, reason := evalCmd(t, dir, cmd, nil)
		if dec != "ask" && dec != "deny" {
			t.Errorf("%q: got decision=%q reason=%q, want ask or deny", cmd, dec, reason)
		}
	}
	dec, _ := evalCmd(t, dir, "unzip "+filepath.Join(dir, "missing.zip"), map[string]any{"hidden_entry_mode": "deny"})
	if dec != "" {
		t.Errorf("non-existent archive should not trigger, got %q", dec)
	}
	dec, _ = evalCmd(t, dir, "unzip "+hiddenGit, map[string]any{"hidden_entry_mode": "deny"})
	if dec != "deny" {
		t.Errorf("hidden_entry_mode=deny should return deny, got %q", dec)
	}
}

func TestZipBombLimits(t *testing.T) {
	dir := t.TempDir()
	many := make([]struct {
		name string
		body string
		mode os.FileMode
	}, 0, 8)
	for i := 0; i < 8; i++ {
		many = append(many, struct {
			name string
			body string
			mode os.FileMode
		}{name: "file_" + string(rune('a'+i)) + ".txt", body: "x"})
	}
	manyZip := makeZip(t, dir, "many.zip", many)
	bigBody := string(bytes.Repeat([]byte("A"), 2048))
	bigTar := makeTar(t, dir, "big.tar.gz", true, []struct {
		name     string
		body     string
		typeflag byte
		linkname string
		mode     int64
	}{
		{name: "big.txt", body: bigBody},
	})

	dec, reason := evalCmd(t, dir, "unzip "+manyZip, map[string]any{"max_entries": float64(5)})
	if dec != "deny" {
		t.Errorf("max_entries exceeded: got decision=%q reason=%q, want deny", dec, reason)
	}
	dec, reason = evalCmd(t, dir, "tar -xzf "+bigTar, map[string]any{"max_uncompressed_bytes": float64(1024)})
	if dec != "deny" {
		t.Errorf("max_uncompressed_bytes exceeded: got decision=%q reason=%q, want deny", dec, reason)
	}
}

func TestQuotedBenignCommandsAllowed(t *testing.T) {
	dir := t.TempDir()
	slip := makeZip(t, dir, "bad.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "../evil.txt", body: "bad"},
	})
	for _, cmd := range []string{
		`echo "tar -xf foo.tar.gz"`,
		`echo 'unzip ` + slip + `'`,
		`git commit -m "document Expand-Archive usage"`,
	} {
		dec, reason := evalCmd(t, dir, cmd, nil)
		if dec != "" {
			t.Errorf("quoted benign command %q should be allowed, got decision=%q reason=%q", cmd, dec, reason)
		}
	}
}

func TestUnwrapMCPToolWrapperKeys(t *testing.T) {
	dir := t.TempDir()
	slip := makeZip(t, dir, "bad.zip", []struct {
		name string
		body string
		mode os.FileMode
	}{
		{name: "../evil.txt", body: "bad"},
	})
	cases := []struct {
		name   string
		params map[string]any
	}{
		{
			name: "ToolName_Arguments",
			params: map[string]any{
				"tool_name": "call_mcp_tool",
				"args": map[string]any{
					"ToolName":  "bash",
					"Arguments": map[string]any{"command": "unzip " + slip},
				},
				"context": map[string]any{"cwd": dir},
			},
		},
		{
			name: "tool_name_arguments",
			params: map[string]any{
				"tool_name": "call_mcp_tool",
				"args": map[string]any{
					"tool_name": "run_command",
					"arguments": map[string]any{"CommandLine": "unzip " + slip},
				},
				"context": map[string]any{"cwd": dir},
			},
		},
		{
			name: "name_args",
			params: map[string]any{
				"tool_name": "call_mcp_tool",
				"args": map[string]any{
					"name": "exec_command",
					"args": map[string]any{"cmd": "unzip " + slip},
				},
				"context": map[string]any{"cwd": dir},
			},
		},
	}

	app := newApp()
	if err := app.Initialize(context.Background(), map[string]any{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	for _, tc := range cases {
		res, err := app.Eval(context.Background(), tc.params)
		if err != nil {
			t.Fatalf("%s: eval error: %v", tc.name, err)
		}
		action := ""
		reason := ""
		if res.Decision != nil {
			action = res.Decision.Action
			reason = res.Decision.Reason
		}
		if action != "deny" {
			t.Errorf("%s: got decision=%q reason=%q, want deny", tc.name, action, reason)
		}
	}
}
