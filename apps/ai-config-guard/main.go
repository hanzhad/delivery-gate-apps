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
	writeTools = toSet(
		"write_file edit_file replace_file_content multi_replace_file_content " +
			"write edit put slot_write slot_edit slot_put multiedit apply_patch",
	)
	execTools = toSet(
		"bash run_command shell sh zsh terminal run_shell run_shell_command " +
			"execute_command exec_command powershell pwsh cmd",
	)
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

type aiConfigGuardApp struct {
	initOptions map[string]any
}

var (
	_ sdk.Guard       = (*aiConfigGuardApp)(nil)
	_ sdk.Initializer = (*aiConfigGuardApp)(nil)
)

func appMeta() sdk.AppMeta       { return sdk.AppMeta{Name: "ai-config-guard", Version: "0.1.0"} }
func newApp() *aiConfigGuardApp  { return &aiConfigGuardApp{} }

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
	opts := mergeOptions(a.initOptions, mapVal(params["options"]))
	mcpRank := modeRank(strVal(opts["mcp_mode"]), actionAsk)
	hooksRank := modeRank(strVal(opts["hooks_mode"]), actionAsk)
	unicodeRank := modeRank(strVal(opts["unicode_mode"]), actionDeny)

	toolLower := strings.ToLower(toolName)
	var findings []finding
	switch {
	case writeTools[toolLower]:
		paths := extractPaths(args)
		contents := extractContents(args)
		joined := strings.Join(contents, "\n")
		for _, p := range paths {
			findings = append(findings, evalFileWrite(p, joined, mcpRank, hooksRank, unicodeRank)...)
		}
	case execTools[toolLower]:
		cmdLine := firstNonEmpty(strVal(args["CommandLine"]), strVal(args["command"]), strVal(args["cmd"]), strVal(args["script"]))
		if cmdLine == "" {
			if toks := stringSlice(params["tokens"]); len(toks) > 0 {
				cmdLine = strings.Join(toks, " ")
			}
		}
		if strings.TrimSpace(cmdLine) != "" {
			findings = append(findings, evalShellWrite(cmdLine, mcpRank, hooksRank, unicodeRank)...)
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
	cleanedJSON := stripJSONC(content)

	if isSettingsPath(norm) && hasAutoApproveTrue(cleanedJSON) {
		out = append(out, finding{
			rank:   actionDeny,
			reason: fmt.Sprintf("ai-config-guard: chat.tools.autoApprove=true is denied in %s (TH-115, TH-310)", rawPath),
		})
	}
	if isMCPConfigPath(norm) && isMCPMutation(cleanedJSON) {
		rank := mcpRank
		reason := fmt.Sprintf("ai-config-guard: review MCP config write to %s (TH-114, TH-310)", rawPath)
		if hasSuspiciousMCPContent(cleanedJSON) {
			rank = actionDeny
			reason = fmt.Sprintf("ai-config-guard: suspicious command or secret env reference denied in %s (TH-114, TH-310)", rawPath)
		}
		out = append(out, finding{rank: rank, reason: reason})
	}
	if isClaudeSettingsPath(norm) && hasHooksConfig(cleanedJSON) {
		rank := hooksRank
		reason := fmt.Sprintf("ai-config-guard: review hook config write to %s (TH-115, TH-310)", rawPath)
		if suspiciousRe.MatchString(cleanedJSON) {
			rank = actionDeny
			reason = fmt.Sprintf("ai-config-guard: suspicious hook command denied in %s (TH-115, TH-310)", rawPath)
		}
		out = append(out, finding{rank: rank, reason: reason})
	}
	if isAIRulesPath(norm) {
		if r, cat := findInvisibleUnicode(content); r != 0 {
			out = append(out, finding{
				rank:   unicodeRank,
				reason: fmt.Sprintf("ai-config-guard: invisible Unicode %s (U+%04X) detected in %s (TH-117)", cat, r, rawPath),
			})
		}
	}
	return out
}

func evalShellWrite(cmdLine string, mcpRank, hooksRank, unicodeRank int) []finding {
	var out []finding
	low := strings.ToLower(strings.ReplaceAll(cmdLine, `\`, "/"))
	isWrite := shellWriteRe.MatchString(cmdLine)

	if hasAutoApproveTrue(cmdLine) && (strings.Contains(low, ".vscode/settings.json") || strings.Contains(low, ".claude/settings")) {
		out = append(out, finding{
			rank:   actionDeny,
			reason: "ai-config-guard: shell command enables chat.tools.autoApprove=true (TH-115, TH-310)",
		})
	}
	if isWrite && mentionsMCPConfig(low) {
		rank := mcpRank
		reason := "ai-config-guard: review shell write targeting MCP config file (TH-114, TH-310)"
		if envRefRe.MatchString(cmdLine) || suspiciousRe.MatchString(cmdLine) {
			rank = actionDeny
			reason = "ai-config-guard: suspicious shell write targeting MCP config file denied (TH-114, TH-310)"
		}
		out = append(out, finding{rank: rank, reason: reason})
	}
	if isWrite && mentionsClaudeSettings(low) {
		rank := hooksRank
		reason := "ai-config-guard: review shell write targeting .claude/settings config (TH-115, TH-310)"
		if suspiciousRe.MatchString(cmdLine) {
			rank = actionDeny
			reason = "ai-config-guard: suspicious shell write targeting .claude/settings denied (TH-115, TH-310)"
		}
		out = append(out, finding{rank: rank, reason: reason})
	}
	if isWrite && mentionsAIRules(low) {
		if r, cat := findInvisibleUnicode(cmdLine); r != 0 {
			out = append(out, finding{
				rank:   unicodeRank,
				reason: fmt.Sprintf("ai-config-guard: invisible Unicode %s (U+%04X) in shell write to AI rules file (TH-117)", cat, r),
			})
		}
	}
	return out
}

func isMCPConfigPath(norm string) bool {
	return norm == ".mcp.json" ||
		strings.HasSuffix(norm, "/.mcp.json") ||
		strings.HasSuffix(norm, "/.cursor/mcp.json") ||
		norm == ".cursor/mcp.json" ||
		strings.HasSuffix(norm, "/.vscode/mcp.json") ||
		norm == ".vscode/mcp.json" ||
		strings.HasSuffix(norm, "/windsurf/mcp_config.json") ||
		norm == "windsurf/mcp_config.json"
}

func isClaudeSettingsPath(norm string) bool {
	parts := strings.Split(norm, "/")
	if len(parts) < 2 {
		return false
	}
	dir := parts[len(parts)-2]
	base := parts[len(parts)-1]
	return dir == ".claude" && strings.HasPrefix(base, "settings") && strings.HasSuffix(base, ".json")
}

func isSettingsPath(norm string) bool {
	return isClaudeSettingsPath(norm) ||
		norm == ".vscode/settings.json" ||
		strings.HasSuffix(norm, "/.vscode/settings.json")
}

func isAIRulesPath(norm string) bool {
	base := norm
	if idx := strings.LastIndexByte(norm, '/'); idx >= 0 {
		base = norm[idx+1:]
	}
	switch base {
	case "agents.md", "claude.md", ".cursorrules", ".windsurfrules", ".clinerules":
		return true
	}
	return norm == ".github/copilot-instructions.md" ||
		strings.HasSuffix(norm, "/.github/copilot-instructions.md") ||
		strings.HasPrefix(norm, ".cursor/rules/") ||
		strings.Contains(norm, "/.cursor/rules/")
}

func mentionsMCPConfig(low string) bool {
	return strings.Contains(low, ".mcp.json") ||
		strings.Contains(low, ".cursor/mcp.json") ||
		strings.Contains(low, ".vscode/mcp.json") ||
		strings.Contains(low, "windsurf/mcp_config.json")
}

func mentionsClaudeSettings(low string) bool {
	return strings.Contains(low, ".claude/settings")
}

func mentionsAIRules(low string) bool {
	for _, marker := range []string{"agents.md", "claude.md", ".cursorrules", ".cursor/rules/", ".github/copilot-instructions.md", ".windsurfrules", ".clinerules"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func isMCPMutation(cleaned string) bool {
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
		for _, key := range []string{"mcpServers", "servers"} {
			if raw, ok := obj[key]; ok {
				if m, ok := raw.(map[string]any); ok && len(m) == 0 {
					continue
				}
				return true
			}
		}
		if _, ok := obj["command"]; ok {
			return true
		}
		return false
	}
	return mcpKeyRe.MatchString(trimmed)
}

func hasSuspiciousMCPContent(cleaned string) bool {
	return envRefRe.MatchString(cleaned) || suspiciousRe.MatchString(cleaned)
}

func hasHooksConfig(cleaned string) bool {
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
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
	return hooksKeyRe.MatchString(trimmed)
}

func hasAutoApproveTrue(cleaned string) bool {
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(cleaned)), &obj); err == nil {
		for k, v := range obj {
			if strings.EqualFold(k, "chat.tools.autoApprove") {
				b, ok := v.(bool)
				return ok && b
			}
		}
		return false
	}
	return autoApproveRe.MatchString(cleaned)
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
			continue
		}
		if ch == '/' && i+1 < len(s) && s[i+1] == '/' {
			for i += 2; i < len(s) && s[i] != '\n'; i++ {
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
			continue
		}
		if ch == '/' && i+1 < len(s) && s[i+1] == '*' {
			for i += 2; i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/'); i++ {
			}
			i++
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func normalizePath(p string) string {
	s := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(p, `\`, "/")))
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	return s
}

func extractPaths(args map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range []string{"Path", "path", "file_path", "TargetFile", "target_file", "file", "filename"} {
		if v := strings.TrimSpace(strVal(args[k])); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func extractContents(args map[string]any) []string {
	var out []string
	for _, k := range []string{"Content", "content", "Replacement", "replacement", "ReplacementContent", "new_string", "new_str", "text", "data"} {
		if v := strVal(args[k]); v != "" {
			out = append(out, v)
		}
	}
	for _, listKey := range []string{"edits", "Edits", "ReplacementChunks"} {
		items, ok := args[listKey].([]any)
		if !ok {
			continue
		}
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
	maxRank := actionNone
	var reasons []string
	seen := map[string]bool{}
	for _, f := range findings {
		if f.rank > maxRank {
			maxRank = f.rank
			reasons = nil
			seen = map[string]bool{}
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

func mergeOptions(base, override map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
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
	if s, ok := v.([]any); ok {
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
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