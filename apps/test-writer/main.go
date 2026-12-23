// Package main implements the delivery-gate test-writer reviewer, hook, and guard app.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hanzhad/delivery-gate/sdk"
)

const testWriterPrefix = "[test-writer] "

var (
	zeroLockfiles      = fieldSet("package-lock.json npm-shrinkwrap.json yarn.lock pnpm-lock.yaml Cargo.lock poetry.lock Pipfile.lock uv.lock pdm.lock go.sum Gemfile.lock composer.lock flake.lock bun.lock bun.lockb mix.lock pubspec.lock Podfile.lock packages.lock.json gradle.lockfile")
	defaultZeroGlobs   = strings.Fields("docs/** **/*.md **/*.mdx LICENSE* CHANGELOG* **/fixtures/** **/testdata/** **/__fixtures__/** **/__snapshots__/** **/*.snap **/*.golden")
	defaultTestGlobs   = strings.Fields("**/test/** **/tests/** **/__tests__/** **/__mocks__/** **/spec/** **/specs/** **/e2e/** test_* test-* *_test.* *.test.* *.spec.* *_spec.*")
	defaultNonProd     = []string{".github/**"}
	hashExts           = fieldSet(".py .sh .bash .zsh .bats .rb .pl .r")
	slashExts          = fieldSet(".js .jsx .ts .tsx .mjs .cjs .rs .go .java .kt .c .h .cc .cpp .cs .swift .dart .php .scala .groovy")
	executableTestExts = fieldSet(".py .sh .bash .zsh .bats .rb .pl .r .js .jsx .ts .tsx .mjs .cjs .rs .go .java .kt .c .cc .cpp .cs .swift .dart .php .scala .groovy .ex .exs .lua")
	mutatingFileTools  = fieldSet("slot_edit slot_write slot_put edit write put write_file edit_file write_to_file replace_file_content multi_replace_file_content delete_file move_file create_file notebook_edit")
	slotRelativeTools  = fieldSet("slot_edit slot_write slot_put edit write put")
	knownMCPTools      = strings.Fields("multi_replace_file_content replace_file_content write_to_file notebook_edit delete_file create_file slot_write write_file slot_edit slot_exec edit_file move_file slot_put write edit exec put")
	pathArgKeys        = strings.Fields("TargetFile target_file AbsolutePath Path path file_path target_path destination dest source src notebook_path remote_path")

	assertionRe   = regexp.MustCompile(`(?:\bassert(?:_[A-Za-z0-9_]+|[A-Z][A-Za-z0-9_]*)?\b|\bexpect\s*\(|pytest\.raises\b|\bt\.(?:Fatal|Error)f?\b|\bshould(?:Be|Equal|Have|Match|Throw)\b|\.to(?:Be|Equal|Have|Match|Throw)\b)`)
	skipMarkerRe  = regexp.MustCompile(`(?:#\s*\[\s*ignore\b|\bpytest\.(?:mark\.)?skip(?:if)?\b|\bunittest\.skip(?:If|Unless)?\b|\bskipTest\s*\(|\bt\.Skip(?:f|Now)?\b|\b(?:xit|xdescribe|xtest)\b|(?:@|\.)skip(?:If|Unless)?\b|\bskip\s*\(|(?:^|[;&|]\s*)skip(?:\s|$))`)
	pyTokRe       = regexp.MustCompile(`(""".*?"""|'''.*?'''|""".*$|'''.*$|#.*$)|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'`)
	hashTokRe     = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|(#.*)$`)
	slashTokRe    = regexp.MustCompile(`"(?:\\.|[^"\\])*"|` + "`" + `(?:\\.|[^` + "`" + `\\])*` + "`" + `|'(?:\\.|[^'\\])*'|(//.*$|/\*.*?\*/|/\*.*$)`)
	rustTokRe     = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])'|(//.*$|/\*.*?\*/|/\*.*$)`)
	mixedTokRe    = regexp.MustCompile(`"(?:\\.|[^"\\])*"|` + "`" + `(?:\\.|[^` + "`" + `\\])*` + "`" + `|'(?:\\.|[^'\\])*'|(//.*$|/\*.*?\*/|/\*.*$|#(?:[^\[].*|$))`)
	globTokRe     = regexp.MustCompile(`\*\*/|\*\*|\*|\?|.`)
	slashStarRe   = regexp.MustCompile(`^\s*\*(?:\s|$)`)
	globCache     sync.Map
	verifyActions = map[string]any{"verify": map[string]any{"read_only": true, "mutating": false, "description": "Validate existing [test-writer] commit and post-test-writer assertions."}}
	healthPayload = map[string]any{"test_writer": map[string]any{"registered": true, "enabled": true}}
)

