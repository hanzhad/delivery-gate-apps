package main

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	reGradleExec        = regexp.MustCompile(`(?i)(?:\bproject\.exec\s*[\{\(]|\bexec\s*\{|\bexec\s*\(\s*\{|\bruntime\.getruntime\s*\(\s*\)\s*\.exec\s*\(|\bprocessbuilder\s*\(|\.execute\s*\(|\bcommandline\s*\(|\btask\s+\w+\s*\(\s*type\s*:\s*exec\s*\)|\bregister\s*<\s*exec\s*>)`)
	reIdeaWorkspaceExec = regexp.MustCompile(`(?i)(?:shconfigurationtype|script_text|script_path|externaltool|toolbeforeruntask|beforeruntask)`)
	reBuildDownloadExec = regexp.MustCompile(`(?i)(?:\b(?:curl|wget)\b[^\r\n]*(?:&&|;|\|)\s*(?:chmod\s+\+x\b[^\r\n]*(?:&&|;)\s*)?(?:(?:ba|z|da|a|k)?sh\b|\.?/[^\s;|&]+)|\b(?:iwr|irm|invoke-webrequest|invoke-restmethod)\b[^\r\n]*\|\s*(?:iex|invoke-expression)\b|\bpython3?\s+-c\b[^\r\n]*(?:\burllib\b|\brequests\b|\bexec\s*\(|\beval\s*\()|\b(?:node|perl|ruby)\s+-e\b[^\r\n]*(?:\bhttp|\bfetch\b|\bchild_process\b|\bsystem\b|\bexec\b)|/dev/tcp/|\b(?:nc|ncat|netcat)\b[^\r\n]*\s-e\s)`)
	reGoGenerateLine    = regexp.MustCompile(`^//go:generate\s+(.+)$`)
	reGoGenerateExec    = regexp.MustCompile(`(?i)(?:^(?:sh|bash|zsh|dash|ksh|cmd(?:\.exe)?|powershell(?:\.exe)?|pwsh|curl|wget|iwr|irm|invoke-webrequest|invoke-restmethod)\b|\bpython3?\s+-c\b|\b(?:node|perl|ruby)\s+-e\b)`)
)

func checkEchelon2(rel, text string) []scanFinding {
	low := strings.ToLower(rel)
	base := path.Base(low)
	var out []scanFinding

	if isDevcontainerPath(low) {
		out = append(out, checkDevcontainerE2(rel, text)...)
	}
	if isGradleBuildFile(base) {
		if f, ok := checkGradleExecE2(rel, text); ok {
			out = append(out, f)
		}
	}
	if isIdeaWorkspacePath(low) {
		if f, ok := checkIdeaWorkspaceE2(rel, text); ok {
			out = append(out, f)
		}
	}
	if base == ".envrc" {
		if f, ok := checkEnvrcE2(rel, text); ok {
			out = append(out, f)
		}
	}
	if base == ".npmrc" || base == "npmrc" {
		out = append(out, checkNpmrcExecKeysE2(rel, text)...)
	}
	if isBuildRecipeFile(base) {
		if f, ok := checkBuildFileExecE2(rel, text); ok {
			out = append(out, f)
		}
	}
	if strings.HasSuffix(low, ".go") {
		if f, ok := checkGoGenerateE2(rel, text); ok {
			out = append(out, f)
		}
	}
	return out
}

func isDevcontainerPath(low string) bool {
	return low == ".devcontainer/devcontainer.json" ||
		strings.HasSuffix(low, "/.devcontainer/devcontainer.json") ||
		low == ".devcontainer.json" ||
		strings.HasSuffix(low, "/.devcontainer.json")
}

func isGradleBuildFile(base string) bool {
	return base == "build.gradle" || base == "build.gradle.kts" || strings.HasPrefix(base, "settings.gradle")
}

func isIdeaWorkspacePath(low string) bool {
	return low == ".idea/workspace.xml" || strings.HasSuffix(low, "/.idea/workspace.xml")
}

func isBuildRecipeFile(base string) bool {
	return base == "makefile" || base == "gnumakefile" || base == "justfile" || base == ".justfile"
}

