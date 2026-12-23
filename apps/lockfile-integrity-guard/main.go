// Package main implements the delivery-gate lockfile-integrity-guard guard app.
package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

const maxFileBytes = 2 << 20

var (
	writeTools = toSet("write_file edit_file replace_file_content multi_replace_file_content write_to_file write edit multiedit str_replace_editor create_file update_file")

	defaultJSHosts = toSet("registry.npmjs.org registry.yarnpkg.com npm.pkg.git" + "hub.com")
	defaultPyHosts = toSet("pypi.org files.pythonhosted.org test.pypi.org")

	pkgLockRe  = regexp.MustCompile(`"resolved"\s*:\s*"([^"]+)"`)
	pnpmLockRe = regexp.MustCompile(`(?:^|[\s,{])(?:tarball|resolved)\s*:\s*['"]?([^'"}\s,]+)`)
	yarnLockRe = regexp.MustCompile(`(?i)\bresolved\s+"([^"]+)"`)
	bunLockRe  = regexp.MustCompile(`"((?:https?|git\+[a-z]+|git|ssh)://[^"]+|(?:git` + `hub|gitlab|bitbucket|file|link):[^"]+)"`)
	urlTokenRe = regexp.MustCompile(`(?:https?://|git\+[a-z]+://|git://|ssh://|(?:git` + `hub|gitlab|bitbucket|file|link):)[^\s"',\]\}]+`)
	tomlSecRe  = regexp.MustCompile(`^\s*\[\[?([^\]]+)\]\]?\s*$`)
	npmRegKey  = regexp.MustCompile(`(?i)^(?:@[a-z0-9._-]+:)?registry$`)
)

type lockfileIntegrityGuardApp struct{ initOptions map[string]any }

var (
	_ sdk.Guard       = (*lockfileIntegrityGuardApp)(nil)
	_ sdk.Initializer = (*lockfileIntegrityGuardApp)(nil)
)

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "lockfile-integrity-guard", Version: "0.1.0"}
}

func newApp() *lockfileIntegrityGuardApp { return &lockfileIntegrityGuardApp{} }

func (a *lockfileIntegrityGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *lockfileIntegrityGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	if toolName == "" || !writeTools[strings.ToLower(toolName)] {
		return sdk.GuardResult{}, nil
	}
	rawPath := firstNonEmpty(
		strVal(args["Path"]), strVal(args["path"]),
		strVal(args["TargetFile"]), strVal(args["file_path"]),
		strVal(args["filepath"]), strVal(args["filename"]),
	)
	base := strings.ToLower(filepath.Base(strings.TrimSpace(rawPath)))
	if !isTrackedFile(base) {
		return sdk.GuardResult{}, nil
	}
	content := extractContent(args)
	if content == "" && rawPath != "" {
		if data, err := readBounded(rawPath); err == nil {
			content = data
		}
	}
	if strings.TrimSpace(content) == "" {
		return sdk.GuardResult{}, nil
	}

	opts := mergeMaps(a.initOptions, mapVal(params["options"]))
	extraHosts := normalizeHosts(stringSlice(opts["allowed_hosts"]))
	reasons := inspectContent(base, content, extraHosts)
	if len(reasons) == 0 {
		return sdk.GuardResult{}, nil
	}
	msg := "lockfile-integrity-guard: " + strings.Join(dedupe(reasons), "; ")
	if strings.EqualFold(strings.TrimSpace(strVal(opts["mode"])), "ask") {
		return sdk.GuardAskResult(msg), nil
	}
	return sdk.GuardDenyResult(msg), nil
}

func isTrackedFile(base string) bool {
	switch base {
	case "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock",
		".npmrc", "pip.conf", "pip.ini", "uv.toml", "pyproject.toml":
		return true
	default:
		return false
	}
}

func inspectContent(base, content string, extra map[string]bool) []string {
	switch base {
	case "package-lock.json":
		return checkMatches(pkgLockRe.FindAllStringSubmatch(content, -1), defaultJSHosts, extra, "TH-218", "lockfile resolved URL")
	case "pnpm-lock.yaml":
		return checkMatches(pnpmLockRe.FindAllStringSubmatch(content, -1), defaultJSHosts, extra, "TH-218", "pnpm lockfile resolved URL")
	case "yarn.lock":
		return checkMatches(yarnLockRe.FindAllStringSubmatch(content, -1), defaultJSHosts, extra, "TH-218", "yarn lockfile resolved URL")
	case "bun.lock":
		return checkMatches(bunLockRe.FindAllStringSubmatch(content, -1), defaultJSHosts, extra, "TH-218", "bun lockfile resolved URL")
	case ".npmrc":
		return inspectNpmrc(content, extra)
	case "pip.conf", "pip.ini":
		return inspectPipConfig(content, extra)
	case "uv.toml", "pyproject.toml":
		return inspectToml(base == "uv.toml", content, extra)
	default:
		return nil
	}
}

func checkMatches(matches [][]string, allowed, extra map[string]bool, code, label string) []string {
	var reasons []string
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		if r := validateURL(strings.TrimSpace(m[1]), allowed, extra, code, label); r != "" {
			reasons = append(reasons, r)
		}
	}
	return reasons
}

