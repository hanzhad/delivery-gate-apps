package dispatch

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestExecNativeNilEnvHelper(t *testing.T) {
	if os.Getenv("DG_TEST_ENV_HELPER") != "1" {
		return
	}
	_, hasBypass := os.LookupEnv(EnvBypass)
	fmt.Printf("DG_SENTINEL=%s\n", os.Getenv("DG_SENTINEL"))
	fmt.Printf("HAS_BYPASS=%t\n", hasBypass)
	os.Exit(0)
}

func TestExecNativeNilEnvInheritsParentWithoutBypass(t *testing.T) {
	t.Setenv("DG_TEST_ENV_HELPER", "1")
	t.Setenv("DG_SENTINEL", "1")
	t.Setenv(EnvBypass, "1")

	var stdout, stderr bytes.Buffer
	code := ExecNative(ExecOptions{
		Binary: os.Args[0],
		Argv:   []string{"-test.run=^TestExecNativeNilEnvHelper$"},
		Env:    nil,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if code != 0 {
		t.Fatalf("ExecNative() exit = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "DG_SENTINEL=1") {
		t.Fatalf("child stdout missing DG_SENTINEL=1: %q", out)
	}
	if !strings.Contains(out, "HAS_BYPASS=false") {
		t.Fatalf("child should not inherit %s: %q", EnvBypass, out)
	}
}
