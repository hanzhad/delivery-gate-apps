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
	ctxAmb, _ := ctxMap["parse_ambiguous"].(bool)
	parseStatus := strings.ToLower(strings.TrimSpace(strVal(ctxMap["parse_status"])))
	if parseStatus != "" && parseStatus != "ok" {
		ctxAmb = true
	}
	if parseStatus == "ok" {
		if ctxSegs := parseContextSegments(ctxMap["command_segments"]); len(ctxSegs) > 0 {
			if r := evalContextSegments(ctxSegs, cfg, ctxAmb, 0); r != "" {
				return ask(r), nil
			}
			return sdk.GuardResult{}, nil
		}
	}
	_, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	for _, key := range []string{"command", "cmd", "command_line", "CommandLine", "script", "commands"} {
		if r := evalAny(args[key], false, cfg, ctxAmb); r != "" {
			return ask(r), nil
		}
	}
	for _, raw := range []any{args["argv"], params["tokens"]} {
		if r := evalAny(raw, true, cfg, ctxAmb); r != "" {
			return ask(r), nil
		}
	}
	if r := evalAny(ctxMap["exec_pipeline"], false, cfg, ctxAmb); r != "" {
		return ask(r), nil
	}
	return sdk.GuardResult{}, nil
}

func evalAny(raw any, isArgv bool, cfg guardConfig, ctxAmb bool) string {
	switch v := raw.(type) {
	case string:
		return evalCommandWithContext(v, cfg, ctxAmb, 0)
	case []string:
		if isArgv {
			if ctxAmb && hasNormalizedHostToolRef(strings.Join(v, " ")) {
				return "ambiguous command parse context with host tool requires confirmation"
			}
			return evalSegment(v, true, cmdInfo{}, cfg, ctxAmb, 0)
		}
		for _, s := range v {
			if r := evalCommandWithContext(s, cfg, ctxAmb, 0); r != "" {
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
		return evalAny(toks, isArgv, cfg, ctxAmb)
	}
	return ""
}

func parseContextSegments(raw any) []parsedSegment {
	var items []map[string]any
	switch v := raw.(type) {
	case []map[string]any:
		items = v
	case []any:
		items = make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				items = append(items, m)
			}
		}
	default:
		return nil
	}
	segs := make([]parsedSegment, 0, len(items))
	for _, m := range items {
		seg := parsedSegment{
			tokens:        toStringSlice(m["tokens"]),
			rawTokens:     toStringSlice(m["raw_tokens"]),
			wrapperPrefix: toStringSlice(m["wrapper_prefix"]),
			joinerAfter:   strings.TrimSpace(strVal(m["joiner_after"])),
		}
		seg.hasRedirect, _ = m["has_redirect"].(bool)
		seg.hasSubexpr, _ = m["has_subexpr"].(bool)
		seg.hasBacktick, _ = m["has_backtick"].(bool)
		seg.parseAmbig, _ = m["parse_ambiguous"].(bool)
		if len(seg.tokens) == 0 && len(seg.wrapperPrefix) == 0 {
			continue
		}
		segs = append(segs, seg)
	}
	return segs
}

func toStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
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