func inspectNpmrc(content string, extra map[string]bool) []string {
	var reasons []string
	for _, line := range strings.Split(content, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, ";") {
			continue
		}
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if !npmRegKey.MatchString(key) {
			continue
		}
		val := strings.Trim(strings.TrimSpace(v), `"'`)
		if r := validateURL(val, defaultJSHosts, extra, "TH-213", ".npmrc "+key); r != "" {
			reasons = append(reasons, r)
		}
	}
	return reasons
}

func inspectPipConfig(content string, extra map[string]bool) []string {
	var reasons []string
	for _, line := range strings.Split(content, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, ";") || strings.HasPrefix(s, "[") {
			continue
		}
		k, v, ok := splitKV(s)
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		if key != "index-url" && key != "extra-index-url" {
			continue
		}
		for _, tok := range extractURLs(v) {
			if r := validateURL(tok, defaultPyHosts, extra, "TH-213", "pip "+key); r != "" {
				reasons = append(reasons, r)
			}
		}
	}
	return reasons
}

func inspectToml(isUV bool, content string, extra map[string]bool) []string {
	var reasons []string
	section := ""
	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); i++ {
		s := strings.TrimSpace(lines[i])
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if m := tomlSecRe.FindStringSubmatch(s); len(m) == 2 {
			section = strings.ToLower(strings.TrimSpace(m[1]))
			continue
		}
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		check := false
		if key == "index-url" || key == "extra-index-url" {
			check = isUV || section == "tool.uv" || section == "tool.uv.index" || section == "tool.pip" || section == "tool.poetry"
		} else if key == "url" {
			check = (isUV && section == "index") || section == "tool.uv.index" || section == "tool.poetry.source"
		}
		if !check {
			continue
		}
		val := v
		if strings.Contains(val, "[") && !strings.Contains(val, "]") {
			var buf strings.Builder
			buf.WriteString(val)
			for i+1 < len(lines) {
				i++
				next := strings.TrimSpace(lines[i])
				if strings.HasPrefix(next, "#") {
					continue
				}
				buf.WriteByte(' ')
				buf.WriteString(next)
				if strings.Contains(next, "]") {
					break
				}
			}
			val = buf.String()
		}
		for _, tok := range extractURLs(val) {
			if r := validateURL(tok, defaultPyHosts, extra, "TH-213", "toml "+key); r != "" {
				reasons = append(reasons, r)
			}
		}
	}
	return reasons
}

func validateURL(raw string, allowed, extra map[string]bool, code, label string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return ""
	}
	for _, pfx := range []string{"git+", "git://", "ssh://", "git" + "hub:", "gitlab:", "bitbucket:", "file:", "link:"} {
		if strings.HasPrefix(low, pfx) {
			return label + " uses disallowed scheme " + pfx + " (" + code + ")"
		}
	}
	if strings.HasPrefix(low, "http://") {
		return label + " uses insecure http:// URL (" + code + ")"
	}
	if !strings.HasPrefix(low, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return label + " has invalid URL (" + code + ")"
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return label + " has empty host (" + code + ")"
	}
	if allowed[host] || extra[host] {
		return ""
	}
	return label + " points to untrusted host " + host + " (" + code + ")"
}

func extractURLs(val string) []string {
	matches := urlTokenRe.FindAllString(val, -1)
	if len(matches) > 0 {
		return matches
	}
	trimmed := strings.Trim(strings.TrimSpace(val), `"'[]`)
	if trimmed != "" {
		return []string{trimmed}
	}
	return nil
}

func splitKV(s string) (string, string, bool) {
	eq := strings.IndexByte(s, '=')
	co := strings.IndexByte(s, ':')
	if eq >= 0 && (co < 0 || eq < co) {
		return s[:eq], s[eq+1:], true
	}
	if co >= 0 {
		return s[:co], s[co+1:], true
	}
	return "", "", false
}

func readBounded(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() > maxFileBytes {
		return "", os.ErrInvalid
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(b), nil
}


func extractContent(args map[string]any) string {
	var parts []string
	for _, k := range []string{"Content", "content", "Replacement", "replacement", "ReplacementContent", "replacement_content", "new_string", "new_str", "file_text", "contents", "CodeContent"} {
		if s := strVal(args[k]); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	for _, k := range []string{"Edits", "edits", "ReplacementChunks", "replacement_chunks"} {
		items, _ := args[k].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if s := firstNonEmpty(strVal(m["Replacement"]), strVal(m["replacement"]), strVal(m["ReplacementContent"]), strVal(m["replacement_content"]), strVal(m["new_string"]), strVal(m["new_str"]), strVal(m["Content"]), strVal(m["content"])); s != "" {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func unwrapMCPTool(tool string, args map[string]any) (string, map[string]any) {
	if strings.EqualFold(tool, "call_mcp_tool") {
		if inner := strings.TrimSpace(firstNonEmpty(strVal(args["ToolName"]), strVal(args["tool_name"]), strVal(args["name"]))); inner != "" {
			for _, k := range []string{"Arguments", "arguments", "args"} {
				if m, ok := args[k].(map[string]any); ok {
					return inner, m
				}
			}
			return inner, map[string]any{}
		}
	}
	return tool, args
}

func normalizeHosts(items []string) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		h := strings.ToLower(strings.TrimSpace(item))
		if strings.Contains(h, "://") {
			if u, err := url.Parse(h); err == nil {
				h = strings.ToLower(u.Hostname())
			}
		}
		if h != "" {
			out[h] = true
		}
	}
	return out
}

func dedupe(items []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func mergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func toSet(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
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