type SizePolicy struct{ TestGlobs, GeneratedGlobs, FixtureGlobs, NonProdGlobs []string }
type ChangedFile struct {
	Path         string `json:"path"`
	Additions    int    `json:"additions"`
	Status       string `json:"status"`
	PreviousPath string `json:"previous_path"`
	Patch        string `json:"patch"`
}
type CommitInfo struct {
	SHA     string   `json:"sha"`
	Message string   `json:"message"`
	Parents []string `json:"parents"`
}
type TestWriterValidation struct {
	Valid           bool
	CommitSHA       string
	Reason          string
	TestFiles       []string
	AddedAssertions int
}

func fieldSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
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
	if c, ok := globCache.Load(pat); ok {
		return c.(*regexp.Regexp).MatchString(norm)
	}
	toks := map[string]string{"**/": "(?:.+/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
	re := regexp.MustCompile("^" + globTokRe.ReplaceAllStringFunc(pat, func(s string) string {
		if r, ok := toks[s]; ok {
			return r
		}
		return regexp.QuoteMeta(s)
	}) + "$")
	globCache.Store(pat, re)
	return re.MatchString(norm)
}
func anyGlob(norm string, lists ...[]string) bool {
	for _, l := range lists {
		for _, g := range l {
			if matchGlob(norm, g) {
				return true
			}
		}
	}
	return false
}
func classifyPath(p string, policy *SizePolicy) string {
	cfg := policy
	if cfg == nil {
		cfg = &SizePolicy{NonProdGlobs: defaultNonProd}
	}
	norm := normPath(p)
	if zeroLockfiles[norm[strings.LastIndex(norm, "/")+1:]] || anyGlob(norm, defaultZeroGlobs, cfg.FixtureGlobs, cfg.GeneratedGlobs, cfg.NonProdGlobs) {
		return "zero"
	}
	if anyGlob(norm, defaultTestGlobs, cfg.TestGlobs) {
		return "test"
	}
	return "prod"
}
func stripComments(line, ext string, state *string) string {
	if *state != "" {
		c := *state
		if c == "/*" {
			c = "*/"
		}
		idx := strings.Index(line, c)
		if idx < 0 {
			return ""
		}
		*state, line = "", line[idx+len(c):]
	}
	if slashExts[ext] && slashStarRe.MatchString(line) {
		return ""
	}
	re := mixedTokRe
	switch {
	case ext == ".py":
		re = pyTokRe
	case ext == ".rs":
		re = rustTokRe
	case slashExts[ext]:
		re = slashTokRe
	case hashExts[ext]:
		re = hashTokRe
	}
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(line, -1) {
		b.WriteString(line[last:m[0]])
		if m[2] < 0 {
			b.WriteString(line[m[0]:m[1]])
		} else if c := line[m[2]:m[3]]; strings.HasPrefix(c, "/*") && !strings.HasSuffix(c, "*/") {
			*state = "/*"
		} else if len(c) >= 3 && (c[:3] == `"""` || c[:3] == `'''`) && (len(c) < 6 || !strings.HasSuffix(c, c[:3])) {
			*state = c[:3]
		}
		last = m[1]
	}
	b.WriteString(line[last:])
	return b.String()
}
func analyzePatch(patch, p string) (newA, oldA, addedA, skips int, shebang bool) {
	trimmed := strings.TrimSuffix(patch, "\n")
	if trimmed == "" {
		return
	}
	ext, oldSt, newSt, inHunk := strings.ToLower(path.Ext(p)), "", "", false
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			inHunk, oldSt, newSt = true, "", ""
		} else if inHunk && len(line) > 0 && strings.ContainsRune("+- ", rune(line[0])) {
			tag, raw := line[0], line[1:]
			if tag != '-' {
				shebang = shebang || (tag == '+' && strings.HasPrefix(raw, "#!"))
				code := stripComments(raw, ext, &newSt)
				if assertionRe.MatchString(code) {
					newA++
					if tag == '+' {
						addedA++
					}
				}
				if tag == '+' && skipMarkerRe.MatchString(code) {
					skips++
				}
			}
			if tag != '+' && assertionRe.MatchString(stripComments(raw, ext, &oldSt)) {
				oldA++
			}
		}
	}
	return
}
func findTestWriterCommit(commits []CommitInfo) *CommitInfo {
	for i := range commits {
		if strings.HasPrefix(commits[i].Message, testWriterPrefix) {
			return &commits[i]
		}
	}
	return nil
}
func validateTestWriter(commits []CommitInfo, baseToT, tToHead []ChangedFile, policy *SizePolicy) TestWriterValidation {
	cfg := policy
	if cfg == nil {
		cfg = &SizePolicy{NonProdGlobs: defaultNonProd}
	}
	commit := findTestWriterCommit(commits)
	if commit == nil {
		return TestWriterValidation{Reason: "missing [test-writer] commit"}
	}
	fail := func(msg string) TestWriterValidation { return TestWriterValidation{CommitSHA: commit.SHA, Reason: msg} }
	var tTests []string
	tSet, execTests, addedAsserts := map[string]bool{}, 0, 0
	for _, cf := range baseToT {
		p, bucket := normPath(cf.Path), classifyPath(cf.Path, cfg)
		if bucket == "prod" || (cf.PreviousPath != "" && classifyPath(cf.PreviousPath, cfg) == "prod") {
			return fail(fmt.Sprintf("[test-writer] touched prod file '%s'", p))
		}
		if bucket != "test" {
			continue
		}
		newA, _, addedA, skips, shebang := analyzePatch(cf.Patch, p)
		if skips > 0 {
			return fail(fmt.Sprintf("[test-writer] added skip marker in '%s'", p))
		}
		if cf.Status != "removed" {
			if !tSet[p] {
				tTests, tSet[p] = append(tTests, p), true
			}
			ext := strings.ToLower(path.Ext(p))
			if (executableTestExts[ext] || (ext == "" && shebang)) && (cf.Additions > 0 || newA > 0) {
				execTests++
			}
		}
		addedAsserts += addedA
	}
	if execTests < 1 {
		return fail("[test-writer] must touch >= 1 executable test file")
	}
	if addedAsserts < 1 {
		return fail("[test-writer] must add >= 1 non-commented assertion")
	}
	for _, cf := range tToHead {
		p, prev := normPath(cf.Path), normPath(cf.PreviousPath)
		if (cf.Status == "removed" && tSet[p]) || (cf.Status == "renamed" && tSet[prev] && classifyPath(p, cfg) != "test") {
			verb := "moved"
			if cf.Status == "removed" {
				verb = "deleted"
			}
			return fail(fmt.Sprintf("post-[test-writer] %s test file '%s'", verb, firstNonEmpty(prev, p)))
		}
		if tSet[p] || tSet[prev] {
			newA, oldA, _, skips, _ := analyzePatch(cf.Patch, p)
			if skips > 0 {
				return fail(fmt.Sprintf("post-[test-writer] added skip marker in '%s'", p))
			}
			if newA < oldA {
				return fail(fmt.Sprintf("post-[test-writer] decreased assertions in '%s'", p))
			}
		}
	}
	return TestWriterValidation{Valid: true, CommitSHA: commit.SHA, Reason: "ok", TestFiles: tTests, AddedAssertions: addedAsserts}
}
func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}
func asStr(v any) string { s, _ := v.(string); return s }
func asBool(v any) bool  { b, _ := v.(bool); return b }
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
func mergeMaps(ms ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range ms {
		maps.Copy(out, m)
	}
	return out
}
func asStrSlice(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}
func decodeInto(raw, dst any) {
	if b, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(b, dst)
	}
}
func sizePolicyFromOpts(rawOpt map[string]any) *SizePolicy {
	opt := mergeMaps(asMap(rawOpt["options"]), rawOpt)
	delete(opt, "options")
	size := opt
	if sm, ok := opt["size"].(map[string]any); ok && sm != nil {
		size = sm
	}
	np := defaultNonProd
	if rawNP, ok := size["non_prod_globs"]; ok && rawNP != nil {
		np = asStrSlice(rawNP)
	}
	return &SizePolicy{asStrSlice(size["test_globs"]), asStrSlice(size["generated_globs"]), asStrSlice(size["fixture_globs"]), np}
}
func toCommits(raw any) []CommitInfo {
	if m, ok := raw.(map[string]any); ok {
		raw = m["commits"]
	}
	var out []CommitInfo
	decodeInto(raw, &out)
	return out
}
func toChangedFiles(raw any) []ChangedFile {
	if m, ok := raw.(map[string]any); ok {
		if m["files"] != nil {
			raw = m["files"]
		} else {
			raw = m["changed_files"]
		}
	}
	var out []ChangedFile
	decodeInto(raw, &out)
	for i := range out {
		if out[i].Status == "" {
			out[i].Status = "modified"
		}
	}
	return out
}
func tightenContract(reason string, details map[string]any) sdk.HookOutcome {
	return sdk.HookOutcome{Decision: "tighten", Reason: reason, Verdict: map[string]any{"exit_code": 3, "status": "FIX_CONTRACT", "allow_admin": false, "reason": reason, "details": map[string]any{"test_writer": details}}}
}
func comparePair(ctx context.Context, method string, baseParams map[string]any, baseOID, twSHA, headOID string, fallback any) (b2t, t2h []ChangedFile, err error) {
	call := func(b, h string) ([]ChangedFile, error) {
		raw, e := sdk.CallHost(ctx, method, mergeMaps(baseParams, map[string]any{"base_oid": b, "head_oid": h}))
		return toChangedFiles(raw), e
	}
	if baseOID != "" {
		if b2t, err = call(baseOID, twSHA); err != nil {
			return nil, nil, err
		}
	} else {
		b2t = toChangedFiles(fallback)
	}
	if headOID != "" && twSHA != headOID {
		t2h, err = call(twSHA, headOID)
	}
	return b2t, t2h, err
}
func firstParentOf(commits []CommitInfo, tw *CommitInfo) string {
	if len(commits) > 0 && len(commits[0].Parents) > 0 {
		return commits[0].Parents[0]
	}
	if tw != nil && len(tw.Parents) > 0 {
		return tw.Parents[0]
	}
	return ""
}
func extractFilePaths(tokens []string, args any, ctx map[string]any, toolName string) []string {
	var raw []string
	if m, ok := args.(map[string]any); ok {
		for _, k := range pathArgKeys {
			if s := strings.TrimSpace(asStr(m[k])); s != "" {
				raw = append(raw, s)
			}
		}
		raw = append(raw, asStrSlice(m["paths"])...)
	} else {
		raw = tokens
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if s := strings.TrimSpace(p); s != "" && !strings.HasPrefix(s, "-") {
			out = append(out, relCandidatePath(s, ctx, toolName))
		}
	}
	return out
}

