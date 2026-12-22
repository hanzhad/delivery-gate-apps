package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func splitLines(raw []byte) []string {
	return strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
}
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func dedupPkgs(pkgs []pkgSpec) []pkgSpec {
	seen, out := make(map[pkgSpec]bool, len(pkgs)), make([]pkgSpec, 0, len(pkgs))
	for _, p := range pkgs {
		if p.Name != "" && !seen[p] {
			seen[p], out = true, append(out, p)
		}
	}
	return out
}
func parseLockfile(path string) ([]pkgSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch base := filepath.Base(path); {
	case base == "package-lock.json":
		return parsePackageLockJSON(raw)
	case base == "pnpm-lock.yaml":
		return parsePnpmLock(raw)
	case base == "yarn.lock":
		return parseYarnLock(raw)
	case base == "bun.lock":
		return parseBunLock(raw)
	case base == "uv.lock" || base == "poetry.lock":
		return parseTOMLPackages(raw, "PyPI"), nil
	case base == "Cargo.lock":
		return parseTOMLPackages(raw, "crates.io"), nil
	case base == "composer.lock":
		var doc struct {
			Packages    []struct{ Name, Version string } `json:"packages"`
			PackagesDev []struct{ Name, Version string } `json:"packages-dev"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		var pkgs []pkgSpec
		for _, p := range append(doc.Packages, doc.PackagesDev...) {
			pkgs = append(pkgs, pkgSpec{Ecosystem: "Packagist", Name: p.Name, Version: p.Version})
		}
		return dedupPkgs(pkgs), nil
	case base == "go.sum":
		var pkgs []pkgSpec
		for _, line := range splitLines(raw) {
			if f := strings.Fields(line); len(f) >= 2 {
				pkgs = append(pkgs, pkgSpec{Ecosystem: "Go", Name: f[0], Version: strings.TrimSuffix(f[1], "/go.mod")})
			}
		}
		return dedupPkgs(pkgs), nil
	case base == "requirements.txt" || strings.HasSuffix(base, ".txt"):
		var pkgs []pkgSpec
		for _, line := range splitLines(raw) {
			line, _, _ = strings.Cut(line, "#")
			line, _, _ = strings.Cut(strings.TrimSpace(line), ";")
			if p, ok := parsePkgSpec("PyPI", line); ok {
				pkgs = append(pkgs, p)
			}
		}
		return dedupPkgs(pkgs), nil
	default:
		return nil, fmt.Errorf("unsupported lockfile: %s", base)
	}
}
func discoverProjectPackages(dir, ecosystem string) ([]pkgSpec, bool, error) {
	for _, name := range map[string][]string{
		"npm":       {"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"},
		"PyPI":      {"uv.lock", "poetry.lock", "requirements.txt"},
		"crates.io": {"Cargo.lock"},
		"Packagist": {"composer.lock"},
		"Go":        {"go.sum"},
	}[ecosystem] {
		if p := filepath.Join(dir, name); func() bool { i, e := os.Stat(p); return e == nil && !i.IsDir() }() {
			pkgs, err := parseLockfile(p)
			return pkgs, true, err
		}
	}
	manifest := map[string]string{"npm": "package.json", "PyPI": "pyproject.toml", "crates.io": "Cargo.toml", "Packagist": "composer.json", "Go": "go.mod"}[ecosystem]
	if p := filepath.Join(dir, manifest); manifest != "" {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			pkgs, err := parseManifest(p, ecosystem)
			return pkgs, false, err
		}
	}
	return nil, false, nil
}
func parsePackageLockJSON(raw []byte) ([]pkgSpec, error) {
	var doc struct {
		Packages     map[string]struct{ Version string } `json:"packages"`
		Dependencies map[string]struct{ Version string } `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var pkgs []pkgSpec
	if len(doc.Packages) > 0 {
		for _, k := range sortedKeys(doc.Packages) {
			if idx := strings.LastIndex(k, "node_modules/"); k != "" && idx >= 0 {
				pkgs = append(pkgs, pkgSpec{Ecosystem: "npm", Name: k[idx+len("node_modules/"):], Version: doc.Packages[k].Version})
			}
		}
	} else {
		for _, k := range sortedKeys(doc.Dependencies) {
			pkgs = append(pkgs, pkgSpec{Ecosystem: "npm", Name: k, Version: doc.Dependencies[k].Version})
		}
	}
	return dedupPkgs(pkgs), nil
}
func parsePnpmLock(raw []byte) ([]pkgSpec, error) {
	inPkgs, sawHeader := false, false
	var pkgs []pkgSpec
	for _, line := range splitLines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if indent := len(line) - len(strings.TrimLeft(line, " \t")); indent == 0 {
			inPkgs, sawHeader = trimmed == "packages:", sawHeader || strings.Contains(trimmed, ":")
		} else if inPkgs && indent == 2 && strings.HasSuffix(trimmed, ":") {
			key := strings.TrimPrefix(strings.Trim(strings.TrimSuffix(trimmed, ":"), `"'`), "/")
			key, _, _ = strings.Cut(key, "(")
			if idx := strings.LastIndex(key, "@"); idx > 0 {
				pkgs = append(pkgs, pkgSpec{Ecosystem: "npm", Name: key[:idx], Version: key[idx+1:]})
			}
		}
	}
	if len(strings.TrimSpace(string(raw))) > 0 && !sawHeader {
		return nil, fmt.Errorf("invalid pnpm-lock.yaml")
	}
	return dedupPkgs(pkgs), nil
}
func parseYarnLock(raw []byte) ([]pkgSpec, error) {
	var pkgs []pkgSpec
	curName := ""
	for _, line := range splitLines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if indent := len(line) - len(strings.TrimLeft(line, " \t")); indent == 0 && strings.HasSuffix(trimmed, ":") {
			header := strings.TrimSpace(strings.TrimSuffix(trimmed, ":"))
			first, _, _ := strings.Cut(header, ",")
			first = strings.Trim(strings.TrimSpace(first), `"'`)
			if idx := strings.Index(first[min(1, len(first)):], "@"); header != "__metadata" && len(first) > 1 && idx >= 0 {
				curName = first[:idx+1]
			} else {
				curName = ""
			}
		} else if indent > 0 && curName != "" {
			if rest, ok := strings.CutPrefix(trimmed, "version:"); ok {
				pkgs, curName = append(pkgs, pkgSpec{Ecosystem: "npm", Name: curName, Version: strings.Trim(strings.TrimSpace(rest), `"'`)}), ""
			} else if rest, ok := strings.CutPrefix(trimmed, "version "); ok {
				pkgs, curName = append(pkgs, pkgSpec{Ecosystem: "npm", Name: curName, Version: strings.Trim(strings.TrimSpace(rest), `"'`)}), ""
			}
		}
	}
	return dedupPkgs(pkgs), nil
}
func stripJSONC(src []byte) []byte {
	var clean []byte
	inStr, esc := false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inStr {
			clean, esc, inStr = append(clean, c), !esc && c == '\\', !(c == '"' && !esc)
		} else if c == '"' {
			inStr, clean = true, append(clean, c)
		} else if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i += 2; i < len(src) && src[i] != '\n'; i++ {
			}
			if i < len(src) {
				clean = append(clean, '\n')
			}
		} else if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			for i += 2; i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/'); i++ {
			}
			i++
		} else {
			clean = append(clean, c)
		}
	}
	out := make([]byte, 0, len(clean))
	inStr, esc = false, false
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if inStr {
			out, esc, inStr = append(out, c), !esc && c == '\\', !(c == '"' && !esc)
		} else if c == '"' {
			inStr, out = true, append(out, c)
		} else if c == ',' {
			j := i + 1
			for j < len(clean) && strings.ContainsRune(" \t\r\n", rune(clean[j])) {
				j++
			}
			if j >= len(clean) || (clean[j] != '}' && clean[j] != ']') {
				out = append(out, c)
			}
		} else {
			out = append(out, c)
		}
	}
	return out
}
func parseBunLock(raw []byte) ([]pkgSpec, error) {
	var doc struct {
		Packages map[string][]json.RawMessage `json:"packages"`
	}
	if err := json.Unmarshal(stripJSONC(raw), &doc); err != nil {
		return nil, err
	}
	var pkgs []pkgSpec
	for _, k := range sortedKeys(doc.Packages) {
		var spec string
		if arr := doc.Packages[k]; len(arr) > 0 && json.Unmarshal(arr[0], &spec) == nil {
			name, ver := k, ""
			if idx := strings.LastIndex(spec, "@"); idx > 0 {
				name, ver = spec[:idx], spec[idx+1:]
			}
			pkgs = append(pkgs, pkgSpec{Ecosystem: "npm", Name: name, Version: ver})
		}
	}
	return dedupPkgs(pkgs), nil
}
func parseTOMLPackages(raw []byte, eco string) []pkgSpec {
	var pkgs []pkgSpec
	inPkg, name, ver := false, "", ""
	flush := func() {
		if inPkg && name != "" {
			pkgs = append(pkgs, pkgSpec{Ecosystem: eco, Name: name, Version: ver})
		}
		name, ver = "", ""
	}
	for _, line := range splitLines(raw) {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") {
			flush()
			inPkg = trimmed == "[[package]]"
		} else if inPkg {
			if k, v, ok := strings.Cut(trimmed, "="); ok {
				k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
				if k == "name" {
					name = v
				} else if k == "version" {
					ver = v
				}
			}
		}
	}
	flush()
	return dedupPkgs(pkgs)
}
func parseManifest(path, eco string) ([]pkgSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch filepath.Base(path) {
	case "package.json":
		var doc struct {
			Dependencies, DevDependencies, OptionalDependencies, PeerDependencies map[string]string
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		return collectManifestMap("npm", false, doc.Dependencies, doc.DevDependencies, doc.OptionalDependencies, doc.PeerDependencies), nil
	case "composer.json":
		var doc struct {
			Require    map[string]string `json:"require"`
			RequireDev map[string]string `json:"require-dev"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		return collectManifestMap("Packagist", true, doc.Require, doc.RequireDev), nil
	case "pyproject.toml":
		return parsePyprojectTOML(raw), nil
	case "Cargo.toml":
		return parseCargoTOML(raw), nil
	case "go.mod":
		return parseGoMod(raw), nil
	default:
		return nil, fmt.Errorf("unsupported manifest for %s: %s", eco, filepath.Base(path))
	}
}
func collectManifestMap(eco string, requireSlash bool, maps ...map[string]string) []pkgSpec {
	var pkgs []pkgSpec
	for _, m := range maps {
		for _, name := range sortedKeys(m) {
			if requireSlash && (name == "php" || strings.HasPrefix(name, "ext-") || !strings.Contains(name, "/")) {
				continue
			}
			ver := ""
			if s := strings.TrimSpace(m[name]); exactVerRe.MatchString(s) {
				ver = s
			}
			pkgs = append(pkgs, pkgSpec{Ecosystem: eco, Name: name, Version: ver})
		}
	}
	return dedupPkgs(pkgs)
}
func parsePyprojectTOML(raw []byte) []pkgSpec {
	inProject, inDeps := false, false
	var pkgs []pkgSpec
	addQuoted := func(s string) {
		for _, m := range quotedStrRe.FindAllStringSubmatch(s, -1) {
			if item, _, _ := strings.Cut(firstStr(m[1], m[2]), ";"); item != "" {
				if p, ok := parsePkgSpec("PyPI", item); ok {
					pkgs = append(pkgs, p)
				}
			}
		}
	}
	for _, line := range splitLines(raw) {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") {
			inProject, inDeps = trimmed == "[project]", false
		} else if inProject && !inDeps {
			if k, v, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(k) == "dependencies" {
				addQuoted(v)
				inDeps = strings.Contains(v, "[") && !strings.Contains(v, "]")
			}
		} else if inDeps {
			addQuoted(trimmed)
			inDeps = !strings.Contains(trimmed, "]")
		}
	}
	return dedupPkgs(pkgs)
}
func parseCargoTOML(raw []byte) []pkgSpec {
	inDeps := false
	var pkgs []pkgSpec
	for _, line := range splitLines(raw) {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") {
			sec := strings.Trim(trimmed, "[] ")
			inDeps = inFields("dependencies dev-dependencies build-dependencies", sec) || strings.HasSuffix(sec, ".dependencies")
		} else if inDeps {
			if k, _, ok := strings.Cut(trimmed, "="); ok {
				pkgs = append(pkgs, pkgSpec{Ecosystem: "crates.io", Name: strings.Trim(strings.TrimSpace(k), `"'`)})
			}
		}
	}
	return dedupPkgs(pkgs)
}
func parseGoMod(raw []byte) []pkgSpec {
	inReq := false
	var pkgs []pkgSpec
	for _, line := range splitLines(raw) {
		line, _, _ = strings.Cut(line, "//")
		if trimmed := strings.TrimSpace(line); inReq {
			if trimmed == ")" {
				inReq = false
			} else if f := strings.Fields(trimmed); len(f) >= 2 {
				pkgs = append(pkgs, pkgSpec{Ecosystem: "Go", Name: f[0], Version: f[1]})
			}
		} else if f := strings.Fields(trimmed); len(f) >= 2 && f[0] == "require" {
			if f[1] == "(" {
				inReq = true
			} else if len(f) >= 3 {
				pkgs = append(pkgs, pkgSpec{Ecosystem: "Go", Name: f[1], Version: f[2]})
			}
		}
	}
	return dedupPkgs(pkgs)
}
