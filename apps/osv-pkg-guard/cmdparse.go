package main

import (
	"path"
	"regexp"
	"strings"
)

type pkgSpec struct{ Ecosystem, Name, Version string }
type parsedCommand struct {
	Packages      []pkgSpec
	WholeProject  bool
	TargetDirs    []string
	Ecosystems    []string
	ExplicitFiles []string
}

var (
	segSplitRe  = regexp.MustCompile(`&&|\|\||[;\n|]`)
	tokRe       = regexp.MustCompile(`"([^"\\]*(?:\\.[^"\\]*)*)"|'([^']*)'|(\S+)`)
	quotedStrRe = regexp.MustCompile(`"([^"]+)"|'([^']+)'`)
	exactVerRe  = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.-]+)?$`)
	mgrSpecs    = strings.Split("npm,pnpm|npm|--registry --tag --filter -p --package|--prefix -C --cwd --dir|install i add|install i ci|;yarn|npm|--registry --tag --filter|--prefix -C --cwd|add|install|bare;bun|npm|--registry --tag --filter|--prefix -C --cwd|add|install i|;npx,bunx|npm|-p --package --prefix -c||||single;pip,pip3|PyPI|-c --constraint -t --target -i --index-url --extra-index-url --python||install||pip;uv|PyPI|--group --python -p --with --from|--directory -C --project|add|sync|;uvx|PyPI|--from --with --python -p||||single;pipx|PyPI|--python --spec --index-url --pip-args||install run||single;poetry|PyPI|--group -G|--directory -C|add|install|;cargo|crates.io|--features -F --version --target --profile --root --path --git|--manifest-path|add install|build fetch update|;composer|Packagist||-d --working-dir|require|install|;go|Go|||get install||", ";")
)

func inFields(list, target string) bool { return strings.Contains(" "+list+" ", " "+target+" ") }
func normCmd(s string) string {
	s = strings.ToLower(path.Base(strings.ReplaceAll(s, "\\", "/")))
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(s, ".exe"), ".cmd"), ".bat")
}
func toSlice(v any) []any { s, _ := v.([]any); return s }
func strVal(v any) string { s, _ := v.(string); return s }
func parseCommand(params map[string]any) parsedCommand {
	var segs [][]string
	if args, _ := params["args"].(map[string]any); args != nil {
		for _, k := range []string{"command", "cmd", "CommandLine", "command_line"} {
			if s := strings.TrimSpace(strVal(args[k])); s != "" {
				for _, part := range segSplitRe.Split(s, -1) {
					var cur []string
					for _, m := range tokRe.FindAllStringSubmatch(part, -1) {
						cur = append(cur, firstStr(m[1], firstStr(m[2], m[3])))
					}
					if len(cur) > 0 {
						segs = append(segs, cur)
					}
				}
				break
			}
		}
	}
	if toks := toSlice(params["tokens"]); len(segs) == 0 && len(toks) > 0 {
		segs = [][]string{{}}
		for _, item := range toks {
			if s := strVal(item); s != "" {
				segs[0] = append(segs[0], s)
			}
		}
	}
	var res parsedCommand
	seen, seenEco, curDir := map[pkgSpec]bool{}, map[string]bool{}, ""
	for _, seg := range segs {
		for len(seg) > 0 && ((strings.Contains(seg[0], "=") && !strings.HasPrefix(seg[0], "-") && !strings.HasPrefix(seg[0], "/")) || inFields("env sudo command", normCmd(seg[0]))) {
			b := normCmd(seg[0])
			if seg = seg[1:]; inFields("env sudo command", b) {
				for ; len(seg) > 0 && strings.HasPrefix(seg[0], "-"); seg = seg[1:] {
					if b == "command" && (seg[0] == "-v" || seg[0] == "-V") {
						seg = nil
						break
					}
				}
			}
		}
		if len(seg) == 0 {
			continue
		}
		if cmd := normCmd(seg[0]); cmd == "cd" && len(seg) >= 2 {
			curDir, res.TargetDirs = seg[1], append(res.TargetDirs, seg[1])
		} else if pkgs, whole, dir, eco, files := parseSegment(cmd, seg[1:]); whole || len(pkgs) > 0 || dir != "" {
			if d := firstStr(dir, curDir); d != "" {
				res.TargetDirs = append(res.TargetDirs, d)
			}
			res.WholeProject = res.WholeProject || whole
			if whole && eco != "" && len(files) == 0 && !seenEco[eco] {
				seenEco[eco], res.Ecosystems = true, append(res.Ecosystems, eco)
			}
			res.ExplicitFiles = append(res.ExplicitFiles, files...)
			for _, p := range pkgs {
				if !seen[p] {
					seen[p], res.Packages = true, append(res.Packages, p)
				}
			}
		}
	}
	return res
}
func parseSegment(cmd string, args []string) ([]pkgSpec, bool, string, string, []string) {
	if inFields("python python3 py", cmd) {
		for i, a := range args {
			if a == "-m" && i+1 < len(args) && normCmd(args[i+1]) == "pip" {
				return parseSegment("pip", args[i+2:])
			} else if !strings.HasPrefix(a, "-") {
				return nil, false, "", "", nil
			}
		}
	} else if cmd == "go" && len(args) >= 2 && args[0] == "mod" && inFields("tidy download", args[1]) {
		return nil, true, "", "Go", nil
	}
	var r []string
	for _, line := range mgrSpecs {
		if f := strings.Split(line, "|"); strings.Contains(","+f[0]+",", ","+cmd+",") {
			r = f
		}
	}
	if len(r) < 7 {
		return nil, false, "", "", nil
	}
	var pos, files []string
	dir, pipWhole := "", false
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		if !strings.HasPrefix(args[i], "-") {
			pos = append(pos, args[i])
		} else if k, v, hasEq := strings.Cut(args[i], "="); (r[6] == "pip" && inFields("-r --requirement -e --editable", k)) || inFields(r[2], k) || inFields(r[3], k) {
			isReq := r[6] == "pip" && inFields("-r --requirement", k)
			pipWhole = pipWhole || isReq || (r[6] == "pip" && inFields("-e --editable", k))
			if !hasEq && i+1 < len(args) {
				i, v = i+1, args[i+1]
			}
			if isReq && v != "" {
				files = append(files, v)
			}
			if inFields(r[3], k) {
				dir = v
			}
		}
	}
	if cmd == "cargo" && dir != "" {
		dir = path.Dir(strings.ReplaceAll(dir, "\\", "/"))
	}
	if cmd == "pnpm" && len(pos) > 0 && pos[0] == "dlx" {
		if spec := flagVal(args, "-p", "--package"); spec != "" {
			if p, ok := parsePkgSpec("npm", spec); ok {
				return []pkgSpec{p}, false, dir, "npm", nil
			}
		}
		if len(pos) >= 2 {
			if p, ok := parsePkgSpec("npm", pos[1]); ok {
				return []pkgSpec{p}, false, dir, "npm", nil
			}
		}
		return nil, false, dir, "npm", nil
	} else if cmd == "uv" && len(pos) > 0 && pos[0] == "pip" {
		pkgs, whole, _, eco, f := parseSegment("pip", args[1:])
		return pkgs, whole, dir, eco, f
	} else if cmd == "uv" && len(pos) >= 2 && pos[0] == "tool" && pos[1] == "run" {
		if from := flagVal(args, "--from"); from != "" {
			if p, ok := parsePkgSpec("PyPI", from); ok {
				return []pkgSpec{p}, false, dir, "PyPI", nil
			}
		}
		if len(pos) >= 3 {
			if p, ok := parsePkgSpec("PyPI", pos[2]); ok {
				return []pkgSpec{p}, false, dir, "PyPI", nil
			}
		}
		return nil, false, dir, "PyPI", nil
	} else if cmd == "pipx" && len(pos) > 0 && inFields("run install", pos[0]) {
		if spec := flagVal(args, "--spec"); spec != "" {
			if p, ok := parsePkgSpec("PyPI", spec); ok {
				return []pkgSpec{p}, false, dir, "PyPI", nil
			}
		}
		if len(pos) >= 2 {
			if p, ok := parsePkgSpec("PyPI", pos[1]); ok {
				return []pkgSpec{p}, false, dir, "PyPI", nil
			}
		}
		return nil, false, dir, "PyPI", nil
	} else if r[6] == "single" && len(pos) > 0 {
		if p, ok := parsePkgSpec(r[1], pos[0]); ok {
			return []pkgSpec{p}, false, dir, r[1], nil
		}
	} else if len(pos) == 0 {
		return nil, r[6] == "bare", dir, r[1], nil
	} else if inFields(r[5], pos[0]) && (len(pos) == 1 || !inFields(r[4], pos[0])) {
		return nil, true, dir, r[1], files
	} else if inFields(r[4], pos[0]) {
		var pkgs []pkgSpec
		for _, t := range pos[1:] {
			if r[6] == "pip" && (t == "." || strings.HasPrefix(t, "./") || strings.HasPrefix(t, "../") || strings.HasPrefix(t, "/")) {
				pipWhole = true
			} else if p, ok := parsePkgSpec(r[1], t); ok {
				pkgs = append(pkgs, p)
			}
		}
		return pkgs, len(pkgs) == 0 && (pipWhole || inFields(r[5], pos[0])), dir, r[1], files
	}
	return nil, false, dir, r[1], nil
}
func parsePkgSpec(eco, raw string) (pkgSpec, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") || s == "." || s == "./..." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return pkgSpec{}, false
	}
	name, ver := s, ""
	if eco == "PyPI" {
		if n, v, ok := strings.Cut(s, "=="); ok {
			name, ver = n, strings.Split(v, ",")[0]
		} else if i := strings.IndexAny(s, ">=<!~@"); i > 0 {
			name = s[:i]
		}
		name, _, _ = strings.Cut(name, "[")
	} else if eco == "Packagist" {
		if name, ver, _ = strings.Cut(s, ":"); strings.ContainsAny(ver, "^~><=*| ") {
			ver = ""
		}
	} else if idx := strings.LastIndex(s, "@"); idx > 0 {
		if name, ver = s[:idx], s[idx+1:]; inFields("latest next canary beta alpha none upgrade patch", ver) {
			ver = ""
		}
	}
	return pkgSpec{eco, strings.TrimSpace(name), strings.TrimSpace(ver)}, strings.TrimSpace(name) != ""
}
func parseActionPkgSpec(raw string) (pkgSpec, bool) {
	if eco, rest, ok := strings.Cut(strings.TrimSpace(raw), ":"); ok && eco != "" && rest != "" {
		return parsePkgSpec(firstStr(map[string]string{"npm": "npm", "pypi": "PyPI", "crates.io": "crates.io", "cargo": "crates.io", "packagist": "Packagist", "composer": "Packagist", "go": "Go", "golang": "Go"}[strings.ToLower(eco)], eco), rest)
	}
	return pkgSpec{}, false
}

func flagVal(args []string, names ...string) string {
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		k, v, hasEq := strings.Cut(args[i], "=")
		for _, n := range names {
			if k == n {
				if hasEq {
					return v
				} else if i+1 < len(args) {
					return args[i+1]
				}
			}
		}
	}
	return ""
}