var (
	_ sdk.Reviewer    = (*twApp)(nil)
	_ sdk.Hooks       = (*twApp)(nil)
	_ sdk.Guard       = (*twApp)(nil)
	_ sdk.Initializer = (*twApp)(nil)
)

type twApp struct {
	env                                     map[string]string
	defaultOpts                             map[string]any
	defaultRepo, defaultBranch, defaultRoot string
}

func appMeta() sdk.AppMeta {
	return sdk.AppMeta{Name: "test-writer", Version: "0.3.0", CountsTowardBreaker: true, Actions: verifyActions}
}

func appServeOpts(tw *twApp) []sdk.ServeOption {
	return []sdk.ServeOption{
		sdk.WithExtraHandler("reviewer.evaluate", tw.evaluateRPC),
		sdk.WithExtraHandler("reviewer.format_rollup_bypass_marker", func(_ context.Context, _ map[string]any) (any, error) { return map[string]any{"marker": nil}, nil }),
	}
}

func newApp() *twApp {
	return &twApp{env: map[string]string{}, defaultOpts: map[string]any{}, defaultBranch: "main"}
}

func (t *twApp) Initialize(_ context.Context, params map[string]any) error {
	cfg := asMap(params["config"])
	t.defaultRepo = asStr(cfg["repo"])
	t.defaultBranch = firstNonEmpty(asStr(cfg["default_branch"]), "main")
	t.defaultRoot = asStr(cfg["project_root"])
	t.defaultOpts = mergeMaps(asMap(cfg["options"]))
	t.env = map[string]string{}
	for k, v := range asMap(params["env"]) {
		if s := asStr(v); s != "" {
			t.env[k] = s
		}
	}
	return nil
}

