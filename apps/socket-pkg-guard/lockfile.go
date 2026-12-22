package main

import ("encoding/json"; "os"; "path/filepath"; "regexp"; "strings")

var (
	ecoLockfiles     = map[string][]string{"npm": {"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"}, "pypi": {"uv.lock", "poetry.lock", "requirements.txt"}, "cargo": {"Cargo.lock"}, "composer": {"composer.lock"}, "golang": {"go.sum"}}
	ecoManifests     = map[string]string{"npm": "package.json", "pypi": "pyproject.toml", "cargo": "Cargo.toml", "composer": "composer.json", "golang": "go.mod"}
	trailingCommaRe  = regexp.MustCompile(`,(\s*[}\]])`)
	allLockfileNames = []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "uv.lock", "poetry.lock", "requirements.txt", "Cargo.lock", "composer.lock", "go.sum"}
)
func fileExists(p string) bool { st, err := os.Stat(p); return err == nil && !st.IsDir() }
func findProjectFile(dir, eco, explicitFile string) (string, bool) {
	if explicitFile != "" { p := resolveSubDir(dir, explicitFile); return p, fileExists(p) }
	for _, name := range ecoLockfiles[eco] { if p := filepath.Join(dir, name); fileExists(p) { return p, true } }
	if mf := ecoManifests[eco]; mf != "" && fileExists(filepath.Join(dir, mf)) { return filepath.Join(dir, mf), false }
	return "", false
}
func discoverLockfiles(target string) []string {
	st, err := os.Stat(target); if err != nil { return nil }
	if !st.IsDir() { return []string{target} }
	var out []string
	for _, name := range allLockfileNames { if p := filepath.Join(target, name); fileExists(p) { out = append(out, p) } }
	return out
}
func parseLockfileOrManifest(path string, data []byte) []string {
	var out []string
	switch filepath.Base(path) {
	case "package-lock.json":
		var doc struct{ Packages map[string]struct{ Version string } `json:"packages"` }
		if json.Unmarshal(data, &doc) == nil {
			for k, v := range doc.Packages { if idx := strings.LastIndex(k, "node_modules/"); idx >= 0 && v.Version != "" { out = append(out, formatPURL("npm", k[idx+len("node_modules/"):]+"@"+v.Version)) } }
		}
	case "pnpm-lock.yaml":
		inPkgs := false
		for _, raw := range strings.Split(string(data), "\n") {
			if trim := strings.TrimSpace(raw); !strings.HasPrefix(raw, " ") && !strings.HasPrefix(raw, "\t") { inPkgs = trim == "packages:" } else if inPkgs && strings.HasSuffix(trim, ":") && !strings.HasPrefix(raw, "    ") {
				if k := strings.SplitN(strings.TrimPrefix(strings.Trim(strings.TrimSuffix(trim, ":"), `"'`), "/"), "(", 2)[0]; strings.Contains(k, "@") { out = append(out, formatPURL("npm", k)) }
			}
		}
	case "yarn.lock":
		var cur string
		for _, raw := range strings.Split(string(data), "\n") {
			if trim := strings.TrimSpace(raw); !strings.HasPrefix(raw, " ") && strings.HasSuffix(trim, ":") && !strings.HasPrefix(trim, "#") {
				if hdr := strings.Trim(strings.TrimSpace(strings.Split(strings.TrimSuffix(trim, ":"), ",")[0]), `"'`); strings.LastIndex(hdr, "@") > 0 { cur = hdr[:strings.LastIndex(hdr, "@")] }
			} else if cur != "" && (strings.HasPrefix(trim, "version ") || strings.HasPrefix(trim, "version:")) {
				if v := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trim, "version:"), "version ")), `"'`); v != "" { out, cur = append(out, formatPURL("npm", cur+"@"+v)), "" }
			}
		}
	case "bun.lock":
		var doc struct{ Packages map[string][]json.RawMessage `json:"packages"` }
		if json.Unmarshal(trailingCommaRe.ReplaceAll(data, []byte("$1")), &doc) == nil {
			for _, arr := range doc.Packages { var spec string; if len(arr) > 0 && json.Unmarshal(arr[0], &spec) == nil && spec != "" { out = append(out, formatPURL("npm", spec)) } }
		}
	case "uv.lock", "poetry.lock", "Cargo.lock":
		eco := map[bool]string{true: "cargo", false: "pypi"}[filepath.Base(path) == "Cargo.lock"]
		var name, ver string
		for _, raw := range append(strings.Split(string(data), "\n"), "[[package]]") {
			if line := strings.TrimSpace(raw); line == "[[package]]" {
				if name != "" && ver != "" { out = append(out, formatPURL(eco, name+"@"+ver)) }
				name, ver = "", ""
			} else if strings.HasPrefix(line, "name") && strings.Contains(line, "=") { name = strings.Trim(strings.TrimSpace(strings.SplitN(line, "=", 2)[1]), `"'`) } else if strings.HasPrefix(line, "version") && strings.Contains(line, "=") { ver = strings.Trim(strings.TrimSpace(strings.SplitN(line, "=", 2)[1]), `"'`) }
		}
	case "composer.lock":
		var doc struct{ Packages []struct{ Name, Version string } `json:"packages"`; PackagesDev []struct{ Name, Version string } `json:"packages-dev"` }
		if json.Unmarshal(data, &doc) == nil {
			for _, p := range append(doc.Packages, doc.PackagesDev...) { if p.Name != "" && p.Version != "" { out = append(out, formatPURL("composer", p.Name+":"+p.Version)) } }
		}
	case "go.sum":
		for _, raw := range strings.Split(string(data), "\n") { if f := strings.Fields(raw); len(f) >= 2 { out = append(out, formatPURL("golang", f[0]+"@"+strings.TrimSuffix(f[1], "/go.mod"))) } }
	case "package.json":
		var doc struct{ Deps map[string]string `json:"dependencies"`; Dev map[string]string `json:"devDependencies"` }
		if json.Unmarshal(data, &doc) == nil {
			for _, m := range []map[string]string{doc.Deps, doc.Dev} { for k, v := range m { out = append(out, formatPURL("npm", k+"@"+v)) } }
		}
	case "Cargo.toml":
		inDep := false
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(strings.SplitN(raw, "#", 2)[0])
			if strings.HasPrefix(line, "[") { inDep = line == "[dependencies]" || line == "[dev-dependencies]" || line == "[build-dependencies]" } else if inDep && strings.Contains(line, "=") {
				parts := strings.SplitN(line, "=", 2); k, v := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
				if strings.HasPrefix(v, `"`) || strings.HasPrefix(v, `'`) { out = append(out, formatPURL("cargo", k+"@"+strings.TrimLeft(strings.Trim(v, `"'`), "^~="))) } else if idx := strings.Index(v, "version"); idx >= 0 {
					if eq := strings.Index(v[idx:], "="); eq >= 0 { vv := strings.SplitN(strings.TrimSpace(v[idx+eq+1:]), ",", 2)[0]; out = append(out, formatPURL("cargo", k+"@"+strings.TrimLeft(strings.Trim(strings.TrimRight(vv, "}"), ` "'`), "^~="))) }
				}
			}
		}
	case "pyproject.toml":
		inDeps := false
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(strings.SplitN(raw, "#", 2)[0])
			if strings.HasPrefix(line, "dependencies") && strings.Contains(line, "[") { inDeps = true; line = line[strings.Index(line, "[")+1:] }
			if inDeps {
				for _, part := range strings.Split(strings.SplitN(line, "]", 2)[0], ",") { if sp := strings.Trim(strings.TrimSpace(part), `"'`); sp != "" { out = append(out, formatPURL("pypi", sp)) } }
				if strings.Contains(line, "]") { inDeps = false }
			}
		}
	case "go.mod":
		inReq := false
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(strings.SplitN(raw, "//", 2)[0])
			if strings.HasPrefix(line, "require (") { inReq = true } else if inReq && line == ")" { inReq = false } else if strings.HasPrefix(line, "require ") {
				if f := strings.Fields(strings.TrimPrefix(line, "require ")); len(f) >= 2 { out = append(out, formatPURL("golang", f[0]+"@"+f[1])) }
			} else if inReq { if f := strings.Fields(line); len(f) >= 2 { out = append(out, formatPURL("golang", f[0]+"@"+f[1])) } }
		}
	case "composer.json":
		var doc struct{ Req map[string]string `json:"require"`; Dev map[string]string `json:"require-dev"` }
		if json.Unmarshal(data, &doc) == nil {
			for _, m := range []map[string]string{doc.Req, doc.Dev} { for k, v := range m { if k != "php" && !strings.HasPrefix(k, "ext-") && !strings.HasPrefix(k, "lib-") { out = append(out, formatPURL("composer", k+":"+v)) } } }
		}
	default:
		if base := strings.ToLower(filepath.Base(path)); strings.HasSuffix(base, ".txt") || strings.Contains(base, "requirements") {
			for _, raw := range strings.Split(string(data), "\n") { if line := strings.TrimSpace(strings.SplitN(raw, "#", 2)[0]); line != "" && !strings.HasPrefix(line, "-") { out = append(out, formatPURL("pypi", line)) } }
		}
	}
	seen, res := make(map[string]bool, len(out)), make([]string, 0, len(out))
	for _, it := range out { if it != "" && !seen[it] { seen[it], res = true, append(res, it) } }
	return res
}
