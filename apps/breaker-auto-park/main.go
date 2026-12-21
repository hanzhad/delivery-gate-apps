// Package main implements the delivery-gate breaker-auto-park hook app.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var parkActions = map[string]any{
	"park_on_breaker": map[string]any{
		"read_only":   false,
		"mutating":    true,
		"description": "Park the active workspace when gate evaluation returns CIRCUIT_BREAKER.",
	},
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func continueResult(reason string) sdk.HookOutcome {
	return sdk.HookOutcome{
		Decision: "continue",
		Reason:   reason,
	}
}

type breakerApp struct{}

var _ sdk.Hooks = (*breakerApp)(nil)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{
		Name:    "breaker-auto-park",
		Version: "0.1.0",
		Actions: parkActions,
	}
}

func newApp() *breakerApp { return &breakerApp{} }

func (a *breakerApp) RunAction(ctx context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	action = strings.TrimSpace(action)
	if _, ok := parkActions[action]; !ok {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
	}

	event := asMap(params["event"])
	if readOnly, _ := event["read_only"].(bool); readOnly {
		return continueResult("skipped: read_only"), nil
	}

	verdict := asMap(event["verdict"])
	if strings.TrimSpace(asStr(verdict["status"])) != "CIRCUIT_BREAKER" {
		return continueResult("skipped: non-breaker verdict"), nil
	}

	workspaceID := strings.TrimSpace(asStr(event["workspace_id"]))
	if workspaceID == "" {
		return continueResult("skipped: missing workspace_id"), nil
	}

	parkReason := "CIRCUIT_BREAKER"
	if vReason := strings.TrimSpace(asStr(verdict["reason"])); vReason != "" {
		parkReason = "CIRCUIT_BREAKER: " + vReason
	}

	parkParams := map[string]any{
		"workspace_id": workspaceID,
		"reason":       parkReason,
	}
	holder := strings.TrimSpace(asStr(event["session_id"]))
	if holder == "" {
		holder = strings.TrimSpace(asStr(event["holder"]))
	}
	if holder != "" {
		parkParams["holder"] = holder
	}

	if _, err := sdk.CallHost(ctx, "host.workspace_park", parkParams); err != nil {
		return continueResult(fmt.Sprintf("warning: host.workspace_park failed: %v", err)), nil
	}
	return continueResult("parked workspace on CIRCUIT_BREAKER"), nil
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
