// Package main implements the delivery-gate breaker-auto-park hook app.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

var parkActions = map[string]map[string]any{
	"park_on_breaker": {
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

func continueResult(reason string) map[string]any {
	return map[string]any{
		"decision": "continue",
		"reason":   reason,
		"verdict":  nil,
	}
}

func newApp() *sdk.App {
	app := sdk.NewApp(sdk.AppMeta{
		Name:     "breaker-auto-park",
		Version:  "0.1.0",
		Provides: []string{"hooks"},
		Actions:  parkActions,
	})

	app.Register("action.describe", func(_ map[string]any) (any, error) {
		return map[string]any{"actions": parkActions}, nil
	})

	app.Register("action.run", func(params map[string]any) (any, error) {
		action := strings.TrimSpace(asStr(params["action"]))
		if _, ok := parkActions[action]; !ok {
			return nil, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", action), nil)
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

		if _, err := app.CallHost("host.workspace_park", parkParams); err != nil {
			return continueResult(fmt.Sprintf("warning: host.workspace_park failed: %v", err)), nil
		}
		return continueResult("parked workspace on CIRCUIT_BREAKER"), nil
	})

	return app
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), os.Args[1:], os.Stdin, os.Stdout))
}
