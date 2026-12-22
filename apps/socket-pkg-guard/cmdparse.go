package main

import ("os"; "path/filepath"; "strings")

type installIntent struct {
	Ecosystem, TargetDir, ExplicitFile string
	PURLs                              []string
	WholeProject, ExplicitDir          bool
}
var subCmdSpecs = map[string][4]string{
	"uv": {"pypi", "add", "sync", "--directory --project --group"}, "poetry": {"pypi", "add", "install", "--group -G --source"},
	"cargo": {"cargo", "add install", "build", "--features -F --manifest-path --version"}, "composer": {"composer", "require", "install", "--working-dir -d"},
	"go": {"golang", "get install", "", "-C -tags"},
}
func parseCommandIntents(rawCmd string, fallbackTokens []string, baseCwd string) []installIntent {
	segs := splitShellSegments(rawCmd)
	if len(segs) == 0 && len(fallbackTokens) > 0 { segs = [][]string{fallbackTokens} }
	curDir, expDir := baseCwd, false
	var intents []installIntent
	for _, seg := range segs {
		i := 0; for i < len(seg) && strings.Contains(seg[i], "=") && !strings.HasPrefix(seg[i], "-") { i++ }
		if i >= len(seg) { continue }
		bin, args := normBin(seg[i]), seg[i+1:]
		if bin == "cd" && len(args) >= 1 { curDir, expDir = resolveSubDir(curDir, strings.Trim(args[0], `"'`)), true } else if it, ok := parseSegmentIntent(bin, args, curDir, expDir); ok { intents = append(intents, it) }
	}
	return intents
}
func parseSegmentIntent(bin string, args []string, dir string, expDir bool) (installIntent, bool) {
	if bin == "npm" || bin == "pnpm" || bin == "yarn" || bin == "bun" {
		var verb string; var pkgs []string
		npmSkip := sliceToSet(strings.Fields("--registry --filter -F --dir --tag --cache --userconfig -w --workspace"))
		for i := 0; i < len(args); i++ {
			if (args[i] == "--prefix" || args[i] == "-C" || args[i] == "--cwd") && i+1 < len(args) { dir, expDir, i = resolveSubDir(dir, args[i+1]), true, i+1 } else if npmSkip[args[i]] && i+1 < len(args) { i++ } else if !strings.HasPrefix(args[i], "-") {
				if verb == "" && bin == "yarn" && args[i] == "workspace" && i+1 < len(args) { i++ } else if verb == "" { verb = args[i] } else { pkgs = append(pkgs, args[i]) }
			}
		}
		if (bin == "yarn" && verb == "") || verb == "ci" || ((verb == "install" || verb == "i" || verb == "add") && len(pkgs) == 0) { return installIntent{Ecosystem: "npm", WholeProject: true, TargetDir: dir, ExplicitDir: expDir}, true }
		if verb == "install" || verb == "i" || verb == "add" { return installIntent{Ecosystem: "npm", PURLs: toPURLs("npm", pkgs), TargetDir: dir, ExplicitDir: expDir}, true }
		return installIntent{}, false
	}
	if bin == "npx" || bin == "bunx" || bin == "uvx" {
		eco := map[bool]string{true: "pypi", false: "npm"}[bin == "uvx"]
		for i := 0; i < len(args); i++ {
			if (args[i] == "-p" || args[i] == "--package" || args[i] == "--from") && i+1 < len(args) { return installIntent{Ecosystem: eco, PURLs: []string{formatPURL(eco, args[i+1])}, TargetDir: dir, ExplicitDir: expDir}, true }
			if !strings.HasPrefix(args[i], "-") { return installIntent{Ecosystem: eco, PURLs: []string{formatPURL(eco, args[i])}, TargetDir: dir, ExplicitDir: expDir}, true }
		}
		return installIntent{}, false
	}
	if bin == "pip" || bin == "pip3" { return parsePipIntent(args, dir, expDir) }
	if (bin == "python" || bin == "python3" || bin == "py") && len(args) >= 3 && args[0] == "-m" && normBin(args[1]) == "pip" { return parsePipIntent(args[2:], dir, expDir) }
	if bin == "uv" && len(args) >= 2 && args[0] == "pip" { return parsePipIntent(args[1:], dir, expDir) }
	if bin == "go" && len(args) >= 2 && args[0] == "mod" && (args[1] == "download" || args[1] == "tidy") { return installIntent{Ecosystem: "golang", WholeProject: true, TargetDir: dir, ExplicitDir: expDir}, true }
	if sp, ok := subCmdSpecs[bin]; ok && len(args) >= 1 {
		if sliceToSet(strings.Fields(sp[2]))[args[0]] { return installIntent{Ecosystem: sp[0], WholeProject: true, TargetDir: dir, ExplicitDir: expDir}, true }
		if sliceToSet(strings.Fields(sp[1]))[args[0]] {
			skip := sliceToSet(strings.Fields(sp[3])); var pkgs []string
			for i := 1; i < len(args); i++ {
				if skip[args[i]] && i+1 < len(args) { i++ } else if !strings.HasPrefix(args[i], "-") { pkgs = append(pkgs, args[i]) }
			}
			if len(pkgs) > 0 { return installIntent{Ecosystem: sp[0], PURLs: toPURLs(sp[0], pkgs), TargetDir: dir, ExplicitDir: expDir}, true }
		}
	}
	return installIntent{}, false
}
func parsePipIntent(args []string, dir string, expDir bool) (installIntent, bool) {
	if len(args) == 0 || args[0] != "install" { return installIntent{}, false }
	var reqFile string; var pkgs []string; whole := false
	skipVal := sliceToSet(strings.Fields("-c --constraint -i --index-url --extra-index-url -t --target"))
	for i := 1; i < len(args); i++ {
		if a := args[i]; (a == "-r" || a == "--requirement") && i+1 < len(args) { reqFile, whole, i = args[i+1], true, i+1 } else if strings.HasPrefix(a, "--requirement=") { reqFile, whole = strings.TrimPrefix(a, "--requirement="), true } else if a == "-e" || a == "--editable" { whole, i = true, i+1 } else if skipVal[a] { i++ } else if !strings.HasPrefix(a, "-") {
			if a == "." || strings.HasPrefix(a, "./") || strings.HasPrefix(a, "../") { whole = true } else { pkgs = append(pkgs, a) }
		}
	}
	if whole { return installIntent{Ecosystem: "pypi", WholeProject: true, TargetDir: dir, ExplicitFile: reqFile, ExplicitDir: expDir}, true }
	return installIntent{Ecosystem: "pypi", PURLs: toPURLs("pypi", pkgs), TargetDir: dir, ExplicitDir: expDir}, len(pkgs) > 0
}
func formatPURL(eco, spec string) string {
	s := strings.Trim(strings.TrimSpace(spec), `"'`)
	if s == "" || strings.HasPrefix(s, "pkg:") { return s }
	name, ver := s, ""
	switch eco {
	case "npm":
		if strings.HasPrefix(s, "@") {
			if idx := strings.Index(s[1:], "@"); idx >= 0 { name, ver = s[:idx+1], s[idx+2:] }
			name = "%40" + name[1:]
		} else if idx := strings.LastIndex(s, "@"); idx > 0 { name, ver = s[:idx], s[idx+1:] }
		ver = strings.TrimLeft(ver, "^~=")
	case "pypi":
		for _, sep := range []string{"==", ">=", "<=", "~=", "!=", "@", ">", "<"} {
			if idx := strings.Index(s, sep); idx > 0 { name, ver = s[:idx], strings.TrimSpace(s[idx+len(sep):]); break }
		}
		name, ver = strings.ToLower(strings.TrimSpace(strings.SplitN(name, "[", 2)[0])), strings.SplitN(ver, ",", 2)[0]
	case "composer":
		if idx := strings.IndexAny(s, ":@"); idx > 0 { name, ver = s[:idx], strings.TrimLeft(s[idx+1:], "^~=") }
	default:
		if idx := strings.LastIndex(s, "@"); idx > 0 { name, ver = s[:idx], s[idx+1:] }
	}
	if ver != "" { return "pkg:" + eco + "/" + name + "@" + ver }
	return "pkg:" + eco + "/" + name
}
func toPURLs(eco string, specs []string) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs { if p := formatPURL(eco, s); p != "" { out = append(out, p) } }
	return out
}
func isContainerExec(toolName, targetDir string, explicitDir bool) bool {
	if low := strings.ToLower(strings.TrimSpace(toolName)); low == "exec" || low == "slot_exec" || strings.HasPrefix(low, "mcp_") { return true }
	if explicitDir && (strings.HasPrefix(targetDir, "/workspaces/") || strings.HasPrefix(targetDir, "/projects/")) { _, err := os.Stat(targetDir); return err != nil }
	return false
}
func splitShellSegments(raw string) [][]string {
	var segs [][]string; var cur []string; var buf strings.Builder; var q rune
	flush := func(seg bool) {
		if buf.Len() > 0 { cur = append(cur, buf.String()); buf.Reset() }
		if seg && len(cur) > 0 { segs, cur = append(segs, cur), nil }
	}
	for i, r := 0, []rune(raw); i < len(r); i++ {
		if q != 0 { if r[i] == q { q = 0 } else { buf.WriteRune(r[i]) } } else if r[i] == '\'' || r[i] == '"' { q = r[i] } else if r[i] == ' ' || r[i] == '\t' { flush(false) } else if r[i] == ';' || r[i] == '\n' { flush(true) } else if r[i] == '&' || r[i] == '|' {
			if i+1 < len(r) && r[i+1] == r[i] { i++ }; flush(true)
		} else { buf.WriteRune(r[i]) }
	}
	flush(true); return segs
}
func normBin(tok string) string {
	t := strings.ToLower(filepath.Base(strings.Trim(tok, `"'`)))
	for _, ext := range []string{".exe", ".cmd", ".bat"} { t = strings.TrimSuffix(t, ext) }
	return t
}
func resolveSubDir(base, sub string) string {
	if filepath.IsAbs(sub) || strings.HasPrefix(sub, "/") || base == "" { return sub }
	return filepath.Join(base, sub)
}
