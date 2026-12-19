// Package main implements the delivery-gate auto-review reviewer app.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hanzhad/delivery-gate-apps/internal/sdk"
)

const legacyMarker = "Automated review. Not an approval."

var (
	mkRe      = regexp.MustCompile(`(?s)<!--\s*auto-review:\s*(\{.*?\})\s*-->`)
	tsLayouts = []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02",
	}
)

type execResult struct {
	exitCode       int
	stdout, stderr string
}

type cmdRunner func(cmd []string) (execResult, error)

func runCmd(cmd []string) (execResult, error) {
	c := exec.Command(cmd[0], cmd[1:]...)
	var outBuf, errBuf bytes.Buffer
	c.Stdout, c.Stderr = &outBuf, &errBuf
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return execResult{ee.ExitCode(), outBuf.String(), errBuf.String()}, nil
		}
		return execResult{1, "", err.Error()}, err
	}
	return execResult{0, outBuf.String(), errBuf.String()}, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func strVal(v any) string {
	if !truthy(v) {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func lw(v any) string { return strings.ToLower(strVal(v)) }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func boolOpt(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok {
		return truthy(v)
	}
	return def
}

func intOpt(m map[string]any, key string, def int) int {
	switch x := m[key].(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return def
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func shaHit(sha, head string) bool {
	return sha != "" && len(sha) >= 7 && (strings.HasPrefix(head, sha) || strings.HasPrefix(sha, head))
}

func parseTSKey(raw string) (int, int64) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0
	}
	if strings.HasSuffix(s, "z") || strings.HasSuffix(s, "Z") {
		s = s[:len(s)-1] + "+00:00"
	}
	for _, layout := range tsLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return 1, t.UTC().UnixNano()
		}
	}
	return 0, 0
}

func trustedSet(opts map[string]any) map[string]bool {
	raw := opts["trusted_logins"]
	if !truthy(raw) {
		raw = opts["trusted_authors"]
	}
	if !truthy(raw) {
		raw = opts["author"]
	}
	var items []any
	if s, ok := raw.(string); ok {
		items = []any{s}
	} else if arr, ok := raw.([]any); ok {
		items = arr
	}
	out := map[string]bool{}
	for _, x := range items {
		if s := strings.TrimSpace(lw(x)); s != "" {
			out[s] = true
		}
	}
	return out
}

type autoReviewApp struct {
	sdkApp          *sdk.App
	runner          cmdRunner
	isDefaultRunner bool
	projectsFile    string
	defaultSSH      string
	defaultOpts     map[string]any
	defaultRepo     string
	isWindowsFn     func() bool
	lookPathFn      func(string) (string, error)
	exePathsFn      func() []string
}

func defaultExePaths() []string {
	var paths []string
	if exe, err := os.Executable(); err == nil && exe != "" {
		paths = append(paths, exe)
	}
	if len(os.Args) > 0 && os.Args[0] != "" {
		paths = append(paths, os.Args[0])
	}
	return paths
}

func newAutoReviewApp(runner cmdRunner) *autoReviewApp {
	isDef := runner == nil
	if isDef {
		runner = runCmd
	}
	a := &autoReviewApp{
		sdkApp: sdk.NewApp(sdk.AppMeta{
			Name: "auto-review", Version: "0.3.0", Provides: []string{"reviewer"}, CountsTowardBreaker: true,
		}),
		runner: runner, isDefaultRunner: isDef, defaultOpts: map[string]any{},
		isWindowsFn: func() bool { return runtime.GOOS == "windows" },
		lookPathFn:  exec.LookPath,
		exePathsFn:  defaultExePaths,
	}
	a.sdkApp.OnInitialize = func(_ map[string]any) error {
		a.defaultRepo = strVal(a.sdkApp.Config["repo"])
		a.defaultOpts = maps.Clone(asMap(a.sdkApp.Config["options"]))
		if a.defaultSSH == "" && a.defaultOpts["ssh_target"] != nil {
			a.defaultSSH = strings.TrimSpace(strVal(a.defaultOpts["ssh_target"]))
		}
		return nil
	}
	a.sdkApp.Register("reviewer.health", a.health)
	a.sdkApp.Register("reviewer.evaluate", a.evaluate)
	a.sdkApp.Register("reviewer.format_rollup_bypass_marker", a.formatRollupBypassMarker)
	return a
}

