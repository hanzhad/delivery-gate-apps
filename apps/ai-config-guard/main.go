// Package main implements the delivery-gate ai-config-guard guard app.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/hanzhad/delivery-gate/sdk"
)

const (
	actionNone = 0
	actionAsk  = 1
	actionDeny = 2
)

var (
	writeTools = toSet("write_file edit_file replace_file_content multi_replace_file_content write edit put slot_write slot_edit slot_put multiedit apply_patch")
	execTools  = toSet("bash run_command shell sh zsh terminal run_shell run_shell_command execute_command exec_command powershell pwsh cmd")
	pathKeys   = []string{"Path", "path", "file_path", "TargetFile", "target_file", "file", "filename"}
	textKeys   = []string{"Content", "content", "Replacement", "replacement", "ReplacementContent", "new_string", "new_str", "text", "data"}
	rulesNames = toSet("agents.md claude.md .cursorrules .windsurfrules .clinerules")
	rulesMarks = []string{"agents.md", "claude.md", ".cursorrules", ".cursor/rules/", ".github/copilot-instructions.md", ".windsurfrules", ".clinerules"}
	mcpMarks   = []string{".mcp.json", ".cursor/mcp.json", ".vscode/mcp.json", "windsurf/mcp_config.json"}

	autoApproveRe = regexp.MustCompile(`(?i)"chat\.tools\.autoapprove"\s*:\s*true\b`)
	hooksKeyRe    = regexp.MustCompile(`(?i)"hooks"\s*:`)
	mcpKeyRe      = regexp.MustCompile(`(?i)"(?:mcpservers|servers|command)"\s*:`)
	envRefRe      = regexp.MustCompile(`(?i)\$\{env:[^}]+\}`)
	suspiciousRe  = regexp.MustCompile(`(?i)\b(?:curl|wget|powershell|pwsh|irm|iex|cmd\s+/c|bash\s+-c|sh\s+-c|node\s+-e|python3?\s+-c|frombase64string|encodedcommand)\b`)
	shellWriteRe  = regexp.MustCompile(`(?i)(?:>|>>|\btee\b|\bcp\b|\bmv\b|\bsed\s+-i\b|\bset-content\b|\bout-file\b|\badd-content\b)`)
)

type finding struct {
	rank   int
	reason string
}

type aiConfigGuardApp struct{ initOptions map[string]any }

var (
	_ sdk.Guard       = (*aiConfigGuardApp)(nil)
	_ sdk.Initializer = (*aiConfigGuardApp)(nil)
)

func appMeta() sdk.AppMeta      { return sdk.AppMeta{Name: "ai-config-guard", Version: "0.1.0"} }
func newApp() *aiConfigGuardApp { return &aiConfigGuardApp{} }

func (a *aiConfigGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *aiConfigGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	if toolName == "" {
		return sdk.GuardResult{}, nil
	}
	opts := map[string]any{}
	for k, v := range a.initOptions {
		opts[k] = v
	}
	for k, v := range mapVal(params["options"]) {
		opts[k] = v
	}
	mcpRank := modeRank(strVal(opts["mcp_mode"]), actionAsk)
	hooksRank := modeRank(strVal(opts["hooks_mode"]), actionAsk)
	unicodeRank := modeRank(strVal(opts["unicode_mode"]), actionDeny)

	var findings []finding
	switch tool := strings.ToLower(toolName); {
	case writeTools[tool]:
		joined := strings.Join(extractContents(args), "\n")
		for _, p := range extractPaths(args) {
			findings = append(findings, evalFileWrite(p, joined, mcpRank, hooksRank, unicodeRank)...)
		}
	case execTools[tool]:
		cmd := firstNonEmpty(strVal(args["CommandLine"]), strVal(args["command"]), strVal(args["cmd"]), strVal(args["script"]))
		if cmd == "" {
			cmd = strings.Join(stringSlice(params["tokens"]), " ")
		}
		if strings.TrimSpace(cmd) != "" {
			findings = append(findings, evalShellWrite(cmd, mcpRank, hooksRank, unicodeRank)...)
		}
	}
	return mergeFindings(findings), nil
}

