package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/hanzhad/delivery-gate/sdk"
)

func TestShellHarnessStubLifecycle(t *testing.T) {
	app := &shellHarnessApp{}
	if err := app.Initialize(context.Background(), nil); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	input := strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"shutdown","params":{}}` + "\n",
	)
	var out bytes.Buffer
	code := sdk.RunCLI(app, appMeta(), nil, input, &out)
	if code != 0 {
		t.Fatalf("RunCLI exit code = %d, want 0; output: %s", code, out.String())
	}
}
