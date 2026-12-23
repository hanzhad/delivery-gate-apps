// Package main implements the delivery-gate host-tools-guard executable guard app.
package main

import (
	"context"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

type hostToolsGuardApp struct{ initOptions map[string]any }

var (
	_ sdk.Guard       = (*hostToolsGuardApp)(nil)
	_ sdk.Initializer = (*hostToolsGuardApp)(nil)
)

func appMeta() sdk.AppMeta       { return sdk.AppMeta{Name: "host-tools-guard", Version: "1.0.0"} }
func newApp() *hostToolsGuardApp { return &hostToolsGuardApp{} }

func (a *hostToolsGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *hostToolsGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	opts := a.initOptions
	if raw, ok := params["options"].(map[string]any); ok {
		opts = raw
	}
	cfg, errMsg := parseOptions(opts)
	if errMsg != "" {
		return ask(errMsg), nil
	}
	ctxMap := mapVal(params["context"])
	if amb, ok := ctxMap["parse_ambiguous"].(bool); ok && amb {
		return ask("ambiguous command parse context requires confirmation"), nil
	}
	_, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	for _, key := range []string{"command", "cmd", "command_line", "CommandLine", "script", "commands"} {
		if r := evalAny(args[key], false, cfg); r != "" {
			return ask(r), nil
		}
	}
	for _, raw := range []any{args["argv"], params["tokens"]} {
		if r := evalAny(raw, true, cfg); r != "" {
			return ask(r), nil
		}
	}
	if r := evalAny(ctxMap["exec_pipeline"], false, cfg); r != "" {
		return ask(r), nil
	}
	return sdk.GuardResult{}, nil
}

func evalAny(raw any, isArgv bool, cfg guardConfig) string {
	switch v := raw.(type) {
	case string:
		return evalCommand(v, cfg, 0)
	case []string:
		if isArgv {
			return evalSegment(v, true, cmdInfo{}, cfg, 0)
		}
		for _, s := range v {
			if r := evalCommand(s, cfg, 0); r != "" {
				return r
			}
		}
	case []any:
		toks := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				toks = append(toks, s)
			} else if item != nil {
				return "non-string command argument requires confirmation"
			}
		}
		return evalAny(toks, isArgv, cfg)
	}
	return ""
}

func ask(reason string) sdk.GuardResult { return sdk.GuardAskResult("host-tools-guard: " + reason) }
func mapVal(v any) map[string]any       { m, _ := v.(map[string]any); return m }
func strVal(v any) string               { s, _ := v.(string); return s }
func unwrapMCPTool(tool string, args map[string]any) (string, map[string]any) {
	if !strings.EqualFold(tool, "call_mcp_tool") {
		return tool, args
	}
	for _, k := range []string{"ToolName", "tool_name", "name"} {
		if inner := strings.TrimSpace(strVal(args[k])); inner != "" {
			if ia := mapVal(args["Arguments"]); len(ia) > 0 {
				return inner, ia
			}
			return inner, mapVal(args["arguments"])
		}
	}
	return tool, args
}
func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
