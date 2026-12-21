package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

const (
	managedMarkerPrefix = "<!-- delivery-gate:managed"
	preMarker           = "guard check --stdin-json"
	stopMarker          = "guard stop --stdin-json"
)

var (
	appIdentRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	frontmatterRe = regexp.MustCompile(`(?s)^---\r?\n.*?\r?\n---\r?\n?`)
)

func permErr(format string, args ...any) error {
	return sdk.NewError(sdk.ErrCodePermissionDenied, fmt.Sprintf(format, args...), nil)
}

func isWin(osName string) bool {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "windows", "nt", "win32", "windows-amd64":
		return true
	case "linux", "darwin", "macos", "posix", "linux-amd64", "darwin-arm64":
		return false
	}
	return runtime.GOOS == "windows"
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func noLinks(path, stopAt string) error {
	cur, stop := filepath.Clean(path), ""
	if stopAt != "" {
		stop = filepath.Clean(stopAt)
	}
	for {
		if isLink(cur) {
			return permErr("symlink disallowed: %s", cur)
		}
		if (stop != "" && cur == stop) || filepath.Dir(cur) == cur {
			return nil
		}
		cur = filepath.Dir(cur)
	}
}

func expandHome(raw string) string {
	s := strings.TrimSpace(raw)
	if home, _ := os.UserHomeDir(); home != "" && strings.HasPrefix(s, "~") {
		if s == "~" {
			return home
		}
		if s[1] == '/' || s[1] == '\\' {
			return filepath.Join(home, s[2:])
		}
	}
	return s
}

func stringParam(params map[string]any, key string) string {
	if v := params[key]; v != nil {
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}

func resolveDGBin(params map[string]any, env map[string]string, win bool) string {
	if exp := stringParam(params, "delivery_gate_bin"); exp != "" {
		return exp
	}
	hd := expandHome(env["home_dir"])
	if hd == "" {
		hd = expandHome(os.Getenv("DELIVERY_GATE_HOME"))
	}
	if hd == "" {
		home, _ := os.UserHomeDir()
		hd = filepath.Join(home, ".delivery-gate")
	}
	if win {
		return filepath.Join(hd, "bin", "delivery-gate.exe")
	}
	return filepath.Join(hd, "bin", "delivery-gate")
}

func quoteBin(binPath string) string {
	if strings.Contains(binPath, " ") {
		return `"` + binPath + `"`
	}
	return binPath
}

func writeJSON(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func readJSONMap(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, sdk.ErrInvalidParams(fmt.Sprintf("invalid JSON in %s: %v", path, err))
	}
	if m, ok := raw.(map[string]any); ok {
		return m, nil
	}
	return nil, sdk.ErrInvalidParams(fmt.Sprintf("expected JSON object in %s", path))
}

func cloneOrEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return maps.Clone(m)
}

func mergeMCP(existing map[string]any, dgBin string) map[string]any {
	out := cloneOrEmpty(existing)
	srvs := map[string]any{}
	if raw, ok := out["mcpServers"].(map[string]any); ok {
		srvs = maps.Clone(raw)
	}
	srvs["delivery-gate-ro"] = map[string]any{"command": dgBin, "args": []string{"mcp", "--mode", "ro"}}
	srvs["delivery-gate-rw"] = map[string]any{"command": dgBin, "args": []string{"mcp", "--mode", "rw"}}
	out["mcpServers"] = srvs
	return out
}

func unmergeMCP(existing map[string]any) map[string]any {
	out := cloneOrEmpty(existing)
	if raw, ok := out["mcpServers"].(map[string]any); ok {
		srvs := maps.Clone(raw)
		delete(srvs, "delivery-gate-ro")
		delete(srvs, "delivery-gate-rw")
		if len(srvs) > 0 {
			out["mcpServers"] = srvs
		} else {
			delete(out, "mcpServers")
		}
	}
	return out
}

func filterHookList(list any, marker string) []any {
	out := []any{}
	if items, ok := list.([]any); ok {
		for _, e := range items {
			if m, ok := e.(map[string]any); ok && strings.Contains(fmt.Sprint(m["command"]), marker) {
				continue
			}
			out = append(out, e)
		}
	}
	return out
}

func mergeHooks(existing map[string]any, dgBin string) map[string]any {
	out := cloneOrEmpty(existing)
	if _, exists := out["version"]; !exists {
		out["version"] = 1
	}
	hooks := map[string]any{}
	if raw, ok := out["hooks"].(map[string]any); ok {
		hooks = maps.Clone(raw)
	}
	qbin := quoteBin(dgBin)
	hooks["preToolUse"] = append(filterHookList(hooks["preToolUse"], preMarker), map[string]any{
		"command": fmt.Sprintf("%s %s --json", qbin, preMarker), "timeout": 15,
	})
	hooks["stop"] = append(filterHookList(hooks["stop"], stopMarker), map[string]any{
		"command": fmt.Sprintf("%s %s --json", qbin, stopMarker), "timeout": 15,
	})
	out["hooks"] = hooks
	return out
}