func (a *autoReviewApp) normResolved(p string) (string, bool) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	if realP, err := filepath.EvalSymlinks(abs); err == nil {
		abs = realP
	}
	if a.isWindowsFn() {
		abs = strings.ToLower(abs)
	}
	return abs, true
}

func (a *autoReviewApp) isSelfBinary(candidate string) bool {
	cand, ok := a.normResolved(candidate)
	if !ok {
		return false
	}
	for _, raw := range a.exePathsFn() {
		if raw != "" {
			if self, ok := a.normResolved(raw); ok && cand == self {
				return true
			}
		}
	}
	return false
}

func (a *autoReviewApp) whichAutoReview() string {
	isWin := a.isWindowsFn()
	if !isWin {
		found, err := a.lookPathFn("auto-review")
		if err != nil || found == "" {
			return ""
		}
		if !a.isSelfBinary(found) {
			return found
		}
	}
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		return ""
	}
	sep, exts := string(os.PathListSeparator), []string{""}
	if isWin {
		sep = ";"
		pe := firstNonEmpty(os.Getenv("PATHEXT"), ".COM;.EXE;.BAT;.CMD")
		exts = nil
		for _, e := range strings.Split(pe, ";") {
			if e != "" {
				exts = append(exts, strings.ToLower(e))
			}
		}
	}
	for _, rawDir := range strings.Split(pathEnv, sep) {
		entry := strings.Trim(strings.TrimSpace(rawDir), `"`)
		if entry == "" || entry == "." {
			continue
		}
		if info, err := os.Stat(entry); err != nil || !info.IsDir() {
			continue
		}
		names := []string{"auto-review"}
		for _, ext := range exts {
			if ext != "" {
				names = append(names, "auto-review"+ext)
			}
		}
		for _, name := range names {
			cand := filepath.Join(entry, name)
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && (isWin || fi.Mode()&0o111 != 0) && !a.isSelfBinary(cand) {
				return cand
			}
		}
	}
	return ""
}

func (a *autoReviewApp) mergeOpts(ctx map[string]any) map[string]any {
	opts := maps.Clone(a.defaultOpts)
	if opts == nil {
		opts = map[string]any{}
	}
	maps.Copy(opts, asMap(ctx["options"]))
	if revs, ok := asMap(ctx["gates"])["reviewers"].([]any); ok {
		for _, item := range revs {
			if rev, ok := item.(map[string]any); ok && strVal(rev["kind"]) == "auto-review" {
				for k, v := range rev {
					if _, exists := opts[k]; k != "kind" && !exists {
						opts[k] = v
					}
				}
			}
		}
	}
	return opts
}

func (a *autoReviewApp) buildCmd(sub string, opts map[string]any) []string {
	envTg := firstNonEmpty(a.sdkApp.Env["AUTO_REVIEW_SSH_TARGET"], os.Getenv("AUTO_REVIEW_SSH_TARGET"))
	tg := strings.TrimSpace(firstNonEmpty(strVal(opts["ssh_target"]), a.defaultSSH, envTg))
	localBin := a.whichAutoReview()
	if tg == "" && a.isDefaultRunner && a.isWindowsFn() && localBin == "" {
		if wsl, err := a.lookPathFn("wsl.exe"); err == nil && wsl != "" {
			tg = "wsl"
		}
	}
	if strings.EqualFold(tg, "wsl") {
		return []string{"wsl.exe", "--", "bash", "-lc", fmt.Sprintf("auto-review %s --json", sub)}
	}
	if tg != "" && !strings.EqualFold(tg, "local") {
		return []string{"ssh", "-T", tg, fmt.Sprintf("auto-review %s --json", sub)}
	}
	return []string{firstNonEmpty(localBin, "auto-review"), sub, "--json"}
}

