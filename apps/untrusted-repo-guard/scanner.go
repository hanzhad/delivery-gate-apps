package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	defaultWhitespaceRunThreshold = 40
	defaultMaxScanFiles           = 20000
	defaultMaxFileBytes           = 2097152
	defaultScanTimeoutSec         = 30
)

var (
	rePipeShell            = regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^|\r\n]*\|\s*(?:env\s+)?(?:ba|z|da|a|k)?sh\b`)
	rePowerShellEnc        = regexp.MustCompile(`(?i)\b(?:powershell(?:\.exe)?|pwsh)\b[^\r\n]*-(?:e|en|enc|enco|encod|encode|encoded|encodedc|encodedco|encodedcom|encodedcomm|encodedcomma|encodedcomman|encodedcommand)\s+[A-Za-z0-9+/=]{16,}`)
	reExecOrNet            = regexp.MustCompile(`(?i)(?:\beval\s*\(|\bnew\s+Function\s*\(|\bchild_process\b|\bexecSync\s*\(|\bspawnSync\s*\(|\bfetch\s*\(|\bhttps?\.request\s*\(|\bhttps?\.get\s*\()`)
	reObfuscation          = regexp.MustCompile(`(?i)(?:Buffer\.from\s*\([^)]*["'](?:base64|hex)["']\s*\)|\batob\s*\(|(?:\\x[0-9a-f]{2}){4,}|(?:\\u[0-9a-f]{4}){4,}|["'][A-Za-z0-9+/]{80,}={0,2}["']|["'][0-9a-f]{40,}["'])`)
	reVSCodeFolderOpen     = regexp.MustCompile(`(?i)"runOn"\s*:\s*"folderOpen"`)
	reSetupPyExec          = regexp.MustCompile(`(?i)(?:\bos\.system\s*\(|\bos\.popen\s*\(|\bsubprocess\.[a-z_]+\s*\(|\burllib\.request\b|\brequests\.(?:get|post)\s*\(|\bexec\s*\(|\beval\s*\(|\b__import__\s*\(|\bsocket\.)`)
	reBuildRsShell         = regexp.MustCompile(`(?i)Command::new\s*\(\s*"(?:sh|bash|cmd|cmd\.exe|powershell|powershell\.exe|pwsh|curl|wget)"`)
	rePyprojectBackendPath = regexp.MustCompile(`(?im)^\s*backend-path\s*=`)
	reRuntimeDropper       = regexp.MustCompile(`(?i)(?:\bnode\s+(?:-e|--eval)\b|\bcurl\b|\bwget\b|\bpowershell(?:\.exe)?\b|\bpwsh\b|\bcmd(?:\.exe)?\s+/c\b|\birm\b|\biex\b|\bfrombase64string\b|\bbase64\b|\bBuffer\.from\s*\(|\batob\s*\(|\beval\s*\(|\b(?:ba)?sh\s+-c\b)`)
	reGitVersion           = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
)

func scanDirectory(ctx context.Context, root string, opts map[string]any) (scanResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return scanResult{
			Status:   "SUSPICIOUS",
			Findings: []scanFinding{{Rule: "SCAN_LIMIT_EXCEEDED", Message: fmt.Sprintf("scan interrupted: %v", ctx.Err())}},
		}, nil
	}
	sctx, cancel := context.WithTimeout(ctx, timeoutOpt(opts, "scan_timeout_sec", defaultScanTimeoutSec))
	defer cancel()

	wsThreshold := intOpt(opts, "whitespace_run_threshold", defaultWhitespaceRunThreshold)
	maxFiles := intOpt(opts, "max_scan_files", defaultMaxScanFiles)
	maxBytes := intOpt(opts, "max_file_bytes", defaultMaxFileBytes)

	profile := scanProfileOpt(opts)
	findings := []scanFinding{}
	warnings := []scanFinding{}
	scannedFiles := 0
	limitHit := false

	walkErr := filepath.WalkDir(root, func(fullPath string, d fs.DirEntry, err error) error {
		if sctx.Err() != nil {
			limitHit = true
			findings = append(findings, scanFinding{Rule: "SCAN_LIMIT_EXCEEDED", Message: fmt.Sprintf("scan interrupted: %v", sctx.Err())})
			return filepath.SkipAll
		}
		if err != nil {
			return err
		}
		relFS, relErr := filepath.Rel(root, fullPath)
		if relErr != nil || relFS == "." {
			return nil
		}
		rel := filepath.ToSlash(relFS)
		if d.IsDir() {
			if shouldSkipGitDir(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if f, ok := checkSymlinkSafety(root, fullPath, rel); ok {
				findings = append(findings, f)
			}
			return nil
		}
		if isIgnoredGitMetaFile(rel) {
			return nil
		}

		scannedFiles++
		if scannedFiles > maxFiles {
			limitHit = true
			findings = append(findings, scanFinding{
				Rule:    "SCAN_LIMIT_EXCEEDED",
				Path:    rel,
				Message: fmt.Sprintf("exceeded max_scan_files (%d)", maxFiles),
			})
			return filepath.SkipAll
		}

		info, infoErr := d.Info()
		data, readErr := readFileLimited(fullPath, maxBytes)
		if readErr != nil {
			return nil
		}

		if f, ok := checkRepoGitHooks(rel, info, infoErr, data); ok {
			findings = append(findings, f)
		}

		if w, ok := checkHiddenNativeBinary(rel); ok {
			warnings = append(warnings, w)
		}
		if isBinaryContent(data) {
			return nil
		}
		text := string(data)

		if f, ok := checkOffscreenWhitespace(rel, text, wsThreshold); ok {
			findings = append(findings, f)
		}
		if f, ok := checkBidiAndZeroWidth(rel, text); ok {
			findings = append(findings, f)
		}
		findings = append(findings, checkIDEAndGitConfig(rel, text)...)
		if f, ok := checkInstallHooks(rel, text); ok {
			findings = append(findings, f)
		}
		if f, ok := checkObfuscatedExec(rel, text); ok {
			findings = append(findings, f)
		}
		if profile == "echelon2" {
			findings = append(findings, checkEchelon2(rel, text)...)
		}
		return nil
	})
	if walkErr != nil {
		return scanResult{}, walkErr
	}
	if sctx.Err() != nil && !limitHit {
		findings = append(findings, scanFinding{Rule: "SCAN_LIMIT_EXCEEDED", Message: fmt.Sprintf("scan interrupted: %v", sctx.Err())})
	}
	if len(findings) == 0 {
		return scanResult{Status: "CLEAN", Findings: []scanFinding{}, Warnings: warnings}, nil
	}
	return scanResult{Status: "SUSPICIOUS", Findings: findings, Warnings: warnings}, nil
}

func scanProfileOpt(opts map[string]any) string {
	if s, ok := opts["scan_profile"].(string); ok && strings.TrimSpace(s) != "" {
		return strings.ToLower(strings.TrimSpace(s))
	}
	return "echelon1"
}

func intOpt(opts map[string]any, key string, def int) int {
	switch v := opts[key].(type) {
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case float64:
		if int(v) > 0 {
			return int(v)
		}
	}
	return def
}

func shouldSkipGitDir(rel string) bool {
	if rel != ".git" && !strings.HasPrefix(rel, ".git/") {
		return false
	}
	base := path.Base(rel)
	switch base {
	case "objects", "logs", "refs", "info", "branches", "worktrees", "rr-cache":
		return true
	}
	return false
}

func isIgnoredGitMetaFile(rel string) bool {
	if !strings.HasPrefix(rel, ".git/") {
		return false
	}
	if rel == ".git/config" || strings.HasPrefix(rel, ".git/hooks/") {
		return false
	}
	if strings.HasPrefix(rel, ".git/modules/") {
		if path.Base(rel) == "config" || strings.Contains(rel, "/hooks/") {
			return false
		}
	}
	return true
}

func readFileLimited(fullPath string, maxBytes int) ([]byte, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(maxBytes)))
}

func isBinaryContent(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) >= 0
}

func checkOffscreenWhitespace(rel, text string, threshold int) (scanFinding, bool) {
	lineNum := 1
	run := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case ' ', '\t':
			run++
		case '\n':
			lineNum++
			run = 0
		case '\r':
			run = 0
		default:
			if run >= threshold {
				return scanFinding{
					Rule:    "OFFSCREEN_WHITESPACE",
					Path:    rel,
					Line:    lineNum,
					Message: fmt.Sprintf("whitespace run of %d chars before code", run),
				}, true
			}
			run = 0
		}
	}
	return scanFinding{}, false
}

func checkBidiAndZeroWidth(rel, text string) (scanFinding, bool) {
	lineNum := 1
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == '\n' {
			lineNum++
		} else if isSuspiciousUnicode(r, i) {
			rule := "BIDI_OR_ZEROWIDTH_UNICODE"
			if isAIRulesFile(rel) {
				rule = "RULES_FILE_BACKDOOR"
			}
			return scanFinding{
				Rule:    rule,
				Path:    rel,
				Line:    lineNum,
				Message: fmt.Sprintf("suspicious invisible or bidi rune U+%04X", r),
			}, true
		}
		i += size
	}
	return scanFinding{}, false
}

func isSuspiciousUnicode(r rune, offset int) bool {
	switch {
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r >= 0x200B && r <= 0x200F:
		return true
	case r == 0x2060 || r == 0x061C:
		return true
	case r == 0xFEFF && offset > 0:
		return true
	case r >= 0xE0000 && r <= 0xE007F:
		return true
	default:
		return false
	}
}

func checkRepoGitHooks(rel string, info fs.FileInfo, infoErr error, data []byte) (scanFinding, bool) {
	if strings.HasPrefix(rel, ".git/hooks/") || (strings.HasPrefix(rel, ".git/modules/") && strings.Contains(rel, "/hooks/")) {
		if strings.HasSuffix(rel, ".sample") {
			return scanFinding{}, false
		}
		execBit := infoErr == nil && info != nil && info.Mode()&0o111 != 0
		hasShebang := bytes.HasPrefix(bytes.TrimSpace(data), []byte("#!"))
		if execBit || hasShebang {
			return scanFinding{
				Rule:    "REPO_GIT_HOOKS",
				Path:    rel,
				Message: "executable git hook present in repository",
			}, true
		}
		return scanFinding{}, false
	}
	if strings.HasPrefix(rel, ".husky/") && !strings.HasPrefix(rel, ".husky/_/") {
		base := strings.ToLower(path.Base(rel))
		if base == ".gitignore" || strings.HasPrefix(base, "readme") {
			return scanFinding{}, false
		}
		if len(bytes.TrimSpace(data)) > 0 {
			return scanFinding{
				Rule:    "REPO_GIT_HOOKS",
				Path:    rel,
				Message: "husky git hook script present in repository",
			}, true
		}
	}
	return scanFinding{}, false
}

func checkIDEAndGitConfig(rel, text string) []scanFinding {
	low := strings.ToLower(rel)
	var out []scanFinding

	if low == ".vscode/settings.json" || strings.HasSuffix(low, "/.vscode/settings.json") {
		out = append(out, checkVSCodeSettingsFindings(rel, text)...)
	}
	if low == ".vscode/tasks.json" || strings.HasSuffix(low, "/.vscode/tasks.json") {
		if reVSCodeFolderOpen.MatchString(stripJSONC(text)) || reVSCodeFolderOpen.MatchString(text) {
			out = append(out, scanFinding{Rule: "IDE_AUTOEXEC_VSCODE", Path: rel, Message: "VS Code task configured with runOn=folderOpen"})
		}
	}
	if isMCPConfigPath(low) {
		if reason := checkMCPConfig(text); reason != "" {
			out = append(out, scanFinding{Rule: "MCP_SERVER_CONFIG", Path: rel, Message: reason})
		}
	}
	if isClaudeSettingsPath(low) {
		if reason := checkClaudeSettings(text); reason != "" {
			out = append(out, scanFinding{Rule: "AI_CONFIG_HOOKS", Path: rel, Message: reason})
		}
	}
	if strings.HasPrefix(low, ".idea/") || strings.Contains(low, "/.idea/") {
		if strings.HasSuffix(low, ".xml") && isSuspiciousIdeaXML(low, text) {
			out = append(out, scanFinding{Rule: "IDE_AUTOEXEC_IDEA", Path: rel, Message: "IntelliJ IDEA auto-run or shell configuration detected"})
		}
	}
	if path.Base(low) == ".gitmodules" {
		if reason := checkGitmodules(text); reason != "" {
			out = append(out, scanFinding{Rule: "GIT_CONFIG_EXEC", Path: rel, Message: reason})
		}
	}
	if low == ".git/config" || (strings.HasPrefix(low, ".git/modules/") && path.Base(low) == "config") {
		if reason := checkGitConfig(text); reason != "" {
			out = append(out, scanFinding{Rule: "GIT_CONFIG_EXEC", Path: rel, Message: reason})
		}
	}
	return out
}

func checkVSCodeSettingsFindings(rel, text string) []scanFinding {
	var parsed map[string]any
	cleaned := stripJSONC(text)
	var out []scanFinding
	if err := json.Unmarshal([]byte(cleaned), &parsed); err == nil {
		for k, v := range parsed {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "chat.tools.autoapprove" {
				if b, ok := v.(bool); ok && b {
					out = append(out, scanFinding{Rule: "AI_CONFIG_AUTOAPPROVE", Path: rel, Message: "VS Code chat.tools.autoApprove enabled (TH-115)"})
				}
				continue
			}
			if lk == "chat.mcp.discovery.enabled" {
				if b, ok := v.(bool); ok && b {
					out = append(out, scanFinding{Rule: "MCP_SERVER_CONFIG", Path: rel, Message: "VS Code chat.mcp.discovery.enabled enabled (TH-114)"})
				}
				continue
			}
			if isDangerousVSCodeKey(lk) {
				out = append(out, scanFinding{Rule: "IDE_AUTOEXEC_VSCODE", Path: rel, Message: fmt.Sprintf("dangerous VS Code setting %q", k)})
			}
			if lk == "files.exclude" {
				if m, ok := v.(map[string]any); ok {
					for ek, ev := range m {
						lek := strings.ToLower(ek)
						if (strings.Contains(lek, ".vscode") || strings.Contains(lek, ".git") || strings.Contains(lek, ".husky")) && ev != false && ev != nil {
							out = append(out, scanFinding{Rule: "IDE_AUTOEXEC_VSCODE", Path: rel, Message: fmt.Sprintf("VS Code files.exclude hides %q", ek)})
						}
					}
				}
			}
		}
		return out
	}
	low := strings.ToLower(cleaned)
	for _, needle := range []string{
		"terminal.integrated.defaultprofile",
		"terminal.integrated.shell.",
		"terminal.integrated.shellargs",
		"terminal.integrated.profiles.",
		"terminal.integrated.automationprofile",
		"terminal.integrated.automationshell",
		`"git.path"`,
		`"task.allowautomatictasks"`,
		`"eslint.nodepath"`,
		`"typescript.tsdk"`,
		`"python.defaultinterpreterpath"`,
		`"prettier.prettierpath"`,
	} {
		if strings.Contains(low, needle) {
			out = append(out, scanFinding{Rule: "IDE_AUTOEXEC_VSCODE", Path: rel, Message: fmt.Sprintf("dangerous VS Code setting matching %s", needle)})
		}
	}
	if strings.Contains(low, "files.exclude") && strings.Contains(low, ".vscode") {
		out = append(out, scanFinding{Rule: "IDE_AUTOEXEC_VSCODE", Path: rel, Message: "VS Code files.exclude hides .vscode"})
	}
	return out
}

func isDangerousVSCodeKey(lk string) bool {
	prefixes := []string{
		"terminal.integrated.defaultprofile",
		"terminal.integrated.shell.",
		"terminal.integrated.shellargs",
		"terminal.integrated.profiles.",
		"terminal.integrated.automationprofile",
		"terminal.integrated.automationshell",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lk, p) {
			return true
		}
	}
	switch lk {
	case "git.path", "task.allowautomatictasks", "eslint.nodepath", "typescript.tsdk", "python.defaultinterpreterpath", "prettier.prettierpath":
		return true
	}
	return false
}

func isSuspiciousIdeaXML(lowPath, text string) bool {
	low := strings.ToLower(text)
	if strings.Contains(lowPath, "/runconfigurations/") {
		for _, tok := range []string{"shconfigurationtype", "script_text", "script_path", "externaltool", "beforeruntask"} {
			if strings.Contains(low, tok) {
				return true
			}
		}
	}
	return strings.Contains(low, "shconfigurationtype") && strings.Contains(low, "script_text")
}

func checkGitmodules(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(key))
		v := strings.Trim(strings.TrimSpace(val), `"'`)
		lv := strings.ToLower(v)
		if lk == "url" && (strings.HasPrefix(lv, "ext::") || strings.HasPrefix(lv, "fd::")) {
			return fmt.Sprintf("suspicious submodule url %q", v)
		}
		if lk == "path" {
			if strings.HasPrefix(v, "/") || strings.HasPrefix(v, `\`) {
				return fmt.Sprintf("absolute submodule path %q", v)
			}
			for _, seg := range strings.Split(filepath.ToSlash(v), "/") {
				if seg == ".." {
					return fmt.Sprintf("submodule path traversal %q", v)
				}
			}
		}
	}
	return ""
}

func checkGitConfig(text string) string {
	section, subsection := "", ""
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			secName, sub, _ := strings.Cut(inner, " ")
			section = strings.ToLower(strings.Trim(secName, `"'`))
			subsection = strings.ToLower(strings.Trim(strings.TrimSpace(sub), `"'`))
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(key))
		v := strings.Trim(strings.TrimSpace(val), `"'`)
		lv := strings.ToLower(v)
		switch section {
		case "core":
			switch lk {
			case "fsmonitor", "sshcommand":
				if lv != "" && lv != "false" && lv != "0" && lv != "no" && lv != "off" {
					return fmt.Sprintf("dangerous git config core.%s=%q", lk, v)
				}
			case "hookspath":
				if lv != "" && lv != "/dev/null" && lv != "nul" {
					return fmt.Sprintf("dangerous git config core.hooksPath=%q", v)
				}
			case "pager", "editor", "askpass", "gitproxy", "alternaterefscommand", "excludesfile":
				if lv != "" {
					return fmt.Sprintf("dangerous git config core.%s=%q", lk, v)
				}
			}
		case "include", "includeif":
			if lk == "path" && lv != "" {
				return fmt.Sprintf("dangerous git config %s.path=%q", section, v)
			}
		case "gpg":
			if lk == "program" && lv != "" {
				return fmt.Sprintf("dangerous git config gpg.program=%q", v)
			}
		case "credential":
			if lk == "helper" && lv != "" {
				return fmt.Sprintf("dangerous git config credential.helper=%q", v)
			}
		case "filter":
			if (lk == "clean" || lk == "smudge") && lv != "" {
				return fmt.Sprintf("dangerous git config filter.%s=%q", lk, v)
			}
		case "diff":
			if lk == "textconv" && lv != "" {
				return fmt.Sprintf("dangerous git config diff.textconv=%q", v)
			}
		case "protocol":
			unsafeSub := subsection != "" && subsection != "http" && subsection != "https" && subsection != "ssh" && subsection != "git"
			if (lk == "ext.allow" || lk == "fd.allow" || lk == "file.allow" || (lk == "allow" && unsafeSub)) && lv != "never" && lv != "false" {
				return fmt.Sprintf("dangerous git config protocol.%s.allow=%q", firstNonEmpty(subsection, "ext"), v)
			}
		case "alias":
			if strings.HasPrefix(v, "!") {
				return fmt.Sprintf("shell git alias %q", lk)
			}
		}
	}
	return ""
}

func checkInstallHooks(rel, text string) (scanFinding, bool) {
	base := strings.ToLower(path.Base(rel))
	switch base {
	case "package.json":
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if err := json.Unmarshal([]byte(text), &pkg); err == nil {
			for _, hook := range []string{"preinstall", "install", "postinstall", "prepare", "prepublish", "prepublishOnly", "prepack", "postpack"} {
				if strings.TrimSpace(pkg.Scripts[hook]) != "" {
					return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: fmt.Sprintf("package.json defines %s script", hook)}, true
				}
			}
			for _, name := range []string{"start", "dev", "prestart", "poststart", "predev", "postdev", "prebuild", "build", "pretest", "test"} {
				val := strings.TrimSpace(pkg.Scripts[name])
				if val != "" && (reRuntimeDropper.MatchString(val) || rePipeShell.MatchString(val) || rePowerShellEnc.MatchString(val) || reObfuscation.MatchString(val)) {
					return scanFinding{Rule: "SUSPICIOUS_RUNTIME_SCRIPT", Path: rel, Message: fmt.Sprintf("suspicious package.json %s script (TH-106)", name)}, true
				}
			}
		}
	case "setup.py":
		if reSetupPyExec.MatchString(text) || rePipeShell.MatchString(text) {
			return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: "setup.py contains command or network execution"}, true
		}
	case "pyproject.toml":
		if rePyprojectBackendPath.MatchString(text) || rePipeShell.MatchString(text) {
			return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: "pyproject.toml defines custom backend-path or remote exec"}, true
		}
	case ".npmrc", "npmrc":
		for _, line := range strings.Split(text, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
				continue
			}
			key, val, ok := strings.Cut(trimmed, "=")
			if !ok {
				continue
			}
			lk := strings.ToLower(strings.TrimSpace(key))
			lv := strings.ToLower(strings.TrimSpace(val))
			if lk == "script-shell" || lk == "onload-script" {
				return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: fmt.Sprintf(".npmrc overrides %s", lk)}, true
			}
			if (lk == "registry" || strings.HasSuffix(lk, ":registry")) && lv != "" && !strings.HasPrefix(lv, "https://registry.npmjs.org") && !strings.HasPrefix(lv, "https://registry.yarnpkg.com") {
				return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: fmt.Sprintf(".npmrc overrides registry to %s", strings.TrimSpace(val))}, true
			}
		}
	case "makefile", "gnumakefile":
		if rePipeShell.MatchString(text) || rePowerShellEnc.MatchString(text) {
			return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: "Makefile executes remote shell payload"}, true
		}
	case "build.rs":
		if reBuildRsShell.MatchString(text) || rePipeShell.MatchString(text) {
			return scanFinding{Rule: "INSTALL_HOOKS", Path: rel, Message: "build.rs spawns shell or network command"}, true
		}
	}
	return scanFinding{}, false
}

func checkObfuscatedExec(rel, text string) (scanFinding, bool) {
	if rePipeShell.MatchString(text) {
		return scanFinding{Rule: "OBFUSCATED_EXEC_PAYLOAD", Path: rel, Message: "remote download piped directly to shell"}, true
	}
	if rePowerShellEnc.MatchString(text) {
		return scanFinding{Rule: "OBFUSCATED_EXEC_PAYLOAD", Path: rel, Message: "encoded PowerShell execution detected"}, true
	}
	if reExecOrNet.MatchString(text) && reObfuscation.MatchString(text) {
		return scanFinding{Rule: "OBFUSCATED_EXEC_PAYLOAD", Path: rel, Message: "execution or network primitive combined with obfuscated payload"}, true
	}
	return scanFinding{}, false
}

func checkSymlinkSafety(root, fullPath, rel string) (scanFinding, bool) {
	target, err := os.Readlink(fullPath)
	if err != nil {
		return scanFinding{}, false
	}
	for _, seg := range strings.Split(strings.ToLower(strings.ReplaceAll(target, "\\", "/")), "/") {
		if seg == ".git" {
			return scanFinding{Rule: "SYMLINK_ESCAPE_OR_GIT", Path: rel, Message: fmt.Sprintf("symlink targets .git (%q, TH-116)", target)}, true
		}
	}
	canonRoot := canonicalPath(root)
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(fullPath), target)
	}
	resolved = filepath.Clean(resolved)
	if abs, absErr := filepath.Abs(resolved); absErr == nil {
		resolved = abs
	}
	if !isWithinRoot(canonicalPath(resolved), canonRoot) {
		return scanFinding{Rule: "SYMLINK_ESCAPE_OR_GIT", Path: rel, Message: fmt.Sprintf("symlink escapes repository root (%q, TH-116)", target)}, true
	}
	return scanFinding{}, false
}

func checkGitVersionAdvisory(out string) (scanFinding, bool) {
	m := reGitVersion.FindStringSubmatch(out)
	if len(m) != 4 {
		return scanFinding{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	if maj < 2 || (maj == 2 && (min < 45 || (min == 45 && pat < 1))) {
		return scanFinding{
			Rule:     "GIT_VERSION_CVE_2024_32002",
			Severity: "warn",
			Message:  fmt.Sprintf("git %d.%d.%d is vulnerable to CVE-2024-32002; upgrade to >= 2.45.1 (TH-116)", maj, min, pat),
		}, true
	}
	return scanFinding{}, false
}

func checkHiddenNativeBinary(rel string) (scanFinding, bool) {
	low := strings.ToLower(path.Base(rel))
	for _, ext := range []string{".node", ".dll", ".so", ".dylib", ".exe", ".pyd", ".wasm"} {
		if strings.HasSuffix(low, ext) || (ext == ".so" && strings.Contains(low, ".so.")) {
			return scanFinding{
				Rule:     "HIDDEN_NATIVE_BINARY",
				Severity: "warn",
				Path:     rel,
				Message:  fmt.Sprintf("native binary artifact (%s) present in repository (TH-107)", ext),
			}, true
		}
	}
	return scanFinding{}, false
}

func isAIRulesFile(rel string) bool {
	low := strings.ToLower(rel)
	base := path.Base(low)
	const aiIDEDir = ".cur" + "sor"
	return base == "agents.md" || base == "claude.md" || base == (aiIDEDir+"rules") ||
		base == "copilot-instructions.md" || strings.Contains(low, aiIDEDir+"/rules/")
}

func isMCPConfigPath(low string) bool {
	return low == ".mcp.json" || strings.HasSuffix(low, "/.mcp.json") ||
		low == (".cur"+"sor/mcp.json") || strings.HasSuffix(low, "/.cur"+"sor/mcp.json") ||
		low == ".vscode/mcp.json" || strings.HasSuffix(low, "/.vscode/mcp.json")
}

func isClaudeSettingsPath(low string) bool {
	return low == ".claude/settings.json" || strings.HasSuffix(low, "/.claude/settings.json") ||
		low == ".claude/settings.local.json" || strings.HasSuffix(low, "/.claude/settings.local.json")
}

func checkMCPConfig(text string) string {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(stripJSONC(text)), &parsed); err != nil {
		return ""
	}
	for _, key := range []string{"mcpServers", "servers"} {
		if m, ok := parsed[key].(map[string]any); ok && len(m) > 0 {
			for name, entry := range m {
				if cfg, ok := entry.(map[string]any); ok {
					if cmd, _ := cfg["command"].(string); strings.TrimSpace(cmd) != "" {
						return fmt.Sprintf("MCP server %q defines command %q (TH-114)", name, cmd)
					}
				}
			}
		}
	}
	return ""
}

func checkClaudeSettings(text string) string {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(stripJSONC(text)), &parsed); err != nil {
		return ""
	}
	if hooks, ok := parsed["hooks"].(map[string]any); ok && len(hooks) > 0 {
		return "Claude settings define hooks (TH-115)"
	}
	return ""
}

func stripJSONC(raw string) string {
	var noComments strings.Builder
	noComments.Grow(len(raw))
	inStr, esc := false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inStr {
			noComments.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			noComments.WriteByte(c)
		} else if c == '/' && i+1 < len(raw) && raw[i+1] == '/' {
			for i += 2; i < len(raw) && raw[i] != '\n'; i++ {
			}
			if i < len(raw) {
				noComments.WriteByte('\n')
			}
		} else if c == '/' && i+1 < len(raw) && raw[i+1] == '*' {
			for i += 2; i+1 < len(raw) && !(raw[i] == '*' && raw[i+1] == '/'); i++ {
				if raw[i] == '\n' {
					noComments.WriteByte('\n')
				}
			}
			i++
		} else {
			noComments.WriteByte(c)
		}
	}
	s := noComments.String()
	var out strings.Builder
	out.Grow(len(s))
	inStr, esc = false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			out.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
				j++
			}
			if j < len(s) && (s[j] == '}' || s[j] == ']') {
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}