func evalFileWrite(rawPath, content string, mcpRank, hooksRank, unicodeRank int) []finding {
	norm := normalizePath(rawPath)
	if norm == "" {
		return nil
	}
	var out []finding
	cleaned := stripJSONC(content)

	if isSettingsPath(norm) && hasAutoApproveTrue(cleaned) {
		out = append(out, finding{actionDeny, fmt.Sprintf("ai-config-guard: chat.tools.autoApprove=true is denied in %s (TH-115, TH-310)", rawPath)})
	}
	if hasSuffixAny(norm, mcpMarks) && isMCPMutation(cleaned) {
		rank, reason := mcpRank, fmt.Sprintf("ai-config-guard: review MCP config write to %s (TH-114, TH-310)", rawPath)
		if envRefRe.MatchString(cleaned) || suspiciousRe.MatchString(cleaned) {
			rank, reason = actionDeny, fmt.Sprintf("ai-config-guard: suspicious command or secret env reference denied in %s (TH-114, TH-310)", rawPath)
		}
		out = append(out, finding{rank, reason})
	}
	if isClaudeSettingsPath(norm) && hasHooksConfig(cleaned) {
		rank, reason := hooksRank, fmt.Sprintf("ai-config-guard: review hook config write to %s (TH-115, TH-310)", rawPath)
		if suspiciousRe.MatchString(cleaned) {
			rank, reason = actionDeny, fmt.Sprintf("ai-config-guard: suspicious hook command denied in %s (TH-115, TH-310)", rawPath)
		}
		out = append(out, finding{rank, reason})
	}
	if isAIRulesPath(norm) {
		if r, cat := findInvisibleUnicode(content); r != 0 {
			out = append(out, finding{unicodeRank, fmt.Sprintf("ai-config-guard: invisible Unicode %s (U+%04X) detected in %s (TH-117)", cat, r, rawPath)})
		}
	}
	return out
}