func (a *autoReviewApp) readRegistry(opts map[string]any) (any, error) {
	pf := firstNonEmpty(a.projectsFile, strings.TrimSpace(os.Getenv("AUTO_REVIEW_PROJECTS_FILE")))
	var raw []byte
	if pf != "" {
		if fi, err := os.Stat(pf); err == nil && !fi.IsDir() {
			var err error
			if raw, err = os.ReadFile(pf); err != nil {
				return nil, err
			}
		}
	}
	if raw == nil {
		res, err := a.runner(a.buildCmd("list", opts))
		if err != nil {
			return nil, err
		}
		if res.exitCode != 0 {
			return nil, errors.New(firstNonEmpty(res.stderr, "list"))
		}
		raw = []byte(res.stdout)
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func (a *autoReviewApp) health(params map[string]any) (any, error) {
	ctx := asMap(params)
	if nested, ok := ctx["context"].(map[string]any); ok && nested != nil {
		ctx = nested
	}
	repo := firstNonEmpty(strVal(ctx["repo"]), a.defaultRepo)
	defaultHealth := map[string]any{"auto_review": map[string]any{"registered": false, "enabled": false, "paused": false}}
	data, err := a.readRegistry(a.mergeOpts(ctx))
	if err != nil {
		return defaultHealth, nil
	}
	rl, ent := strings.ToLower(repo), data
	if m, ok := data.(map[string]any); ok {
		if p, exists := m["projects"]; exists {
			ent = p
		}
	}
	var hit map[string]any
	switch x := ent.(type) {
	case map[string]any:
		for k, v := range x {
			if vm, ok := v.(map[string]any); ok && strings.ToLower(k) == rl {
				hit = vm
				break
			}
		}
	case []any:
		for _, item := range x {
			if e, ok := item.(map[string]any); ok && lw(e["repo"]) == rl {
				hit = e
				break
			}
		}
	}
	if hit == nil {
		return defaultHealth, nil
	}
	return map[string]any{"auto_review": map[string]any{
		"registered": true, "enabled": boolOpt(hit, "enabled", true), "paused": boolOpt(hit, "paused", false),
	}}, nil
}

func (a *autoReviewApp) evaluate(params map[string]any) (any, error) {
	pr, ok := params["pr"].(map[string]any)
	if !ok || pr == nil {
		return nil, sdk.InvalidParamsError("missing pr", nil)
	}
	ctxMap := asMap(params["context"])
	repo := firstNonEmpty(strVal(ctxMap["repo"]), strVal(pr["repo"]), a.defaultRepo)
	opts := a.mergeOpts(ctxMap)
	hParams := maps.Clone(ctxMap)
	hParams["repo"], hParams["options"] = repo, opts
	hAny, _ := a.health(hParams)
	h := hAny.(map[string]any)
	ar := h["auto_review"].(map[string]any)
	blocked := func(msg string) map[string]any {
		return map[string]any{"status": "BLOCKED_INFRA", "reason": msg, "finding_commits": []string{}, "health": h}
	}

	if !(ar["registered"].(bool) && ar["enabled"].(bool) && !ar["paused"].(bool)) {
		return blocked("unavailable"), nil
	}
	res, err := a.runner(a.buildCmd("status", opts))
	if err != nil {
		return blocked(err.Error()), nil
	}
	if res.exitCode != 0 {
		return blocked(firstNonEmpty(res.stderr, "status")), nil
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &st); err != nil {
		return blocked(err.Error()), nil
	}

	rp := strings.ToLower(repo)
	owner := ""
	if rp != "" {
		owner = strings.SplitN(rp, "/", 2)[0]
	}
	repoSlug := strings.ReplaceAll(rp, "/", "-")
	if toks, ok := st["tokens"].([]any); ok {
		for _, item := range toks {
			tok, ok := item.(map[string]any)
			if !ok {
				continue
			}
			nm, tokRepo, pb := lw(tok["name"]), lw(tok["repo"]), strings.TrimSpace(strVal(tok["problem"]))
			if pb == "" {
				continue
			}
			repoMatch := (tokRepo != "" && tokRepo == rp) ||
				(repoSlug != "" && strings.Contains(nm, repoSlug)) ||
				(owner != "" && (strings.Contains(nm, "-"+owner+".") || strings.HasSuffix(nm, "-"+owner) || strings.HasPrefix(nm, owner+".") || nm == owner))
			if repoMatch || pb == "short" {
				return blocked(nm + ":" + pb), nil
			}
		}
	}

	harnesses := asMap(st["harnesses"])
	act := firstNonEmpty(strVal(opts["harness"]), strVal(st["active_harness"]))
	targets := harnesses
	if act != "" {
		if info, exists := harnesses[act]; exists {
			targets = map[string]any{act: info}
		}
	}
	tKeys := make([]string, 0, len(targets))
	for k := range targets {
		tKeys = append(tKeys, k)
	}
	sort.Strings(tKeys)
	for _, hn := range tKeys {
		if info, ok := targets[hn].(map[string]any); ok && lw(info["state"]) == "fault" {
			return blocked(hn + ":fault"), nil
		}
	}

	head := strings.ToLower(firstNonEmpty(strVal(ctxMap["head_sha"]), strVal(pr["head_sha"])))
	allowSkippedLowRisk := boolOpt(opts, "allow_skipped_low_risk", false)
	trusted, prAuthor := trustedSet(opts), strings.TrimSpace(lw(pr["author"]))
	isTrusted := func(entry map[string]any) bool {
		login := strings.TrimSpace(lw(entry["author"]))
		if login == "" {
			return false
		}
		if len(trusted) > 0 {
			return trusted[login]
		}
		return (boolOpt(entry, "is_bot", false) || strings.HasSuffix(login, "[bot]")) && (prAuthor == "" || login != prAuthor)
	}

	type reviewItem struct{ ts, body, oid, rstate string }
	var items []reviewItem
	if revs, ok := pr["reviews"].([]any); ok {
		for _, x := range revs {
			if rv, ok := x.(map[string]any); ok && rv != nil {
				stateUp := strings.ToUpper(strVal(rv["state"]))
				if isTrusted(rv) && stateUp != "DISMISSED" {
					items = append(items, reviewItem{strVal(rv["submitted_at"]), strVal(rv["body"]), strVal(rv["commit_oid"]), stateUp})
				}
			}
		}
	}
	if cms, ok := pr["comments"].([]any); ok {
		for _, x := range cms {
			if cm, ok := x.(map[string]any); ok && cm != nil && isTrusted(cm) {
				items = append(items, reviewItem{ts: strVal(cm["created_at"]), body: strVal(cm["body"])})
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		vi, ni := parseTSKey(items[i].ts)
		vj, nj := parseTSKey(items[j].ts)
		if vi != vj {
			return vi < vj
		}
		return ni < nj
	})

	findingSet, latest := map[string]bool{}, ""
	for _, it := range items {
		m, hasMarker, data := mkRe.FindStringSubmatch(it.body), false, map[string]any{}
		if len(m) > 1 {
			var parsed map[string]any
			if json.Unmarshal([]byte(m[1]), &parsed) == nil && parsed != nil {
				data, hasMarker = parsed, true
			}
		}
		sha := strings.ToLower(firstNonEmpty(strVal(data["sha"]), it.oid))
		verdict := ""
		if hasMarker {
			verdict = lw(data["verdict"])
		} else if it.rstate == "CHANGES_REQUESTED" && strings.Contains(it.body, legacyMarker) {
			verdict = "findings"
		}
		if (verdict == "findings" || (it.rstate == "CHANGES_REQUESTED" && hasMarker)) && sha != "" {
			findingSet[sha] = true
		}
		if verdict != "" && shaHit(sha, head) {
			latest = verdict
		}
	}

	fcs := make([]string, 0, len(findingSet))
	for sha := range findingSet {
		fcs = append(fcs, sha)
	}
	sort.Strings(fcs)

	status := "WAIT"
	switch latest {
	case "clean":
		status = "CLEAN"
	case "skipped_low_risk":
		if allowSkippedLowRisk {
			status = "CLEAN"
		} else {
			status = "NEEDS_OWNER"
		}
	case "findings":
		status = "FINDINGS"
	case "refused_size":
		status = "REFUSED_SIZE"
	}
	return map[string]any{"status": status, "reason": firstNonEmpty(latest, "awaiting"), "finding_commits": fcs, "health": h}, nil
}

func (a *autoReviewApp) formatRollupBypassMarker(params map[string]any) (any, error) {
	marker := fmt.Sprintf(`<!-- auto-review: {"sha":"%s","verdict":"clean","source":"pr-gate-rollup","slices":%d} -->`, strVal(params["head_sha"]), intOpt(params, "slice_count", 0))
	return map[string]any{"marker": marker}, nil
}

func main() { os.Exit(sdk.RunCLI(newAutoReviewApp(nil).sdkApp, os.Args[1:], os.Stdin, os.Stdout)) }