func (t *twApp) Health(_ context.Context, _ map[string]any) (map[string]any, error) {
	return healthPayload, nil
}

func (t *twApp) Evaluate(ctx context.Context, params map[string]any) (sdk.ReviewerVerdict, error) {
	raw, err := t.evaluateRPC(ctx, params)
	if err != nil {
		return sdk.ReviewerVerdict{}, err
	}
	m := asMap(raw)
	return sdk.ReviewerVerdict{Status: asStr(m["status"]), Reason: asStr(m["reason"]), Details: m}, nil
}

func (t *twApp) evaluateRPC(callCtx context.Context, params map[string]any) (any, error) {
	pr, ok := params["pr"].(map[string]any)
	if !ok || pr == nil {
		return nil, sdk.ErrInvalidParams("missing pr")
	}
	ctx, h := asMap(params["context"]), healthPayload
	opts := mergeMaps(t.defaultOpts, asMap(ctx["options"]))
	if asBool(ctx["is_rollup"]) || asBool(opts["skip_test_writer"]) {
		reason := "skipped"
		if asBool(ctx["is_rollup"]) {
			reason = "rollup"
		}
		return map[string]any{"status": "CLEAN", "reason": reason, "finding_commits": []string{}, "health": h}, nil
	}
	commits, headSHA, fc := toCommits(pr["commits"]), firstNonEmpty(asStr(ctx["head_sha"]), asStr(pr["head_sha"])), []string{}
	if headSHA != "" {
		fc = []string{headSHA}
	}
	tw := findTestWriterCommit(commits)
	if tw == nil {
		return map[string]any{"status": "FINDINGS", "reason": "no [test-writer]", "finding_commits": fc, "health": h}, nil
	}
	repo := firstNonEmpty(asStr(ctx["repo"]), asStr(pr["repo"]), t.defaultRepo)
	b2t, t2h, err := comparePair(callCtx, "host.forge_compare", map[string]any{"repo": repo}, firstNonEmpty(asStr(pr["base_sha"]), asStr(ctx["base_sha"]), firstParentOf(commits, tw)), tw.SHA, headSHA, pr["changed_files"])
	if err != nil {
		return nil, err
	}
	if res := validateTestWriter(commits, b2t, t2h, sizePolicyFromOpts(opts)); !res.Valid {
		return map[string]any{"status": "FINDINGS", "reason": res.Reason, "finding_commits": fc, "health": h}, nil
	}
	return map[string]any{"status": "CLEAN", "reason": "ok", "finding_commits": []string{}, "health": h}, nil
}
func (t *twApp) RunAction(callCtx context.Context, action string, params map[string]any) (sdk.HookOutcome, error) {
	if act := strings.TrimSpace(firstNonEmpty(action, asStr(params["action"]), "verify")); act != "verify" {
		return sdk.HookOutcome{}, sdk.NewError("UNKNOWN_ACTION", fmt.Sprintf("unknown action: %q", act), nil)
	}
	ev := asMap(params["event"])
	opts := mergeMaps(t.defaultOpts, asMap(ev["options"]), asMap(params["options"]))
	projectRoot, wsID, baseBranch, skipped, pr := firstNonEmpty(asStr(ev["project_root"]), t.defaultRoot, "."), asStr(ev["workspace_id"]), firstNonEmpty(asStr(ev["base_branch"]), t.defaultBranch, "main"), asBool(opts["skip_test_writer"]), asMap(ev["pr"])
	var commits []CommitInfo
	if wsID != "" {
		raw, err := sdk.CallHost(callCtx, "host.workspace_commit_log", map[string]any{"project_root": projectRoot, "workspace_id": wsID, "base_ref": baseBranch})
		if err != nil {
			return sdk.HookOutcome{}, err
		}
		commits = toCommits(raw)
	} else {
		commits = toCommits(pr["commits"])
	}
	if tw := findTestWriterCommit(commits); tw != nil && !skipped {
		lastSHA := tw.SHA
		if len(commits) > 0 {
			lastSHA = commits[len(commits)-1].SHA
		}
		var b2t, t2h []ChangedFile
		var err error
		if wsID != "" {
			b2t, t2h, err = comparePair(callCtx, "host.workspace_compare", map[string]any{"project_root": projectRoot, "workspace_id": wsID}, firstNonEmpty(firstParentOf(commits, tw), baseBranch), tw.SHA, lastSHA, nil)
		} else {
			repo := firstNonEmpty(asStr(ev["repo"]), asStr(pr["repo"]), t.defaultRepo)
			b2t, t2h, err = comparePair(callCtx, "host.forge_compare", map[string]any{"repo": repo}, firstNonEmpty(asStr(pr["base_sha"]), firstParentOf(commits, tw)), tw.SHA, firstNonEmpty(asStr(pr["head_sha"]), asStr(ev["head_sha"]), lastSHA), pr["changed_files"])
		}
		if err != nil {
			return sdk.HookOutcome{}, err
		}
		res := validateTestWriter(commits, b2t, t2h, sizePolicyFromOpts(opts))
		tf := res.TestFiles
		if tf == nil {
			tf = []string{}
		}
		details := map[string]any{"valid": res.Valid, "commit_sha": res.CommitSHA, "reason": res.Reason, "test_files": tf, "added_assertions": res.AddedAssertions}
		if !res.Valid {
			return tightenContract(res.Reason, details), nil
		}
		return sdk.HookOutcome{Decision: "continue", Reason: "ok", Extra: map[string]any{"verdict": nil, "test_writer": details}}, nil
	}
	if asBool(opts["require_commit"]) && !skipped {
		return tightenContract("missing [test-writer] commit", map[string]any{"valid": false, "reason": "missing [test-writer] commit"}), nil
	}
	reason := "no [test-writer] commit"
	if skipped {
		reason = "skipped"
	}
	return sdk.HookOutcome{Decision: "continue", Reason: reason, Extra: map[string]any{"verdict": nil}}, nil
}
func (t *twApp) Eval(callCtx context.Context, params map[string]any) (sdk.GuardResult, error) {
	ctx := asMap(params["context"])
	opts := mergeMaps(t.defaultOpts, asMap(ctx["options"]), asMap(params["options"]))
	if asBool(opts["skip_test_writer"]) {
		return sdk.GuardAllowResult("test-writer skipped via option"), nil
	}
	toolName, args := unwrapToolCall(asStr(params["tool_name"]), params["args"])
	tokens := asStrSlice(params["tokens"])
	wsID, branch, sessionID := asStr(ctx["workspace_id"]), asStr(ctx["branch"]), asStr(ctx["session_id"])
	stateDir := resolveStateDir(t.env, ctx)
	statePath := stateFilePath(stateDir, wsID, branch)
	if hasTestWriterCommit(tokens, args) {
		if sessionID != "" {
			st, err := readGuardState(stateDir, statePath, wsID, branch)
			if err != nil {
				return sdk.GuardResult{}, sdk.NewError(sdk.ErrCodePermissionDenied, err.Error(), nil)
			}
			st.TestWriterSessionID, st.UpdatedAt = sessionID, time.Now().UTC().Format(time.RFC3339Nano)
			if err := writeGuardState(stateDir, statePath, st); err != nil {
				return sdk.GuardResult{}, sdk.NewError(sdk.ErrCodePermissionDenied, err.Error(), nil)
			}
		}
		return sdk.GuardAllowResult("recorded test-writer session"), nil
	}
	if !mutatingFileTools[toolName] {
		return sdk.GuardAllowResult(""), nil
	}
	paths := extractFilePaths(tokens, args, ctx, toolName)
	if len(paths) == 0 {
		return sdk.GuardAllowResult(""), nil
	}
	pol, hasProd := sizePolicyFromOpts(opts), false
	for _, p := range paths {
		if classifyPath(p, pol) == "prod" {
			hasProd = true
			break
		}
	}
	if !hasProd {
		return sdk.GuardAllowResult("non-prod path"), nil
	}
	st, err := readGuardState(stateDir, statePath, wsID, branch)
	if err != nil {
		return sdk.GuardResult{}, sdk.NewError(sdk.ErrCodePermissionDenied, err.Error(), nil)
	}
	if !st.HasTestWriterCommit {
		cbParams := map[string]any{"base_ref": firstNonEmpty(asStr(opts["default_branch"]), t.defaultBranch, "main")}
		if pr := asStr(ctx["project_root"]); pr != "" {
			cbParams["project_root"] = pr
		}
		if wsID != "" {
			cbParams["workspace_id"] = wsID
		}
		rawLog, err := sdk.CallHost(callCtx, "host.workspace_commit_log", cbParams)
		if err != nil {
			msg := err.Error()
			var pe *sdk.Error
			if errors.As(err, &pe) {
				msg = pe.Message
			}
			return sdk.GuardDenyResult(fmt.Sprintf("Production edit blocked: unable to verify '[test-writer] ' commit (%s).", msg)), nil
		}
		if tw := findTestWriterCommit(toCommits(rawLog)); tw != nil {
			st.HasTestWriterCommit, st.ConfirmedCommitSHA, st.UpdatedAt = true, tw.SHA, time.Now().UTC().Format(time.RFC3339Nano)
			if err := writeGuardState(stateDir, statePath, st); err != nil {
				return sdk.GuardResult{}, sdk.NewError(sdk.ErrCodePermissionDenied, err.Error(), nil)
			}
		}
	}
	if !st.HasTestWriterCommit {
		return sdk.GuardDenyResult("Production edit blocked: create a '[test-writer] ' commit before editing production files."), nil
	}
	if st.TestWriterSessionID != "" && sessionID == st.TestWriterSessionID {
		return sdk.GuardDenyResult("Same-session violation: test-writer session cannot modify production files; use a separate implementation session."), nil
	}
	return sdk.GuardAllowResult("ok"), nil
}
func stripToolPrefix(s string) string {
	s = strings.TrimSpace(s)
	s = s[strings.LastIndex(s, ":")+1:]
	if i := strings.LastIndex(s, "__"); i >= 0 {
		return s[i+2:]
	}
	return s
}
func unwrapToolCall(toolName string, args any) (string, any) {
	tn, cur := stripToolPrefix(toolName), args
	if tn == "call_mcp_tool" {
		if m, ok := cur.(map[string]any); ok {
			if inner := firstNonEmpty(asStr(m["ToolName"]), asStr(m["tool_name"]), asStr(m["name"])); inner != "" {
				tn = stripToolPrefix(inner)
			}
			ra, ok := m["Arguments"]
			if !ok {
				ra = m["arguments"]
			}
			if s, ok := ra.(string); ok {
				p := map[string]any{}
				_ = json.Unmarshal([]byte(s), &p)
				ra = p
			}
			cur = ra
		}
	}
	if strings.HasPrefix(tn, "mcp_") {
		for _, k := range knownMCPTools {
			if strings.HasSuffix(tn, "_"+k) {
				return k, cur
			}
		}
		if parts := strings.SplitN(tn, "_", 3); len(parts) == 3 && parts[2] != "" {
			return parts[2], cur
		}
	}
	return tn, cur
}
func main() {
	a := newApp()
	os.Exit(sdk.RunCLI(a, appMeta(), os.Args[1:], os.Stdin, os.Stdout, appServeOpts(a)...))
}
