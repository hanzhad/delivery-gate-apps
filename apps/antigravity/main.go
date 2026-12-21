package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	staticBundleFiles = []string{
		"plugin.json",
		"rules/AGENTS.md",
		"assets/logo.svg",
		"skills/project-onboarding/SKILL.md",
		"skills/slot-delivery/SKILL.md",
	}
	renderedFiles    = []string{"mcp_config.json", "hooks.json"}
	legacyPruneDirs  = []string{"core", "adapters", "hooks", "mcp"}
	legacyPruneFiles = []string{"skills/slot-delivery/scripts/" + "deliv" + "er.py"}
	managedPrefix    = "<!-- delivery-gate:managed"
	appIdentRe       = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	frontmatterRe    = regexp.MustCompile(`(?s)^---\r?\n.*?\r?\n---\r?\n?`)
)

func permErr(format string, args ...any) error {
	return sdk.NewError(sdk.ErrCodePermissionDenied, fmt.Sprintf(format, args...), nil)
}

func isWindows(osName string) bool {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "windows", "nt", "win32", "windows-amd64":
		return true
	case "linux", "darwin", "macos", "posix", "linux-amd64", "darwin-arm64":
		return false
	}
	return runtime.GOOS == "windows"
}

func isPathLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func assertNoLinks(path string) error {
	for cur := filepath.Clean(path); ; cur = filepath.Dir(cur) {
		if isPathLink(cur) {
			return permErr("symlink disallowed: %s", cur)
		}
		if filepath.Dir(cur) == cur {
			return nil
		}
	}
}

func expandHome(raw string) string {
	s := strings.TrimSpace(raw)
	home, _ := os.UserHomeDir()
	if home == "" || !strings.HasPrefix(s, "~") {
		return s
	}
	if s == "~" {
		return home
	}
	if s[1] == '/' || s[1] == '\\' {
		return filepath.Join(home, s[2:])
	}
	return s
}

func resolveTargetAndBundle(params map[string]any) (string, string, error) {
	target, err := targetDir(params)
	if err != nil {
		return "", "", err
	}
	bundle, err := bundleDir()
	return target, bundle, err
}

func bundleDir() (string, error) {
	cands := []string{"bundle"}
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "bundle"))
	}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, filepath.Join(wd, "bundle"), filepath.Join(wd, "apps", "antigravity", "bundle"))
	}
	for _, c := range cands {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return c, nil
		}
	}
	return "", sdk.NewError(sdk.ErrCodeNotFound, "antigravity bundle directory not found", nil)
}

func resolveDGHome(env map[string]string) string {
	for _, v := range []string{env["home_dir"], os.Getenv("DELIVERY_GATE_HOME")} {
		if s := strings.TrimSpace(v); s != "" {
			return expandHome(s)
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".delivery-gate")
}

func resolveBins(params map[string]any, env map[string]string) (string, string) {
	osName, _ := params["os_name"].(string)
	ext := ""
	if isWindows(osName) {
		ext = ".exe"
	}
	dgBin, _ := params["delivery_gate_bin"].(string)
	if dgBin = strings.TrimSpace(dgBin); dgBin == "" {
		dgBin = filepath.Join(resolveDGHome(env), "bin", "delivery-gate"+ext)
	}
	guardBin, _ := params["guard_bin"].(string)
	if guardBin = strings.TrimSpace(guardBin); guardBin == "" {
		if exe, err := os.Executable(); err == nil {
			cand := filepath.Join(filepath.Dir(exe), "guard"+ext)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				guardBin = cand
			}
		}
		if guardBin == "" {
			guardBin = filepath.Join(resolveDGHome(env), "apps", "antigravity", "guard"+ext)
		}
	}
	return dgBin, guardBin
}