func unmergeHooks(existing map[string]any) map[string]any {
	out := cloneOrEmpty(existing)
	hooks := map[string]any{}
	if raw, ok := out["hooks"].(map[string]any); ok {
		hooks = maps.Clone(raw)
	}
	for _, pair := range [][2]string{{"preToolUse", preMarker}, {"stop", stopMarker}} {
		if _, ok := hooks[pair[0]].([]any); ok {
			if kept := filterHookList(hooks[pair[0]], pair[1]); len(kept) > 0 {
				hooks[pair[0]] = kept
			} else {
				delete(hooks, pair[0])
			}
		}
	}
	if len(hooks) > 0 {
		out["hooks"] = hooks
	} else {
		delete(out, "hooks")
	}
	return out
}

func hasExactHookCmd(list any, want string) bool {
	if items, ok := list.([]any); ok {
		for _, e := range items {
			if m, ok := e.(map[string]any); ok {
				if cmd, ok := m["command"].(string); ok && cmd == want {
					return true
				}
			}
		}
	}
	return false
}

func targetDir(params map[string]any) (string, error) {
	p := expandHome(stringParam(params, "target_dir"))
	if p == "" {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, ".cursor")
	}
	if isLink(p) {
		return "", permErr("symlink disallowed: %s", p)
	}
	return p, nil
}

