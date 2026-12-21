// Package main implements the delivery-gate diff-budget reviewer and hook app (api_version: 1).
package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/hanzhad/delivery-gate/sdk"
)

var (
	zeroLockfiles = fieldSet("package-lock.json npm-shrinkwrap.json yarn.lock pnpm-lock.yaml Cargo.lock " +
		"poetry.lock Pipfile.lock uv.lock pdm.lock go.sum Gemfile.lock composer.lock " +
		"flake.lock bun.lock bun.lockb mix.lock pubspec.lock Podfile.lock packages.lock.json gradle.lockfile")
	defaultZeroGlobs = strings.Fields("docs/** **/*.md **/*.mdx LICENSE* CHANGELOG* **/fixtures/** **/testdata/** **/__fixtures__/** **/__snapshots__/** **/*.snap **/*.golden")
	defaultTestGlobs = strings.Fields("**/test/** **/tests/** **/__tests__/** **/__mocks__/** **/spec/** **/specs/** **/e2e/** test_* test-* *_test.* *.test.* *.spec.* *_spec.*")
	intKeys          = []string{"max_prod_lines", "max_prod_bytes", "max_test_lines", "max_test_bytes", "max_zero_bucket_bytes"}
	globKeys         = []string{"test_globs", "generated_globs", "fixture_globs"}
	gitEscapes       = map[byte]byte{'n': '\n', 'r': '\r', 't': '\t', '\\': '\\', '"': '"'}
	hunkRe           = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	gitHdrRe         = regexp.MustCompile(`^diff --git (?:"([^"]+)"|(a/.+?)) (?:"([^"]+)"|(b/.+))$`)
	globTokRe        = regexp.MustCompile(`\*\*/|\*\*|\*|\?|.`)
	globCache        sync.Map
)