func binExists(ref string) bool {
	if ref == "" {
		return false
	}
	p := expandHome(ref)
	if !isPathLink(p) {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return true
		}
	}
	if strings.ContainsAny(ref, `/\`) {
		return false
	}
	_, err := exec.LookPath(ref)
	return err == nil
}

func readJSONMap(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	return doc, json.Unmarshal(raw, &doc)
}

func renderConfigs(bundle, dgBin, guardBin string) (map[string][]byte, error) {
	mcpDoc, err := readJSONMap(filepath.Join(bundle, "mcp_config.json"))
	if err != nil {
		return nil, err
	}
	if servers, ok := mcpDoc["mcpServers"].(map[string]any); ok {
		for _, v := range servers {
			if srv, ok := v.(map[string]any); ok {
				srv["command"] = dgBin
			}
		}
	}
	hooksDoc, err := readJSONMap(filepath.Join(bundle, "hooks.json"))
	if err != nil {
		return nil, err
	}
	cmd := guardBin
	if strings.Contains(guardBin, " ") {
		cmd = `"` + guardBin + `"`
	}
	setCmd := func(items any) {
		for _, h := range sliceOf(items) {
			if hm, ok := h.(map[string]any); ok {
				hm["command"] = cmd
			}
		}
	}
	if guardCfg, ok := hooksDoc["pr-gate-guard"].(map[string]any); ok {
		for _, item := range sliceOf(guardCfg["PreToolUse"]) {
			if entry, ok := item.(map[string]any); ok {
				setCmd(entry["hooks"])
			}
		}
		setCmd(guardCfg["Stop"])
	}
	mcpOut, err := json.MarshalIndent(mcpDoc, "", "  ")
	if err != nil {
		return nil, err
	}
	hooksOut, err := json.MarshalIndent(hooksDoc, "", "  ")
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"mcp_config.json": append(mcpOut, '\n'),
		"hooks.json":      append(hooksOut, '\n'),
	}, nil
}

func sliceOf(v any) []any {
	s, _ := v.([]any)
	return s
}

func pruneLegacy(target string) ([]string, error) {
	pruned := []string{}
	for _, relDir := range legacyPruneDirs {
		p := filepath.Join(target, relDir)
		if isPathLink(p) {
			return nil, permErr("symlink disallowed: %s", p)
		}
		info, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			if err := filepath.WalkDir(p, func(wp string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if d.Type()&os.ModeSymlink != 0 {
					return permErr("symlink disallowed: %s", wp)
				}
				return nil
			}); err != nil {
				return nil, err
			}
			if err := os.RemoveAll(p); err != nil {
				return nil, err
			}
			pruned = append(pruned, relDir+"/")
		} else if err := os.Remove(p); err == nil {
			pruned = append(pruned, relDir)
		}
	}
	for _, relFile := range legacyPruneFiles {
		fp := filepath.Join(target, filepath.FromSlash(relFile))
		if isPathLink(fp) {
			return nil, permErr("symlink disallowed: %s", fp)
		}
		if info, err := os.Stat(fp); err == nil && !info.IsDir() && os.Remove(fp) == nil {
			pruned = append(pruned, relFile)
			for parent := filepath.Dir(fp); parent != target && strings.HasPrefix(parent, target); parent = filepath.Dir(parent) {
				if os.Remove(parent) != nil {
					break
				}
			}
		}
	}
	return pruned, nil
}

func targetDir(params map[string]any) (string, error) {
	p := ""
	if raw, ok := params["target_dir"].(string); ok && strings.TrimSpace(raw) != "" {
		p = expandHome(raw)
	} else {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, ".gemini", "config", "plugins", "delivery-gate")
	}
	if isPathLink(p) {
		return "", permErr("symlink disallowed: %s", p)
	}
	return p, nil
}

type syncEntry struct {
	app, agentsMD, skillMD string
	files                  map[string]string
}
type presetSyncEntry struct{ provider, name, agentsMD string }

const maxAgentsMD, maxStaticFile, maxAppFiles = 24 << 10, 512 << 10, 2 << 20

func validIdent(raw string) bool {
	return raw != "" && raw != "." && raw != ".." && appIdentRe.MatchString(raw)
}

func normalizeStaticFiles(raw any) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, sdk.ErrInvalidParams("files must be a mapping")
	}
	out, total := make(map[string]string, len(m)), 0
	for rel, v := range m {
		content, ok := v.(string)
		if !ok {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("file content for %q must be a string", rel))
		}
		parts := strings.Split(rel, "/")
		if rel == "" || strings.ContainsAny(rel, "\x00\\") || len(parts) < 2 || (parts[0] != "references" && parts[0] != "templates" && parts[0] != "assets") {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("invalid static file path: %q", rel))
		}
		for _, p := range parts {
			if p == "" || p == "." || p == ".." {
				return nil, sdk.ErrInvalidParams(fmt.Sprintf("invalid static file path: %q", rel))
			}
		}
		if total += len(content); len(content) > maxStaticFile || total > maxAppFiles {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("static file %q exceeds size limit", rel))
		}
		out[rel] = content
	}
	return out, nil
}

func normalizePresetEntries(params map[string]any) ([]presetSyncEntry, error) {
	raw, exists := params["presets"]
	if !exists || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, sdk.ErrInvalidParams("presets must be a list")
	}
	pick := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	out := make([]presetSyncEntry, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, sdk.ErrInvalidParams("each preset rule entry must be an object")
		}
		provider := strings.TrimSpace(pick(m, "provider"))
		name := strings.TrimSpace(pick(m, "name"))
		ref := strings.TrimSpace(pick(m, "preset"))
		if (provider == "" || name == "") && ref != "" {
			parts := strings.Split(ref, "/")
			if len(parts) != 2 {
				return nil, sdk.ErrInvalidParams(fmt.Sprintf("invalid preset identifier: %q", ref))
			}
			if provider == "" {
				provider = strings.TrimSpace(parts[0])
			}
			if name == "" {
				name = strings.TrimSpace(parts[1])
			}
		}
		if !validIdent(provider) || !validIdent(name) {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("invalid preset identifier: provider=%q name=%q", provider, name))
		}
		if ref != "" && ref != provider+"/"+name {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("mismatched preset identifier: %q vs %s/%s", ref, provider, name))
		}
		agentsMD := pick(m, "agents_md", "AGENTS.md", "content")
		if len(agentsMD) > maxAgentsMD {
			return nil, sdk.ErrInvalidParams("preset agents_md exceeds 24 KiB")
		}
		out = append(out, presetSyncEntry{
			provider: provider,
			name:     name,
			agentsMD: agentsMD,
		})
	}
	return out, nil
}

func normalizeSyncEntries(params map[string]any) ([]syncEntry, error) {
	raw, exists := params["apps"]
	if !exists {
		raw = params["rules"]
	}
	if raw == nil {
		return nil, nil
	}
	pick := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	addEntry := func(out []syncEntry, rawKey, val any) ([]syncEntry, error) {
		slug := strings.TrimSpace(fmt.Sprint(rawKey))
		if rawKey == nil || slug == "" || slug == "." || slug == ".." || !appIdentRe.MatchString(slug) {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("invalid app identifier: %v", rawKey))
		}
		if val == nil {
			return append(out, syncEntry{app: slug}), nil
		}
		if m, ok := val.(map[string]any); ok {
			agentsMD, skillMD := pick(m, "agents_md", "AGENTS.md", "content"), pick(m, "skill_md", "SKILL.md")
			if len(agentsMD) > maxAgentsMD {
				return nil, sdk.ErrInvalidParams("agents_md exceeds 24 KiB")
			}
			files, err := normalizeStaticFiles(m["files"])
			if err != nil {
				return nil, err
			}
			if len(files) > 0 && strings.TrimSpace(skillMD) == "" {
				return nil, sdk.ErrInvalidParams("static files require non-empty skill_md")
			}
			return append(out, syncEntry{slug, agentsMD, skillMD, files}), nil
		}
		agentsMD := fmt.Sprint(val)
		if len(agentsMD) > maxAgentsMD {
			return nil, sdk.ErrInvalidParams("agents_md exceeds 24 KiB")
		}
		return append(out, syncEntry{app: slug, agentsMD: agentsMD}), nil
	}
	var out []syncEntry
	switch typed := raw.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			var err error
			if out, err = addEntry(out, k, typed[k]); err != nil {
				return nil, err
			}
		}
	case []any:
		for _, item := range typed {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, sdk.ErrInvalidParams("each app rule entry must be an object")
			}
			rawApp := m["app"]
			if rawApp == nil {
				rawApp = m["name"]
			}
			var err error
			if out, err = addEntry(out, rawApp, m); err != nil {
				return nil, err
			}
		}
	default:
		return nil, sdk.ErrInvalidParams("apps must be a list or mapping")
	}
	return out, nil
}

func renderManagedMD(app, content string, ensureTrigger bool) string {
	return renderManagedMDWithMarker(fmt.Sprintf("<!-- delivery-gate:managed app=%s -->", app), content, ensureTrigger)
}

func renderManagedMDWithMarker(marker, content string, ensureTrigger bool) string {
	body := strings.TrimSpace(content)
	if loc := frontmatterRe.FindStringIndex(body); loc != nil {
		fm := strings.TrimRight(body[:loc[1]], "\r\n")
		rest := strings.TrimLeft(body[loc[1]:], "\r\n")
		if ensureTrigger && !strings.Contains(fm, "trigger:") {
			lines := strings.Split(fm, "\n")
			fm = strings.Join(append([]string{lines[0], "trigger: always_on"}, lines[1:]...), "\n")
		}
		if rest != "" {
			return fmt.Sprintf("%s\n\n%s\n\n%s\n", fm, marker, rest)
		}
		return fmt.Sprintf("%s\n\n%s\n", fm, marker)
	}
	if ensureTrigger {
		return fmt.Sprintf("---\ntrigger: always_on\n---\n\n%s\n\n%s\n", marker, body)
	}
	return fmt.Sprintf("%s\n\n%s\n", marker, body)
}

func writeSafeFile(dst string, data []byte) error {
	if isPathLink(filepath.Dir(dst)) || isPathLink(dst) {
		return permErr("symlink disallowed: %s", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func writeManagedFile(dst, content, kind string) error {
	if isPathLink(filepath.Dir(dst)) || isPathLink(dst) {
		return permErr("symlink disallowed: %s", dst)
	}
	if existing, err := os.ReadFile(dst); err == nil && !strings.Contains(string(existing), managedPrefix) {
		return permErr("refusing to overwrite unmanaged %s file: %s", kind, dst)
	}
	return writeSafeFile(dst, []byte(content))
}

func syncSkillStaticFiles(skillDir, relPrefix string, files map[string]string) ([]string, []string, error) {
	var written, removed []string
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		dst := filepath.Join(skillDir, filepath.FromSlash(rel))
		if err := assertNoLinks(dst); err != nil {
			return nil, nil, err
		}
		if err := writeSafeFile(dst, []byte(files[rel])); err != nil {
			return nil, nil, err
		}
		written = append(written, relPrefix+rel)
	}
	for _, sub := range []string{"assets", "references", "templates"} {
		subDir := filepath.Join(skillDir, sub)
		var stale, dirs []string
		err := filepath.WalkDir(subDir, func(wp string, d fs.DirEntry, werr error) error {
			if os.IsNotExist(werr) && wp == subDir {
				return nil
			}
			if werr != nil {
				return werr
			}
			if d.Type()&os.ModeSymlink != 0 {
				return permErr("symlink disallowed: %s", wp)
			}
			if d.IsDir() {
				dirs = append(dirs, wp)
				return nil
			}
			relPath, _ := filepath.Rel(skillDir, wp)
			slashRel := filepath.ToSlash(relPath)
			if _, keep := files[slashRel]; !keep {
				stale, removed = append(stale, wp), append(removed, relPrefix+slashRel)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		for _, fp := range stale {
			_ = os.Remove(fp)
		}
		sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
		for _, d := range dirs {
			_ = os.Remove(d)
		}
	}
	sort.Strings(removed)
	return written, removed, nil
}

func pruneStaleManaged(dir, globPat, relPrefix, subfile string, active map[string]bool) ([]string, []string, error) {
	var removed, skipped []string
	matches, _ := filepath.Glob(filepath.Join(dir, globPat))
	sort.Strings(matches)
	for _, cand := range matches {
		name := filepath.Base(cand)
		if active[name] {
			continue
		}
		target := cand
		rel := relPrefix + name
		if subfile != "" {
			target = filepath.Join(cand, subfile)
			rel = relPrefix + name + "/" + subfile
		}
		if isPathLink(cand) || isPathLink(target) {
			return nil, nil, permErr("symlink disallowed: %s", cand)
		}
		data, err := os.ReadFile(target)
		if err != nil {
			if subfile != "" && os.IsNotExist(err) {
				if info, lerr := os.Lstat(cand); lerr == nil && info.IsDir() {
					skipped = append(skipped, relPrefix+name)
				}
			}
			continue
		}
		if strings.Contains(string(data), managedPrefix) {
			if subfile != "" {
				if err := filepath.WalkDir(cand, func(wp string, d fs.DirEntry, werr error) error {
					if werr == nil && d.Type()&os.ModeSymlink != 0 {
						return permErr("symlink disallowed: %s", wp)
					}
					return werr
				}); err != nil {
					return nil, nil, err
				}
				_ = os.RemoveAll(cand)
			} else {
				_ = os.Remove(target)
			}
			removed = append(removed, rel)
		} else {
			skipped = append(skipped, rel)
		}
	}
	return removed, skipped, nil
}

type antigravityApp struct {
	env                                   map[string]string
	modelTiers                            map[string]string
	install, status, uninstall, syncRules func(map[string]any) (any, error)
}

var (
	_ sdk.Harness                  = (*antigravityApp)(nil)
	_ sdk.GlobalRulesHarness       = (*antigravityApp)(nil)
	_ sdk.SessionTranscriptHarness = (*antigravityApp)(nil)
	_ sdk.SessionSpawnHarness      = (*antigravityApp)(nil)
	_ sdk.Initializer              = (*antigravityApp)(nil)
)

func appMeta() sdk.AppMeta { return sdk.AppMeta{Name: "antigravity", Version: "0.5.3"} }

func (a *antigravityApp) Initialize(_ context.Context, params map[string]any) error {
	a.env = map[string]string{}
	a.modelTiers = map[string]string{}
	if raw, ok := params["env"].(map[string]any); ok {
		for k, v := range raw {
			if s, ok := v.(string); ok {
				a.env[k] = s
			}
		}
	}
	if cfg, ok := params["config"].(map[string]any); ok {
		if opts, ok := cfg["options"].(map[string]any); ok {
			if tiers, ok := opts["model_tiers"].(map[string]any); ok {
				for k, v := range tiers {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						a.modelTiers[k] = strings.TrimSpace(s)
					}
				}
			}
		}
	}
	return nil
}

func (a *antigravityApp) Install(_ context.Context, p map[string]any) (any, error) {
	return a.install(p)
}
func (a *antigravityApp) Status(_ context.Context, p map[string]any) (any, error) { return a.status(p) }
func (a *antigravityApp) Uninstall(_ context.Context, p map[string]any) (any, error) {
	return a.uninstall(p)
}
func (a *antigravityApp) SyncRules(_ context.Context, p map[string]any) (any, error) {
	return a.syncRules(p)
}
func (a *antigravityApp) SyncGlobalRules(_ context.Context, p map[string]any) (any, error) {
	return a.syncRules(p)
}

func newAntigravityApp() *antigravityApp {
	app := &antigravityApp{env: map[string]string{}}

	app.install = func(params map[string]any) (any, error) {
		target, bundle, err := resolveTargetAndBundle(params)
		if err != nil {
			return nil, err
		}
		dgBin, guardBin := resolveBins(params, app.env)
		if err := os.MkdirAll(target, 0o755); err != nil {
			return nil, err
		}
		pruned, err := pruneLegacy(target)
		if err != nil {
			return nil, err
		}
		installed := []string{}
		for _, rel := range staticBundleFiles {
			data, err := os.ReadFile(filepath.Join(bundle, filepath.FromSlash(rel)))
			if err != nil {
				return nil, err
			}
			if err := writeSafeFile(filepath.Join(target, filepath.FromSlash(rel)), data); err != nil {
				return nil, err
			}
			installed = append(installed, rel)
		}
		rendered, err := renderConfigs(bundle, dgBin, guardBin)
		if err != nil {
			return nil, err
		}
		for _, name := range renderedFiles {
			if err := writeSafeFile(filepath.Join(target, name), rendered[name]); err != nil {
				return nil, err
			}
			installed = append(installed, name)
		}
		return map[string]any{"ok": true, "target_dir": target, "delivery_gate_bin": dgBin, "guard_bin": guardBin, "files": installed, "pruned": pruned}, nil
	}

	app.status = func(params map[string]any) (any, error) {
		target, bundle, err := resolveTargetAndBundle(params)
		if err != nil {
			return nil, err
		}
		dgBin, guardBin := resolveBins(params, app.env)
		missing, drifted := []string{}, []string{}
		for _, b := range []string{dgBin, guardBin} {
			if !binExists(b) {
				missing = append(missing, b)
			}
		}
		if info, err := os.Stat(target); err != nil || !info.IsDir() {
			allMissing := append(append(append([]string{}, staticBundleFiles...), renderedFiles...), missing...)
			return map[string]any{"ok": false, "installed": false, "target_dir": target, "missing": allMissing, "drifted": drifted}, nil
		}
		for _, rel := range staticBundleFiles {
			got, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(rel)))
			if err != nil {
				missing = append(missing, rel)
			} else if want, _ := os.ReadFile(filepath.Join(bundle, filepath.FromSlash(rel))); !bytes.Equal(got, want) {
				drifted = append(drifted, rel)
			}
		}
		rendered, err := renderConfigs(bundle, dgBin, guardBin)
		if err != nil {
			return nil, err
		}
		for _, name := range renderedFiles {
			got, err := os.ReadFile(filepath.Join(target, name))
			if err != nil {
				missing = append(missing, name)
			} else if !bytes.Equal(got, rendered[name]) {
				drifted = append(drifted, name)
			}
		}
		return map[string]any{"ok": len(missing) == 0 && len(drifted) == 0, "installed": true, "target_dir": target, "missing": missing, "drifted": drifted}, nil
	}

	app.uninstall = func(params map[string]any) (any, error) {
		target, err := targetDir(params)
		if err != nil {
			return nil, err
		}
		removed := []string{}
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return map[string]any{"ok": true, "target_dir": target, "removed": removed}, nil
		}
		for _, rel := range append(append([]string{}, staticBundleFiles...), renderedFiles...) {
			dst := filepath.Join(target, filepath.FromSlash(rel))
			if !isPathLink(dst) {
				if info, err := os.Stat(dst); err == nil && !info.IsDir() && os.Remove(dst) == nil {
					removed = append(removed, rel)
				}
			}
		}
		remR, _, err := pruneStaleManaged(filepath.Join(target, "rules"), "dg-*.md", "rules/", "", map[string]bool{})
		if err != nil {
			return nil, err
		}
		remS, _, err := pruneStaleManaged(filepath.Join(target, "skills"), "dg-*", "skills/", "SKILL.md", map[string]bool{})
		if err != nil {
			return nil, err
		}
		removed = append(append(removed, remR...), remS...)
		var dirs []string
		_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() && d.Type()&os.ModeSymlink == 0 {
				dirs = append(dirs, p)
			}
			return nil
		})
		sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
		for _, d := range dirs {
			_ = os.Remove(d)
		}
		return map[string]any{"ok": true, "target_dir": target, "removed": removed}, nil
	}

	app.syncRules = func(params map[string]any) (any, error) {
		scope, _ := params["scope"].(string)
		if scope = strings.TrimSpace(scope); scope == "" {
			scope = "project"
		}
		if scope != "project" && scope != "global" {
			return nil, sdk.ErrInvalidParams("scope must be 'project' or 'global'")
		}
		var projectRoot, baseDir string
		rulesRelPrefix, skillsRelPrefix := ".agents/rules/", ".agents/skills/"
		if scope == "global" {
			var err error
			if baseDir, err = targetDir(params); err != nil {
				return nil, err
			}
			if err := assertNoLinks(baseDir); err != nil {
				return nil, err
			}
			rulesRelPrefix, skillsRelPrefix = "rules/", "skills/"
		} else {
			rawRoot, _ := params["project_root"].(string)
			if strings.TrimSpace(rawRoot) == "" {
				return nil, sdk.ErrInvalidParams("project_root is required")
			}
			projectRoot = expandHome(rawRoot)
			if err := assertNoLinks(projectRoot); err != nil {
				return nil, err
			}
			if info, err := os.Stat(projectRoot); err != nil || !info.IsDir() {
				return nil, sdk.NewError(sdk.ErrCodeNotFound, fmt.Sprintf("project_root not found: %s", projectRoot), nil)
			}
			baseDir = filepath.Join(projectRoot, ".agents")
		}
		entries, err := normalizeSyncEntries(params)
		if err != nil {
			return nil, err
		}
		presets, err := normalizePresetEntries(params)
		if err != nil {
			return nil, err
		}
		rulesDir := filepath.Join(baseDir, "rules")
		skillsDir := filepath.Join(baseDir, "skills")
		for _, d := range []string{baseDir, rulesDir, skillsDir} {
			if isPathLink(d) {
				return nil, permErr("symlink disallowed: %s", d)
			}
		}
		written, removed, skipped := []string{}, []string{}, []string{}
		activeRules, activeSkills := map[string]bool{}, map[string]bool{}
		for _, ent := range entries {
			if strings.TrimSpace(ent.agentsMD) != "" {
				name := "dg-" + ent.app + ".md"
				activeRules[name] = true
				if err := writeManagedFile(filepath.Join(rulesDir, name), renderManagedMD(ent.app, ent.agentsMD, true), "rule"); err != nil {
					return nil, err
				}
				written = append(written, rulesRelPrefix+name)
			}
			if strings.TrimSpace(ent.skillMD) != "" {
				name := "dg-" + ent.app
				activeSkills[name] = true
				skillDir := filepath.Join(skillsDir, name)
				if err := writeManagedFile(filepath.Join(skillDir, "SKILL.md"), renderManagedMD(ent.app, ent.skillMD, false), "skill"); err != nil {
					return nil, err
				}
				written = append(written, skillsRelPrefix+name+"/SKILL.md")
				fw, fr, err := syncSkillStaticFiles(skillDir, skillsRelPrefix+name+"/", ent.files)
				if err != nil {
					return nil, err
				}
				written = append(written, fw...)
				removed = append(removed, fr...)
			}
		}
		for _, p := range presets {
			if strings.TrimSpace(p.agentsMD) == "" {
				continue
			}
			name := fmt.Sprintf("dg-preset-%s--%s.md", p.provider, p.name)
			marker := fmt.Sprintf("<!-- delivery-gate:managed preset=%s/%s -->", p.provider, p.name)
			activeRules[name] = true
			if err := writeManagedFile(filepath.Join(rulesDir, name), renderManagedMDWithMarker(marker, p.agentsMD, true), "rule"); err != nil {
				return nil, err
			}
			written = append(written, rulesRelPrefix+name)
		}
		remR, skpR, err := pruneStaleManaged(rulesDir, "dg-*.md", rulesRelPrefix, "", activeRules)
		if err != nil {
			return nil, err
		}
		remS, skpS, err := pruneStaleManaged(skillsDir, "dg-*", skillsRelPrefix, "SKILL.md", activeSkills)
		if err != nil {
			return nil, err
		}
		removed = append(append(removed, remR...), remS...)
		skipped = append(append(skipped, skpR...), skpS...)
		return map[string]any{"ok": true, "scope": scope, "project_root": projectRoot, "target_dir": baseDir, "written": written, "pruned": removed, "removed": removed, "skipped": skipped}, nil
	}
	return app
}

func main() {
	os.Exit(sdk.RunCLI(newAntigravityApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