func resolveTargetAndBin(params map[string]any, env map[string]string) (string, string, error) {
	target, err := targetDir(params)
	return target, resolveDGBin(params, env, isWin(stringParam(params, "os_name"))), err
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

func normPresetEntries(params map[string]any) ([]presetSyncEntry, error) {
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

func normEntries(params map[string]any) ([]syncEntry, error) {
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
		slug := ""
		if rawKey != nil {
			slug = strings.TrimSpace(fmt.Sprint(rawKey))
		}
		if slug == "" || slug == "." || slug == ".." || !appIdentRe.MatchString(slug) {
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

func renderManagedMD(app, text string, ensureAlwaysApply bool) string {
	return renderManagedMDWithMarker(fmt.Sprintf("<!-- delivery-gate:managed app=%s -->", app), text, ensureAlwaysApply)
}

func renderManagedMDWithMarker(marker, text string, ensureAlwaysApply bool) string {
	body := strings.TrimSpace(text)
	if loc := frontmatterRe.FindStringIndex(body); loc != nil {
		fm := strings.TrimRight(body[:loc[1]], "\r\n")
		if ensureAlwaysApply && !strings.Contains(fm, "alwaysApply:") {
			lines := strings.Split(strings.ReplaceAll(fm, "\r\n", "\n"), "\n")
			fm = strings.Join(append([]string{lines[0], "alwaysApply: true"}, lines[1:]...), "\n")
		}
		if rest := strings.TrimLeft(body[loc[1]:], "\r\n"); rest != "" {
			return fmt.Sprintf("%s\n\n%s\n\n%s\n", fm, marker, rest)
		}
		return fmt.Sprintf("%s\n\n%s\n", fm, marker)
	}
	if ensureAlwaysApply {
		return fmt.Sprintf("---\nalwaysApply: true\n---\n\n%s\n\n%s\n", marker, body)
	}
	return fmt.Sprintf("%s\n\n%s\n", marker, body)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func writeManagedFile(dst, stopAt, content, kind string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := noLinks(filepath.Dir(dst), stopAt); err != nil {
		return err
	}
	if isLink(dst) {
		return permErr("symlink disallowed: %s", dst)
	}
	if existing, err := os.ReadFile(dst); err == nil && !strings.Contains(string(existing), managedMarkerPrefix) {
		return permErr("refusing to overwrite unmanaged %s file: %s", kind, dst)
	}
	return os.WriteFile(dst, []byte(content), 0o644)
}

func syncSkillStaticFiles(skillDir, stopAt, relPrefix string, files map[string]string) ([]string, []string, error) {
	var written, removed []string
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		dst := filepath.Join(skillDir, filepath.FromSlash(rel))
		if err := noLinks(dst, stopAt); err != nil {
			return nil, nil, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, nil, err
		}
		if err := noLinks(dst, stopAt); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(dst, []byte(files[rel]), 0o644); err != nil {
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
		target, rel := cand, relPrefix+name
		if subfile != "" {
			target, rel = filepath.Join(cand, subfile), relPrefix+name+"/"+subfile
		}
		if isLink(cand) || isLink(target) {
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
		if strings.Contains(string(data), managedMarkerPrefix) {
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

type cursorApp struct {
	env                                   map[string]string
	install, status, uninstall, syncRules func(map[string]any) (any, error)
}

var (
	_ sdk.Harness            = (*cursorApp)(nil)
	_ sdk.GlobalRulesHarness = (*cursorApp)(nil)
	_ sdk.Initializer        = (*cursorApp)(nil)
)

func appMeta() sdk.AppMeta { return sdk.AppMeta{Name: "cursor", Version: "0.3.0"} }

func (a *cursorApp) Initialize(_ context.Context, params map[string]any) error {
	a.env = map[string]string{}
	if raw, ok := params["env"].(map[string]any); ok {
		for k, v := range raw {
			if s, ok := v.(string); ok {
				a.env[k] = s
			}
		}
	}
	return nil
}

func (a *cursorApp) Install(_ context.Context, p map[string]any) (any, error) { return a.install(p) }
func (a *cursorApp) Status(_ context.Context, p map[string]any) (any, error)  { return a.status(p) }
func (a *cursorApp) Uninstall(_ context.Context, p map[string]any) (any, error) {
	return a.uninstall(p)
}
func (a *cursorApp) SyncRules(_ context.Context, p map[string]any) (any, error) {
	return a.syncRules(p)
}
func (a *cursorApp) SyncGlobalRules(_ context.Context, p map[string]any) (any, error) {
	return a.syncRules(p)
}

func newCursorApp() *cursorApp {
	app := &cursorApp{env: map[string]string{}}

	app.install = func(params map[string]any) (any, error) {
		target, dgBin, err := resolveTargetAndBin(params, app.env)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return nil, err
		}
		mcpP, hooksP := filepath.Join(target, "mcp.json"), filepath.Join(target, "hooks.json")
		for _, p := range []string{mcpP, hooksP} {
			if isLink(p) {
				return nil, permErr("symlink disallowed: %s", p)
			}
		}
		mcpData, err := readJSONMap(mcpP)
		if err != nil {
			return nil, err
		}
		hooksData, err := readJSONMap(hooksP)
		if err != nil {
			return nil, err
		}
		if err := writeJSON(mcpP, mergeMCP(mcpData, dgBin)); err != nil {
			return nil, err
		}
		if err := writeJSON(hooksP, mergeHooks(hooksData, dgBin)); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "target_dir": target, "delivery_gate_bin": dgBin, "files": []string{"mcp.json", "hooks.json"}}, nil
	}

	app.status = func(params map[string]any) (any, error) {
		target, dgBin, err := resolveTargetAndBin(params, app.env)
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(target); err != nil || !info.IsDir() {
			return map[string]any{"ok": false, "installed": false, "target_dir": target, "missing": []string{"mcp.json", "hooks.json"}, "drifted": []string{}}, nil
		}
		missing, drifted := []string{}, []string{}
		mcpP, hooksP := filepath.Join(target, "mcp.json"), filepath.Join(target, "hooks.json")
		if !isRegularFile(mcpP) {
			missing = append(missing, "mcp.json")
		} else {
			doc, err := readJSONMap(mcpP)
			if err != nil {
				return nil, err
			}
			srvs, ok := doc["mcpServers"].(map[string]any)
			expRO := map[string]any{"command": dgBin, "args": []any{"mcp", "--mode", "ro"}}
			expRW := map[string]any{"command": dgBin, "args": []any{"mcp", "--mode", "rw"}}
			if !ok || !reflect.DeepEqual(srvs["delivery-gate-ro"], expRO) || !reflect.DeepEqual(srvs["delivery-gate-rw"], expRW) {
				drifted = append(drifted, "mcp.json")
			}
		}
		if !isRegularFile(hooksP) {
			missing = append(missing, "hooks.json")
		} else {
			doc, err := readJSONMap(hooksP)
			if err != nil {
				return nil, err
			}
			hooks, ok := doc["hooks"].(map[string]any)
			qbin := quoteBin(dgBin)
			preOK := ok && hasExactHookCmd(hooks["preToolUse"], fmt.Sprintf("%s %s --json", qbin, preMarker))
			stopOK := ok && hasExactHookCmd(hooks["stop"], fmt.Sprintf("%s %s --json", qbin, stopMarker))
			if !(preOK && stopOK) {
				drifted = append(drifted, "hooks.json")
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
		mcpP, hooksP := filepath.Join(target, "mcp.json"), filepath.Join(target, "hooks.json")
		if !isLink(mcpP) && isRegularFile(mcpP) {
			doc, err := readJSONMap(mcpP)
			if err != nil {
				return nil, err
			}
			if err := writeJSON(mcpP, unmergeMCP(doc)); err != nil {
				return nil, err
			}
			removed = append(removed, "mcp.json (delivery-gate)")
		}
		if !isLink(hooksP) && isRegularFile(hooksP) {
			doc, err := readJSONMap(hooksP)
			if err != nil {
				return nil, err
			}
			if err := writeJSON(hooksP, unmergeHooks(doc)); err != nil {
				return nil, err
			}
			removed = append(removed, "hooks.json (delivery-gate)")
		}
		return map[string]any{"ok": true, "target_dir": target, "removed": removed}, nil
	}

	app.syncRules = func(params map[string]any) (any, error) {
		scope := stringParam(params, "scope")
		if scope == "" {
			scope = "project"
		}
		if scope != "project" && scope != "global" {
			return nil, sdk.ErrInvalidParams("scope must be 'project' or 'global'")
		}
		var projectRoot, baseDir, stopAt string
		rulesRelPrefix, skillsRelPrefix := ".cursor/rules/", ".cursor/skills/"
		if scope == "global" {
			var err error
			if baseDir, err = targetDir(params); err != nil {
				return nil, err
			}
			if err := noLinks(baseDir, ""); err != nil {
				return nil, err
			}
			stopAt, rulesRelPrefix, skillsRelPrefix = baseDir, "rules/", "skills/"
		} else {
			rawRoot := stringParam(params, "project_root")
			if rawRoot == "" {
				return nil, sdk.ErrInvalidParams("project_root is required")
			}
			projectRoot = expandHome(rawRoot)
			if err := noLinks(projectRoot, ""); err != nil {
				return nil, err
			}
			if info, err := os.Stat(projectRoot); err != nil || !info.IsDir() {
				return nil, sdk.NewError(sdk.ErrCodeNotFound, fmt.Sprintf("project_root not found: %s", projectRoot), nil)
			}
			baseDir, stopAt = filepath.Join(projectRoot, ".cursor"), projectRoot
		}
		entries, err := normEntries(params)
		if err != nil {
			return nil, err
		}
		presets, err := normPresetEntries(params)
		if err != nil {
			return nil, err
		}
		rulesDir, skillsDir := filepath.Join(baseDir, "rules"), filepath.Join(baseDir, "skills")
		for _, d := range []string{baseDir, rulesDir, skillsDir} {
			if isLink(d) {
				return nil, permErr("symlink disallowed: %s", d)
			}
		}
		written, removed, skipped := []string{}, []string{}, []string{}
		activeRules, activeSkills := map[string]bool{}, map[string]bool{}
		for _, ent := range entries {
			if agentsMD := strings.TrimSpace(ent.agentsMD); agentsMD != "" {
				rname := "dg-" + ent.app + ".mdc"
				activeRules[rname] = true
				if err := writeManagedFile(filepath.Join(rulesDir, rname), stopAt, renderManagedMD(ent.app, agentsMD, true), "rule"); err != nil {
					return nil, err
				}
				written = append(written, rulesRelPrefix+rname)
			}
			if skillMD := strings.TrimSpace(ent.skillMD); skillMD != "" {
				sdirName := "dg-" + ent.app
				activeSkills[sdirName] = true
				skillDir := filepath.Join(skillsDir, sdirName)
				if err := writeManagedFile(filepath.Join(skillDir, "SKILL.md"), stopAt, renderManagedMD(ent.app, skillMD, false), "skill"); err != nil {
					return nil, err
				}
				written = append(written, skillsRelPrefix+sdirName+"/SKILL.md")
				fw, fr, err := syncSkillStaticFiles(skillDir, stopAt, skillsRelPrefix+sdirName+"/", ent.files)
				if err != nil {
					return nil, err
				}
				written = append(written, fw...)
				removed = append(removed, fr...)
			}
		}
		for _, p := range presets {
			agentsMD := strings.TrimSpace(p.agentsMD)
			if agentsMD == "" {
				continue
			}
			rname := fmt.Sprintf("dg-preset-%s--%s.mdc", p.provider, p.name)
			marker := fmt.Sprintf("<!-- delivery-gate:managed preset=%s/%s -->", p.provider, p.name)
			activeRules[rname] = true
			if err := writeManagedFile(filepath.Join(rulesDir, rname), stopAt, renderManagedMDWithMarker(marker, agentsMD, true), "rule"); err != nil {
				return nil, err
			}
			written = append(written, rulesRelPrefix+rname)
		}
		remR, skpR, err := pruneStaleManaged(rulesDir, "dg-*.mdc", rulesRelPrefix, "", activeRules)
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
	os.Exit(sdk.RunCLI(newCursorApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout))
}