type diffFile struct {
	Path, Patch                      string
	Additions, Deletions, AddedBytes int
}
type policy struct {
	MaxProdLines, MaxProdBytes, MaxTestLines, MaxTestBytes, MaxZeroBucketBytes int
	TestGlobs, GeneratedGlobs, FixtureGlobs                                    []string
	SkipOnRollup                                                               bool
}
type budgetEntry struct {
	Path       string `json:"path"`
	Bucket     string `json:"bucket"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	AddedBytes int    `json:"added_bytes"`
}
type budgetSummary struct {
	ZeroLines, ZeroBytes, TestLines, TestBytes, ProdLines, ProdBytes int
	ExceededBucket                                                   string
	Buckets                                                          map[string]map[string]int
	TopFiles                                                         []budgetEntry
}

func (s budgetSummary) exceededAny() any {
	if s.ExceededBucket == "" {
		return nil
	}
	return s.ExceededBucket
}
func (s budgetSummary) toMap() map[string]any {
	return map[string]any{
		"zero_lines": s.ZeroLines, "zero_bytes": s.ZeroBytes, "test_lines": s.TestLines, "test_bytes": s.TestBytes,
		"prod_lines": s.ProdLines, "prod_bytes": s.ProdBytes, "exceeded_bucket": s.exceededAny(), "buckets": s.Buckets, "top_files": s.TopFiles,
	}
}
func (s budgetSummary) details() map[string]any {
	return map[string]any{"exceeded_bucket": s.exceededAny(), "buckets": s.Buckets, "top_files": s.TopFiles, "diff_budget": s.toMap()}
}
func (s budgetSummary) cleanReason() string {
	return fmt.Sprintf("prod=%dL/%dB test=%dL/%dB zero=%dB", s.ProdLines, s.ProdBytes, s.TestLines, s.TestBytes, s.ZeroBytes)
}

func fieldSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
}
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}
func normPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	return strings.TrimLeft(s, "/")
}
func matchGlob(p, pattern string) bool {
	norm, pat := normPath(p), normPath(pattern)
	if !strings.Contains(pat, "/") {
		norm = norm[strings.LastIndex(norm, "/")+1:]
	}
	if cached, ok := globCache.Load(pat); ok {
		return cached.(*regexp.Regexp).MatchString(norm)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + globTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if rep, ok := toks[s]; ok {
			return rep
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	globCache.Store(pat, re)
	return re.MatchString(norm)
}
func anyGlob(norm string, lists ...[]string) bool {
	for _, list := range lists {
		for _, g := range list {
			if matchGlob(norm, g) {
				return true
			}
		}
	}
	return false
}
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
func unquoteGitPath(raw string, stripAB bool) string {
	text := strings.TrimSpace(raw)
	if idx := strings.IndexByte(text, '\t'); idx >= 0 {
		text = text[:idx]
	}
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		inner := text[1 : len(text)-1]
		out := make([]byte, 0, len(inner))
		for i := 0; i < len(inner); i++ {
			if inner[i] != '\\' || i+1 >= len(inner) {
				out = append(out, inner[i])
				continue
			}
			if i+3 < len(inner) && inner[i+1] >= '0' && inner[i+1] <= '7' && inner[i+2] >= '0' && inner[i+2] <= '7' && inner[i+3] >= '0' && inner[i+3] <= '7' {
				if val, err := strconv.ParseUint(inner[i+1:i+4], 8, 8); err == nil {
					out = append(out, byte(val))
					i += 3
					continue
				}
			}
			if rep, ok := gitEscapes[inner[i+1]]; ok {
				out = append(out, rep)
				i++
			} else {
				out = append(out, inner[i])
			}
		}
		text = strings.ToValidUTF8(string(out), "\uFFFD")
	}
	if stripAB && (strings.HasPrefix(text, "a/") || strings.HasPrefix(text, "b/")) {
		return text[2:]
	}
	return text
}

func parseUnifiedDiff(diffText string) []diffFile {
	type curRec struct {
		ho, hn, old, newP string
		add, del, bytes   int
		lines             []string
	}
	var files []diffFile
	var cur *curRec
	inHunk, oldRem, newRem := false, 0, 0
	push := func(ho, hn string) *curRec {
		if cur != nil {
			if p := firstNonEmpty(cur.newP, cur.old, cur.hn, cur.ho); p != "" {
				files = append(files, diffFile{Path: normPath(p), Additions: cur.add, Deletions: cur.del, AddedBytes: cur.bytes, Patch: strings.Join(cur.lines, "\n")})
			}
		}
		inHunk, oldRem, newRem = false, 0, 0
		cur = &curRec{ho: ho, hn: hn}
		return cur
	}
	for _, line := range splitLines(diffText) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			ho, hn := "", ""
			if m := gitHdrRe.FindStringSubmatch(line); m != nil {
				ho, hn = unquoteGitPath(firstNonEmpty(m[1], m[2]), true), unquoteGitPath(firstNonEmpty(m[3], m[4]), true)
			}
			rec := push(ho, hn)
			rec.lines = append(rec.lines, line)
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			oldRem, newRem, inHunk = 1, 1, true
			if hm := hunkRe.FindStringSubmatch(line); hm != nil {
				if hm[2] != "" {
					oldRem, _ = strconv.Atoi(hm[2])
				}
				if hm[4] != "" {
					newRem, _ = strconv.Atoi(hm[4])
				}
			}
			cur.lines = append(cur.lines, line)
		case inHunk && cur != nil:
			cur.lines = append(cur.lines, line)
			switch {
			case strings.HasPrefix(line, "+"):
				cur.add++
				cur.bytes += len(line) - 1
				newRem--
			case strings.HasPrefix(line, "-"):
				cur.del++
				oldRem--
			case strings.HasPrefix(line, " ") || line == "":
				oldRem--
				newRem--
			}
			inHunk = oldRem > 0 || newRem > 0
		case strings.HasPrefix(line, "--- "):
			needPush := cur == nil
			for i := 0; !needPush && i < len(cur.lines); i++ {
				needPush = strings.HasPrefix(cur.lines[i], "@@ ") || strings.HasPrefix(cur.lines[i], "--- ")
			}
			if needPush {
				cur = push("", "")
			}
			if raw := strings.TrimSpace(line[4:]); !strings.HasPrefix(raw, "/dev/null") {
				cur.old = unquoteGitPath(raw, true)
			} else {
				cur.old = ""
			}
			cur.lines = append(cur.lines, line)
		case cur != nil:
			cur.lines = append(cur.lines, line)
			if strings.HasPrefix(line, "+++ ") {
				if raw := strings.TrimSpace(line[4:]); !strings.HasPrefix(raw, "/dev/null") {
					cur.newP = unquoteGitPath(raw, true)
				}
			} else if strings.HasPrefix(line, "rename to ") || strings.HasPrefix(line, "copy to ") {
				if parts := strings.SplitN(line, " ", 3); len(parts) == 3 {
					cur.newP = unquoteGitPath(parts[2], false)
				}
			}
		}
	}
	push("", "")
	return files
}

func unwrapOptions(src any) map[string]any {
	m, ok := src.(map[string]any)
	if !ok || m == nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if nested, ok := m["options"].(map[string]any); ok {
		maps.Copy(out, nested)
	}
	for k, v := range m {
		if k != "options" {
			out[k] = v
		}
	}
	return out
}
func parseNonNegInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, n >= 0
	case int64:
		return int(n), n >= 0
	case float64:
		return int(n), !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n && n >= 0
	default:
		return 0, false
	}
}
func parseGlobList(key string, v any) ([]string, error) {
	var raw []any
	switch s := v.(type) {
	case []string:
		raw = make([]any, len(s))
		for i, g := range s {
			raw[i] = g
		}
	case []any:
		raw = s
	default:
		return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s must be a list of strings", key))
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		g, ok := item.(string)
		if !ok || strings.TrimSpace(g) == "" {
			return nil, sdk.ErrInvalidParams(fmt.Sprintf("%s entries must be non-empty strings", key))
		}
		out = append(out, g)
	}
	return out, nil
}
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	default:
		return true
	}
}
func resolvePolicy(base map[string]any, layers ...any) (policy, error) {
	raw := map[string]any{
		"max_prod_lines": 600, "max_prod_bytes": 49152, "max_test_lines": 1500, "max_test_bytes": 122880,
		"max_zero_bucket_bytes": 2097152, "test_globs": []string{}, "generated_globs": []string{}, "fixture_globs": []string{}, "skip_on_rollup": true,
	}
	for _, src := range append([]any{base}, layers...) {
		for k, v := range unwrapOptions(src) {
			if _, ok := raw[k]; ok {
				raw[k] = v
			}
		}
	}
	ints := map[string]int{}
	for _, k := range intKeys {
		n, ok := parseNonNegInt(raw[k])
		if !ok {
			return policy{}, sdk.ErrInvalidParams(fmt.Sprintf("%s must be a non-negative integer", k))
		}
		ints[k] = n
	}
	globs := map[string][]string{}
	for _, k := range globKeys {
		g, err := parseGlobList(k, raw[k])
		if err != nil {
			return policy{}, err
		}
		globs[k] = g
	}
	return policy{
		MaxProdLines: ints["max_prod_lines"], MaxProdBytes: ints["max_prod_bytes"],
		MaxTestLines: ints["max_test_lines"], MaxTestBytes: ints["max_test_bytes"], MaxZeroBucketBytes: ints["max_zero_bucket_bytes"],
		TestGlobs: globs["test_globs"], GeneratedGlobs: globs["generated_globs"], FixtureGlobs: globs["fixture_globs"],
		SkipOnRollup: truthy(raw["skip_on_rollup"]),
	}, nil
}

func classifyPath(p string, pol policy) string {
	norm := normPath(p)
	if zeroLockfiles[norm[strings.LastIndex(norm, "/")+1:]] || anyGlob(norm, defaultZeroGlobs, pol.FixtureGlobs, pol.GeneratedGlobs) {
		return "zero"
	}
	if anyGlob(norm, defaultTestGlobs, pol.TestGlobs) {
		return "test"
	}
	return "prod"
}
func evaluateBudget(files []diffFile, pol policy) budgetSummary {
	totals := map[string][2]int{"zero": {0, 0}, "test": {0, 0}, "prod": {0, 0}}
	entries := make([]budgetEntry, 0, len(files))
	for _, cf := range files {
		p := normPath(cf.Path)
		bucket := classifyPath(p, pol)
		addL, addB := max(0, cf.Additions), max(0, cf.AddedBytes)
		if addB == 0 && addL > 0 && strings.Contains(cf.Patch, "@@ ") {
			if parts := strings.SplitN("\n"+cf.Patch, "\n@@ ", 2); len(parts) == 2 {
				for _, ln := range splitLines(parts[1]) {
					if strings.HasPrefix(ln, "+") {
						addB += len(ln) - 1
					}
				}
			}
		}
		t := totals[bucket]
		totals[bucket] = [2]int{t[0] + addL, t[1] + addB}
		if addL > 0 || addB > 0 {
			entries = append(entries, budgetEntry{Path: p, Bucket: bucket, Additions: addL, Deletions: max(0, cf.Deletions), AddedBytes: addB})
		}
	}
	exceeded := ""
	switch {
	case totals["prod"][0] > pol.MaxProdLines || totals["prod"][1] > pol.MaxProdBytes:
		exceeded = "prod"
	case totals["test"][0] > pol.MaxTestLines || totals["test"][1] > pol.MaxTestBytes:
		exceeded = "test"
	case totals["zero"][1] > pol.MaxZeroBucketBytes:
		exceeded = "zero"
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if (a.Bucket == exceeded) != (b.Bucket == exceeded) {
			return a.Bucket == exceeded
		}
		if exceeded == "zero" {
			if a.AddedBytes != b.AddedBytes {
				return a.AddedBytes > b.AddedBytes
			}
		} else if a.Additions != b.Additions {
			return a.Additions > b.Additions
		}
		if a.AddedBytes != b.AddedBytes {
			return a.AddedBytes > b.AddedBytes
		}
		return a.Path < b.Path
	})
	top := entries
	if len(top) > 10 {
		top = top[:10]
	}
	return budgetSummary{
		ZeroLines: totals["zero"][0], ZeroBytes: totals["zero"][1], TestLines: totals["test"][0], TestBytes: totals["test"][1],
		ProdLines: totals["prod"][0], ProdBytes: totals["prod"][1], ExceededBucket: exceeded, TopFiles: top,
		Buckets: map[string]map[string]int{
			"zero": {"lines": totals["zero"][0], "bytes": totals["zero"][1]},
			"test": {"lines": totals["test"][0], "bytes": totals["test"][1]},
			"prod": {"lines": totals["prod"][0], "bytes": totals["prod"][1]},
		},
	}
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}
func asStr(v any) string { s, _ := v.(string); return s }
func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}
func toDiffFiles(raw any) []diffFile {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]diffFile, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && m != nil {
			out = append(out, diffFile{Path: asStr(m["path"]), Additions: asInt(m["additions"]), Deletions: asInt(m["deletions"]), AddedBytes: asInt(m["added_bytes"]), Patch: asStr(m["patch"])})
		}
	}
	return out
}

var (
	_ sdk.Reviewer          = (*diffBudgetApp)(nil)
	_ sdk.DiffCheckReviewer = (*diffBudgetApp)(nil)
	_ sdk.Hooks             = (*diffBudgetApp)(nil)
	_ sdk.Initializer       = (*diffBudgetApp)(nil)
)

func actionsMetadata() map[string]any {
	return map[string]any{"check": map[string]any{"read_only": true, "mutating": false, "description": "Evaluate unified diff_text against diff budget limits."}}
}
func healthPayload() map[string]any {
	return map[string]any{"diff_budget": map[string]any{"registered": true, "enabled": true}}
}
func actionOutcome(ok bool, exitCode int, status, decision, reason string, summary budgetSummary, verdict map[string]any) sdk.HookOutcome {
	return sdk.HookOutcome{
		Decision: decision, Reason: reason, Verdict: verdict,
		Extra: map[string]any{
			"ok": ok, "exit_code": exitCode, "status": status,
			"exceeded_bucket": summary.exceededAny(), "buckets": summary.Buckets, "top_files": summary.TopFiles, "diff_budget": summary.toMap(), "verdict": verdict,
		},
	}
}

type diffBudgetApp struct {
	defaultOpts map[string]any
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "diff-budget", Version: "0.3.0", Priority: 10, Actions: actionsMetadata()}
}

func appServeOpts(d *diffBudgetApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", d.evaluateRPC),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) { return map[string]any{"marker": nil}, nil }),
	}
}

func newApp() *diffBudgetApp {
	return &diffBudgetApp{defaultOpts: map[string]any{}}
}

func (d *diffBudgetApp) Initialize(_ context.Context, params map[string]any) error {
	d.defaultOpts = maps.Clone(asMap(asMap(params["config"])["options"]))
	return nil
}

func (d *diffBudgetApp) Health(_ context.Context, _ map[string]any) (map[string]any, error) {
	return healthPayload(), nil
}

func (d *diffBudgetApp) Evaluate(ctx context.Context, params map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := d.evaluateRPC(ctx, params)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: asStr(m["status"]), Reason: asStr(m["reason"]), Details: asMap(m["details"])}, nil
}

func (d *diffBudgetApp) DiffCheck(ctx context.Context, params map[string]any) (any, error) {
	return d.RunAction(ctx, "check", params)
}

func (d *diffBudgetApp) evaluateRPC(_ context.Context, params map[string]any) (any, error) {
	pr, ok := params["pr"].(map[string]any)
	if !ok || pr == nil {
		return nil, sdk.ErrInvalidParams("missing pr")
	}
	ctx := asMap(params["context"])
	pol, err := resolvePolicy(d.defaultOpts, ctx["options"])
	if err != nil {
		return nil, err
	}
	h := healthPayload()
	if truthy(ctx["is_rollup"]) && pol.SkipOnRollup {
		return map[string]any{"status": "CLEAN", "reason": "rollup", "finding_commits": []string{}, "health": h}, nil
	}
	summary := evaluateBudget(toDiffFiles(pr["changed_files"]), pol)
	if summary.ExceededBucket != "" {
		return map[string]any{"status": "REFUSED_SIZE", "reason": fmt.Sprintf("bucket '%s' exceeded limit", summary.ExceededBucket), "finding_commits": []string{}, "health": h, "details": summary.details()}, nil
	}
	return map[string]any{"status": "CLEAN", "reason": summary.cleanReason(), "finding_commits": []string{}, "health": h, "details": summary.details()}, nil
}
func (d *diffBudgetApp) RunAction(_ context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	if act := strings.TrimSpace(firstNonEmpty(action, asStr(params["action"]), "check")); act != "check" {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", act), nil)
	}
	ev, args := asMap(params["event"]), asMap(params["arguments"])
	pol, err := resolvePolicy(d.defaultOpts, ev["options"], params["options"], args)
	if err != nil {
		return sdk.HookOutcome{}, err
	}
	rawDiff, hasRawDiff := params["diff_text"]
	if !hasRawDiff || rawDiff == nil {
		if v, exists := args["diff_text"]; exists {
			rawDiff, hasRawDiff = v, v != nil
		} else {
			v, exists := ev["diff_text"]
			rawDiff, hasRawDiff = v, exists && v != nil
		}
	}
	if !hasRawDiff && truthy(ev["is_rollup"]) && pol.SkipOnRollup {
		return actionOutcome(true, 0, "OK", "continue", "rollup", evaluateBudget(nil, pol), nil), nil
	}
	var files []diffFile
	if hasRawDiff {
		files = parseUnifiedDiff(fmt.Sprint(rawDiff))
	} else if prMap := asMap(ev["pr"]); len(prMap) > 0 {
		files = toDiffFiles(prMap["changed_files"])
	} else {
		cwd := strings.TrimSpace(firstNonEmpty(asStr(params["cwd"]), asStr(args["cwd"]), asStr(ev["cwd"]), asStr(ev["project_root"])))
		revRange := strings.TrimSpace(firstNonEmpty(asStr(params["rev_range"]), asStr(args["rev_range"]), asStr(ev["rev_range"])))
		if cwd != "" || revRange != "" {
			diffText, err := runGitDiff(cwd, revRange)
			if err != nil {
				return sdk.HookOutcome{}, err
			}
			files = parseUnifiedDiff(diffText)
		}
	}
	summary := evaluateBudget(files, pol)
	if summary.ExceededBucket != "" {
		reason := fmt.Sprintf("bucket '%s' exceeded limit", summary.ExceededBucket)
		verdict := map[string]any{"exit_code": 5, "status": "PR_TOO_LARGE", "allow_admin": false, "reason": reason, "details": summary.details()}
		return actionOutcome(false, 5, "PR_TOO_LARGE", "tighten", reason, summary, verdict), nil
	}
	return actionOutcome(true, 0, "OK", "continue", summary.cleanReason(), summary, nil), nil
}
func runGitDiff(cwd, revRange string) (string, error) {
	rev := strings.TrimSpace(revRange)
	if strings.HasPrefix(rev, "-") {
		return "", sdk.ErrInvalidParams("rev_range must not start with '-'")
	}
	if rev == "" {
		rev = "HEAD"
	}
	diffArgs := []string{"diff", "--no-color", "--no-ext-diff", "--end-of-options", rev, "--"}
	cmd := exec.Command("git", diffArgs...)
	if dir := strings.TrimSpace(cwd); dir != "" {
		cmd.Dir = dir
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", sdk.ErrBlockedInfra(fmt.Sprintf("git diff failed: %s", msg))
	}
	return outBuf.String(), nil
}

func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
