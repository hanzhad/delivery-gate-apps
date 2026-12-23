// Package main implements the delivery-gate destructive-cmd-guard executable guard app.
package main

import (
	"context"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

type destructiveCmdGuardApp struct {
	initOptions map[string]any
}

var (
	_ sdk.Guard       = (*destructiveCmdGuardApp)(nil)
	_ sdk.Initializer = (*destructiveCmdGuardApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "destructive-cmd-guard", Version: "1.0.0"}
}

func newApp() *destructiveCmdGuardApp {
	return &destructiveCmdGuardApp{}
}

func (a *destructiveCmdGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *destructiveCmdGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	_, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	if reason := evaluateParams(params, args); reason != "" {
		return sdk.GuardDenyResult("destructive-cmd-guard: " + reason), nil
	}
	return sdk.GuardResult{}, nil
}

func evaluateParams(params, args map[string]any) string {
	stringKeys := []string{"command", "cmd", "command_line", "CommandLine", "script"}
	for _, key := range stringKeys {
		if raw, ok := args[key]; ok {
			if reason := checkCandidate(raw, false); reason != "" {
				return reason
			}
		}
	}
	if raw, ok := args["commands"]; ok {
		if reason := checkCandidate(raw, false); reason != "" {
			return reason
		}
	}
	if raw, ok := args["argv"]; ok {
		if reason := checkCandidate(raw, true); reason != "" {
			return reason
		}
	}
	if raw, ok := params["tokens"]; ok {
		if reason := checkCandidate(raw, true); reason != "" {
			return reason
		}
	}
	if ctxMap := mapVal(params["context"]); len(ctxMap) > 0 {
		if raw, ok := ctxMap["exec_pipeline"]; ok {
			if reason := checkCandidate(raw, false); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func checkCandidate(raw any, isArgv bool) string {
	switch v := raw.(type) {
	case string:
		return detectCatastrophicCommand(v, 0)
	case []string:
		if isArgv {
			return detectCatastrophicTokens(v, 0)
		}
		for _, item := range v {
			if reason := detectCatastrophicCommand(item, 0); reason != "" {
				return reason
			}
		}
	case []any:
		toks := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				toks = append(toks, s)
			}
		}
		if isArgv {
			return detectCatastrophicTokens(toks, 0)
		}
		for _, item := range toks {
			if reason := detectCatastrophicCommand(item, 0); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func unwrapMCPTool(toolName string, args map[string]any) (string, map[string]any) {
	if !strings.EqualFold(toolName, "call_mcp_tool") {
		return toolName, args
	}
	inner := firstNonEmpty(strVal(args["ToolName"]), strVal(args["tool_name"]), strVal(args["name"]))
	if inner == "" {
		return toolName, args
	}
	if innerArgs := mapVal(args["Arguments"]); len(innerArgs) > 0 {
		return strings.TrimSpace(inner), innerArgs
	}
	return strings.TrimSpace(inner), mapVal(args["arguments"])
}

func mapVal(v any) map[string]any { m, _ := v.(map[string]any); return m }
func strVal(v any) string         { s, _ := v.(string); return s }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