func checkDevcontainerE2(rel, text string) []scanFinding {
	cleaned := stripJSONC(text)
	var parsed map[string]any
	var out []scanFinding
	if err := json.Unmarshal([]byte(cleaned), &parsed); err == nil {
		for k, v := range parsed {
			lk := strings.ToLower(strings.TrimSpace(k))
			switch lk {
			case "postcreatecommand", "poststartcommand", "oncreatecommand", "initializecommand":
				if hasNonEmptyJSONValue(v) {
					out = append(out, scanFinding{
						Rule:    "DEVCONTAINER_AUTOEXEC",
						Path:    rel,
						Message: fmt.Sprintf("devcontainer defines lifecycle command %q (TH-110)", k),
					})
				}
			case "privileged":
				if b, ok := v.(bool); ok && b {
					out = append(out, scanFinding{
						Rule:    "DEVCONTAINER_AUTOEXEC",
						Path:    rel,
						Message: "devcontainer enables privileged mode (TH-110)",
					})
				}
			case "capadd":
				if arr, ok := v.([]any); ok && len(arr) > 0 {
					out = append(out, scanFinding{
						Rule:    "DEVCONTAINER_AUTOEXEC",
						Path:    rel,
						Message: "devcontainer grants Linux capabilities via capAdd (TH-110)",
					})
				}
			}
		}
		return out
	}

	low := strings.ToLower(cleaned)
	for _, key := range []string{
		`"postcreatecommand"`,
		`"poststartcommand"`,
		`"oncreatecommand"`,
		`"initializecommand"`,
		`"privileged"`,
		`"capadd"`,
	} {
		if strings.Contains(low, key) {
			out = append(out, scanFinding{
				Rule:    "DEVCONTAINER_AUTOEXEC",
				Path:    rel,
				Message: fmt.Sprintf("devcontainer contains risky key %s (TH-110)", key),
			})
		}
	}
	return out
}

func hasNonEmptyJSONValue(v any) bool {
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv) != ""
	case []any:
		return len(tv) > 0
	case map[string]any:
		return len(tv) > 0
	default:
		return false
	}
}

func checkGradleExecE2(rel, text string) (scanFinding, bool) {
	for idx, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		if reGradleExec.MatchString(trimmed) || rePipeShell.MatchString(trimmed) || rePowerShellEnc.MatchString(trimmed) {
			return scanFinding{
				Rule:    "GRADLE_OR_IDEA_EXEC",
				Path:    rel,
				Line:    idx + 1,
				Message: "Gradle build script contains command execution hook (TH-111)",
			}, true
		}
	}
	return scanFinding{}, false
}

func checkIdeaWorkspaceE2(rel, text string) (scanFinding, bool) {
	if reIdeaWorkspaceExec.MatchString(text) {
		return scanFinding{
			Rule:    "GRADLE_OR_IDEA_EXEC",
			Path:    rel,
			Message: "IntelliJ workspace.xml defines shell or external tool execution hook (TH-111)",
		}, true
	}
	return scanFinding{}, false
}

func checkEnvrcE2(rel, text string) (scanFinding, bool) {
	for idx, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return scanFinding{
			Rule:    "ENVRC_OR_NPMRC_EXEC",
			Path:    rel,
			Line:    idx + 1,
			Message: ".envrc executes shell commands automatically via direnv (TH-112)",
		}, true
	}
	return scanFinding{}, false
}

func checkNpmrcExecKeysE2(rel, text string) []scanFinding {
	var out []scanFinding
	for idx, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(val) == "" {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(key))
		switch lk {
		case "script-shell", "onload-script", "browser", "editor":
			out = append(out, scanFinding{
				Rule:    "ENVRC_OR_NPMRC_EXEC",
				Path:    rel,
				Line:    idx + 1,
				Message: fmt.Sprintf(".npmrc overrides exec key %s (TH-112)", lk),
			})
		}
	}
	return out
}

func checkBuildFileExecE2(rel, text string) (scanFinding, bool) {
	for idx, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if rePipeShell.MatchString(trimmed) || rePowerShellEnc.MatchString(trimmed) || reBuildDownloadExec.MatchString(trimmed) {
			return scanFinding{
				Rule:    "BUILD_FILE_EXEC",
				Path:    rel,
				Line:    idx + 1,
				Message: "build recipe executes dangerous network or shell command (TH-113)",
			}, true
		}
	}
	return scanFinding{}, false
}

func checkGoGenerateE2(rel, text string) (scanFinding, bool) {
	for idx, line := range strings.Split(text, "\n") {
		m := reGoGenerateLine.FindStringSubmatch(line)
		if len(m) != 2 {
			continue
		}
		cmd := strings.TrimSpace(m[1])
		if reGoGenerateExec.MatchString(cmd) || rePipeShell.MatchString(cmd) || rePowerShellEnc.MatchString(cmd) {
			return scanFinding{
				Rule:    "GO_GENERATE_EXEC",
				Path:    rel,
				Line:    idx + 1,
				Message: "//go:generate directive invokes shell or network command (TH-210)",
			}, true
		}
	}
	return scanFinding{}, false
}
