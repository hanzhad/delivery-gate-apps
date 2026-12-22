// Package main implements the delivery-gate host-node-guard executable guard app.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var defaultBinaries = []string{"node", "npm", "npx", "yarn", "pnpm", "bun", "deno"}
var defaultExemptTools = []string{"exec", "slot_exec"}

var hostExecTools = map[string]bool{
	"bash":              true,
	"run_command":       true,
	"shell":             true,
	"sh":                true,
	"zsh":               true,
	"terminal":          true,
	"run_shell":         true,
	"run_shell_command": true,
	"execute_command":   true,
	"exec_command":      true,
	"powershell":        true,
	"pwsh":              true,
	"cmd":               true,
}

type hostNodeGuardApp struct {
	initOptions map[string]any
}

var (
	_ sdk.Guard       = (*hostNodeGuardApp)(nil)
	_ sdk.Initializer = (*hostNodeGuardApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{
		Name:    "host-node-guard",
		Version: "0.1.0",
	}
}

func newApp() *hostNodeGuardApp {
	return &hostNodeGuardApp{}
}

func (a *hostNodeGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *hostNodeGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName := strings.TrimSpace(strVal(params["tool_name"]))
	args := mapVal(params["args"])
	opts := mergeOptions(a.initOptions, mapVal(params["options"]))

	toolName, args = unwrapMCPTool(toolName, args)
	if toolName == "" {
		return sdk.GuardResult{}, nil
	}

	exempt := toLowerSet(stringListOption(opts, "exempt_tools", defaultExemptTools))
	toolLower := strings.ToLower(toolName)
	if strings.HasPrefix(toolLower, "mcp_") || exempt[toolLower] {
		return sdk.GuardResult{}, nil
	}
	if !hostExecTools[toolLower] {
		return sdk.GuardResult{}, nil
	}

	mode := "ask"
	if strings.EqualFold(strings.TrimSpace(strVal(opts["mode"])), "deny") {
		mode = "deny"
	}

	binaries := normalizedBinarySet(stringListOption(opts, "binaries", defaultBinaries))
	if len(binaries) == 0 {
		return sdk.GuardResult{}, nil
	}

	segments := extractSegments(args, stringSlice(params["tokens"]))
	for _, seg := range segments {
		cmdToken := unwrapCommandToken(seg)
		if cmdToken == "" {
			continue
		}
		bin := normalizeBinaryName(cmdToken)
		if binaries[bin] {
			if mode == "deny" {
				return sdk.GuardDenyResult(fmt.Sprintf("host-node-guard: %q is blocked on the host; run JavaScript runtimes inside an isolated container slot", bin)), nil
			}
			return sdk.GuardAskResult(fmt.Sprintf("host-node-guard: confirm host execution of %q or run inside an isolated container slot", bin)), nil
		}
	}

	return sdk.GuardResult{}, nil
}

func unwrapMCPTool(toolName string, args map[string]any) (string, map[string]any) {
	if !strings.EqualFold(toolName, "call_mcp_tool") {
		return toolName, args
	}
	inner := firstNonEmpty(strVal(args["ToolName"]), strVal(args["tool_name"]), strVal(args["name"]))
	if inner == "" {
		return toolName, args
	}
	innerArgs := mapVal(args["Arguments"])
	if len(innerArgs) == 0 {
		innerArgs = mapVal(args["arguments"])
	}
	return strings.TrimSpace(inner), innerArgs
}

func extractSegments(args map[string]any, tokens []string) [][]string {
	cmdLine := firstNonEmpty(
		strVal(args["CommandLine"]),
		strVal(args["command"]),
		strVal(args["cmd"]),
		strVal(args["script"]),
	)
	if strings.TrimSpace(cmdLine) != "" {
		return splitShellSegments(cmdLine)
	}
	if len(tokens) > 0 {
		return [][]string{tokens}
	}
	return nil
}

func splitShellSegments(cmdLine string) [][]string {
	var segments [][]string
	var curSeg []string
	var curTok strings.Builder
	hasTok := false

	flushTok := func() {
		if hasTok {
			curSeg = append(curSeg, curTok.String())
			curTok.Reset()
			hasTok = false
		}
	}
	flushSeg := func() {
		flushTok()
		if len(curSeg) > 0 {
			segments = append(segments, curSeg)
			curSeg = nil
		}
	}

	inSingle := false
	inDouble := false
	n := len(cmdLine)
	for i := 0; i < n; i++ {
		ch := cmdLine[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < n && cmdLine[i+1] == '"' {
				curTok.WriteByte('"')
				i++
			} else if ch == '"' {
				inDouble = false
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
			continue
		}

		switch ch {
		case '\'':
			inSingle = true
			hasTok = true
		case '"':
			inDouble = true
			hasTok = true
		case '\\':
			if i+1 < n && (cmdLine[i+1] == ' ' || cmdLine[i+1] == '"' || cmdLine[i+1] == '\'') {
				curTok.WriteByte(cmdLine[i+1])
				i++
			} else {
				curTok.WriteByte(ch)
			}
			hasTok = true
		case ' ', '\t', '\r':
			flushTok()
		case ';', '\n':
			flushSeg()
		case '&':
			if i+1 < n && cmdLine[i+1] == '&' {
				i++
			}
			flushSeg()
		case '|':
			if i+1 < n && cmdLine[i+1] == '|' {
				i++
			}
			flushSeg()
		default:
			curTok.WriteByte(ch)
			hasTok = true
		}
	}
	flushSeg()
	return segments
}

func unwrapCommandToken(seg []string) string {
	i := 0
	for i < len(seg) {
		tok := strings.TrimSpace(seg[i])
		if tok == "" {
			i++
			continue
		}
		if isEnvAssignment(tok) {
			i++
			continue
		}
		base := normalizeBinaryName(tok)
		if base == "env" {
			i++
			for i < len(seg) {
				arg := strings.TrimSpace(seg[i])
				if arg == "" {
					i++
					continue
				}
				if arg == "--" {
					i++
					break
				}
				if arg == "-u" || arg == "-C" || arg == "-S" {
					i += 2
					continue
				}
				if strings.HasPrefix(arg, "-") || isEnvAssignment(arg) {
					i++
					continue
				}
				break
			}
			continue
		}
		if base == "command" || base == "nohup" || base == "time" {
			i++
			for i < len(seg) && strings.HasPrefix(strings.TrimSpace(seg[i]), "-") {
				if strings.TrimSpace(seg[i]) == "--" {
					i++
					break
				}
				i++
			}
			continue
		}
		return tok
	}
	return ""
}

func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	name := tok[:eq]
	for idx := 0; idx < len(name); idx++ {
		c := name[idx]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if idx == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func normalizeBinaryName(token string) string {
	t := strings.TrimSpace(token)
	t = strings.Trim(t, `"'`)
	if idx := strings.LastIndexAny(t, `/\`); idx >= 0 {
		t = t[idx+1:]
	}
	t = strings.ToLower(t)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		if strings.HasSuffix(t, ext) {
			t = strings.TrimSuffix(t, ext)
			break
		}
	}
	return t
}

func normalizedBinarySet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		norm := normalizeBinaryName(item)
		if norm != "" {
			out[norm] = true
		}
	}
	return out
}

func toLowerSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		s := strings.ToLower(strings.TrimSpace(item))
		if s != "" {
			out[s] = true
		}
	}
	return out
}

func mergeOptions(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func stringListOption(opts map[string]any, key string, fallback []string) []string {
	raw, ok := opts[key]
	if !ok || raw == nil {
		return fallback
	}
	return stringSlice(raw)
}

func stringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func mapVal(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func main() {
	os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