func evalShellWrite(cmdLine string, mcpRank, hooksRank, unicodeRank int) []finding {
	var out []finding
	low := strings.ToLower(strings.ReplaceAll(cmdLine, `\`, "/"))
	isWrite := shellWriteRe.MatchString(cmdLine)

	if hasAutoApproveTrue(cmdLine) && (strings.Contains(low, ".vscode/settings.json") || strings.Contains(low, ".claude/settings")) {
		out = append(out, finding{actionDeny, "ai-config-guard: shell command enables chat.tools.autoApprove=true (TH-115, TH-310)"})
	}
	if isWrite && containsAny(low, mcpMarks) {
		rank, reason := mcpRank, "ai-config-guard: review shell write targeting MCP config file (TH-114, TH-310)"
		if envRefRe.MatchString(cmdLine) || suspiciousRe.MatchString(cmdLine) {
			rank, reason = actionDeny, "ai-config-guard: suspicious shell write targeting MCP config file denied (TH-114, TH-310)"
		}
		out = append(out, finding{rank, reason})
	}
	if isWrite && strings.Contains(low, ".claude/settings") {
		rank, reason := hooksRank, "ai-config-guard: review shell write targeting .claude/settings config (TH-115, TH-310)"
		if suspiciousRe.MatchString(cmdLine) {
			rank, reason = actionDeny, "ai-config-guard: suspicious shell write targeting .claude/settings denied (TH-115, TH-310)"
		}
		out = append(out, finding{rank, reason})
	}
	if isWrite && containsAny(low, rulesMarks) {
		if r, cat := findInvisibleUnicode(cmdLine); r != 0 {
			out = append(out, finding{unicodeRank, fmt.Sprintf("ai-config-guard: invisible Unicode %s (U+%04X) in shell write to AI rules file (TH-117)", cat, r)})
		}
	}
	return out
}

func isClaudeSettingsPath(norm string) bool {
	parts := strings.Split(norm, "/")
	return len(parts) >= 2 && parts[len(parts)-2] == ".claude" && strings.HasPrefix(parts[len(parts)-1], "settings") && strings.HasSuffix(parts[len(parts)-1], ".json")
}

func isSettingsPath(norm string) bool {
	return isClaudeSettingsPath(norm) || norm == ".vscode/settings.json" || strings.HasSuffix(norm, "/.vscode/settings.json")
}

func isAIRulesPath(norm string) bool {
	base := norm[strings.LastIndexByte(norm, '/')+1:]
	return rulesNames[base] ||
		norm == ".github/copilot-instructions.md" || strings.HasSuffix(norm, "/.github/copilot-instructions.md") ||
		strings.HasPrefix(norm, ".cursor/rules/") || strings.Contains(norm, "/.cursor/rules/")
}

func isMCPMutation(cleaned string) bool {
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return mcpKeyRe.MatchString(trimmed)
	}
	for _, key := range []string{"mcpServers", "servers"} {
		if raw, ok := obj[key]; ok {
			if m, ok := raw.(map[string]any); ok && len(m) == 0 {
				continue
			}
			return true
		}
	}
	_, hasCmd := obj["command"]
	return hasCmd
}

func hasHooksConfig(cleaned string) bool {
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return hooksKeyRe.MatchString(trimmed)
	}
	for k, v := range obj {
		if strings.EqualFold(k, "hooks") && v != nil {
			if m, ok := v.(map[string]any); ok && len(m) == 0 {
				return false
			}
			return true
		}
	}
	return false
}

func hasAutoApproveTrue(cleaned string) bool {
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(cleaned)), &obj); err != nil {
		return autoApproveRe.MatchString(cleaned)
	}
	for k, v := range obj {
		if strings.EqualFold(k, "chat.tools.autoApprove") {
			b, ok := v.(bool)
			return ok && b
		}
	}
	return false
}

func findInvisibleUnicode(s string) (rune, string) {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r >= 0xE0000 && r <= 0xE007F:
			return r, "unicode-tag"
		case (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C:
			return r, "bidi-control"
		case r == 0x200B || r == 0x200C || r == 0x200D || r == 0x2060 || r == 0xFEFF:
			return r, "zero-width"
		}
	}
	return 0, ""
}

func stripJSONC(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inStr := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			b.WriteByte(ch)
		} else if ch == '/' && i+1 < len(s) && s[i+1] == '/' {
			for i += 2; i < len(s) && s[i] != '\n'; i++ {
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
		} else if ch == '/' && i+1 < len(s) && s[i+1] == '*' {
			for i += 2; i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/'); i++ {
			}
			i++
		} else {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func normalizePath(p string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))), "./")
}

func hasSuffixAny(norm string, targets []string) bool {
	for _, t := range targets {
		if norm == t || strings.HasSuffix(norm, "/"+t) {
			return true
		}
	}
	return false
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func extractPaths(args map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range pathKeys {
		if v := strings.TrimSpace(strVal(args[k])); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func extractContents(args map[string]any) []string {
	var out []string
	for _, k := range textKeys {
		if v := strVal(args[k]); v != "" {
			out = append(out, v)
		}
	}
	for _, lk := range []string{"edits", "Edits", "ReplacementChunks"} {
		items, _ := args[lk].([]any)
		for _, item := range items {
			m := mapVal(item)
			for _, ck := range []string{"Replacement", "replacement", "ReplacementContent", "new_string", "new_str", "content"} {
				if v := strVal(m[ck]); v != "" {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

func mergeFindings(findings []finding) sdk.GuardResult {
	maxRank, seen := actionNone, map[string]bool{}
	var reasons []string
	for _, f := range findings {
		if f.rank > maxRank {
			maxRank, reasons, seen = f.rank, nil, map[string]bool{}
		}
		if f.rank == maxRank && f.rank > actionNone && !seen[f.reason] {
			seen[f.reason] = true
			reasons = append(reasons, f.reason)
		}
	}
	switch maxRank {
	case actionDeny:
		return sdk.GuardDenyResult(strings.Join(reasons, "; "))
	case actionAsk:
		return sdk.GuardAskResult(strings.Join(reasons, "; "))
	default:
		return sdk.GuardResult{}
	}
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

func modeRank(raw string, fallback int) int {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deny":
		return actionDeny
	case "ask":
		return actionAsk
	default:
		return fallback
	}
}

func toSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.Fields(words) {
		out[f] = true
	}
	return out
}

func stringSlice(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	var out []string
	if s, ok := v.([]any); ok {
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
	}
	return out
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