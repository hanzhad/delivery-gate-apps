// Package main implements the delivery-gate archive-ingress-guard guard app.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hanzhad/delivery-gate/sdk"
)

const (
	actionNone        = 0
	actionAsk         = 1
	actionDeny        = 2
	defaultMaxEntries = 10000
	defaultMaxBytes   = 524288000
	maxLinkReadBytes  = 4096
)

var (
	execTools = toSet("bash run_command shell sh zsh terminal run_shell run_shell_command execute_command exec_command powershell pwsh cmd")
	wrappers  = toSet("sudo doas env command exec nohup time")
	hiddenSeg = toSet(".git .vscode .cursor .claude .idea .mcp.json .envrc .npmrc")
	suspExt   = toSet(".exe .dll .bat .cmd .ps1 .vbs .hta .scr .msi .com .pif")
	winDrive  = regexp.MustCompile(`^[A-Za-z]:`)
)

type finding struct {
	rank   int
	reason string
}

type policy struct {
	zipSlipRank, symlinkRank, hiddenRank, bombRank, maxEntries int
	maxBytes                                                   uint64
}

type archiveGuardApp struct{ initOptions map[string]any }

var (
	_ sdk.Guard       = (*archiveGuardApp)(nil)
	_ sdk.Initializer = (*archiveGuardApp)(nil)
)

func appMeta() sdk.AppMeta     { return sdk.AppMeta{Name: "archive-ingress-guard", Version: "0.1.0"} }
func newApp() *archiveGuardApp { return &archiveGuardApp{} }

func (a *archiveGuardApp) Initialize(_ context.Context, params map[string]any) error {
	if opts, ok := params["options"].(map[string]any); ok {
		a.initOptions = opts
	}
	return nil
}

func (a *archiveGuardApp) Eval(_ context.Context, params map[string]any) (sdk.GuardResult, error) {
	toolName, args := unwrapMCPTool(strings.TrimSpace(strVal(params["tool_name"])), mapVal(params["args"]))
	if toolName == "" || !execTools[strings.ToLower(toolName)] {
		return sdk.GuardResult{}, nil
	}
	opts := mergeMaps(a.initOptions, mapVal(params["options"]))
	pol := policy{
		zipSlipRank: modeRank(strVal(opts["zip_slip_mode"]), actionDeny),
		symlinkRank: modeRank(strVal(opts["symlink_mode"]), actionDeny),
		hiddenRank:  modeRank(strVal(opts["hidden_entry_mode"]), actionAsk),
		bombRank:    modeRank(strVal(opts["bomb_mode"]), actionDeny),
		maxEntries:  int(numOpt(opts["max_entries"], defaultMaxEntries)),
		maxBytes:    uint64(numOpt(opts["max_uncompressed_bytes"], defaultMaxBytes)),
	}
	cmd := firstNonEmpty(strVal(args["CommandLine"]), strVal(args["command"]), strVal(args["cmd"]), strVal(args["script"]))
	if strings.TrimSpace(cmd) == "" {
		cmd = strings.Join(strSlice(params["tokens"]), " ")
	}
	if strings.TrimSpace(cmd) == "" {
		return sdk.GuardResult{}, nil
	}
	cwd := firstNonEmpty(strVal(mapVal(params["context"])["cwd"]), strVal(params["cwd"]))
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	var findings []finding
	for _, rawArchive := range extractArchiveArgs(cmd) {
		full := rawArchive
		if !filepath.IsAbs(full) && cwd != "" {
			full = filepath.Join(cwd, full)
		}
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			findings = append(findings, inspectArchive(full, pol)...)
		}
	}
	return mergeFindings(findings), nil
}

func extractArchiveArgs(cmd string) []string {
	var out []string
	for _, toks := range parseCommandSegments(cmd) {
		i := 0
		for i < len(toks) && wrappers[strings.ToLower(baseBin(toks[i]))] {
			i++
			for i < len(toks) && strings.Contains(toks[i], "=") && !strings.HasPrefix(toks[i], "-") {
				i++
			}
		}
		if i >= len(toks) {
			continue
		}
		bin, rest, p := strings.ToLower(baseBin(toks[i])), toks[i+1:], ""
		switch bin {
		case "unzip", "unzip.exe":
			p = findUnzipArchive(rest)
		case "tar", "tar.exe", "bsdtar", "gtar":
			p = findTarArchive(rest)
		case "expand-archive":
			p = findExpandArchive(rest)
		case "7z", "7z.exe", "7za", "7zz":
			p = find7zArchive(rest)
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func findUnzipArchive(args []string) string {
	skip := toSet("-d -x -P -O -I")
	for i := 0; i < len(args); i++ {
		if skip[args[i]] {
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
	}
	return ""
}

func findTarArchive(args []string) string {
	extract, archive := false, ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--extract":
			extract = true
		case strings.HasPrefix(a, "--file="):
			archive = strings.TrimPrefix(a, "--file=")
		case a == "--file" && i+1 < len(args):
			i++
			archive = args[i]
		case strings.HasPrefix(a, "-") && len(a) > 1:
			flags := a[1:]
			extract = extract || strings.ContainsRune(flags, 'x')
			if idx := strings.IndexRune(flags, 'f'); idx >= 0 {
				if idx+1 < len(flags) {
					archive = flags[idx+1:]
				} else if i+1 < len(args) {
					i++
					archive = args[i]
				}
			}
		case i == 0 && strings.ContainsRune(a, 'x'):
			extract = true
			if strings.ContainsRune(a, 'f') && i+1 < len(args) {
				i++
				archive = args[i]
			}
		}
	}
	if extract && archive != "" && archive != "-" {
		return archive
	}
	return ""
}

func findExpandArchive(args []string) string {
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		if (low == "-path" || low == "-literalpath") && i+1 < len(args) {
			return args[i+1]
		}
		if idx := strings.IndexByte(low, ':'); idx > 0 && (low[:idx] == "-path" || low[:idx] == "-literalpath") {
			return args[i][idx+1:]
		}
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

func find7zArchive(args []string) string {
	if len(args) < 2 || (strings.ToLower(args[0]) != "x" && strings.ToLower(args[0]) != "e") {
		return ""
	}
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

func inspectArchive(p string, pol policy) []finding {
	low := strings.ToLower(p)
	if strings.HasSuffix(low, ".zip") {
		return inspectZip(p, pol)
	}
	if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") {
		return inspectTar(p, true, pol)
	}
	if strings.HasSuffix(low, ".tar") {
		return inspectTar(p, false, pol)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	var hdr [4]byte
	n, _ := io.ReadFull(f, hdr[:])
	_ = f.Close()
	if n >= 2 && hdr[0] == 'P' && hdr[1] == 'K' {
		return inspectZip(p, pol)
	}
	if n >= 2 && hdr[0] == 0x1f && hdr[1] == 0x8b {
		return inspectTar(p, true, pol)
	}
	return nil
}

func inspectZip(p string, pol policy) []finding {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil
	}
	defer func() { _ = zr.Close() }()
	var out []finding
	var total uint64
	if len(zr.File) > pol.maxEntries {
		out = append(out, finding{pol.bombRank, fmt.Sprintf("archive entry count exceeds max_entries=%d (TH-101)", pol.maxEntries)})
	}
	for _, f := range zr.File {
		if f.UncompressedSize64 > pol.maxBytes || total > pol.maxBytes-f.UncompressedSize64 {
			out = append(out, finding{pol.bombRank, fmt.Sprintf("archive uncompressed size exceeds max_uncompressed_bytes=%d (TH-101)", pol.maxBytes)})
			break
		}
		total += f.UncompressedSize64
		out = append(out, checkEntryName(f.Name, pol)...)
		if f.Mode()&os.ModeSymlink != 0 {
			if rc, err := f.Open(); err == nil {
				buf, _ := io.ReadAll(io.LimitReader(rc, maxLinkReadBytes))
				_ = rc.Close()
				if target := strings.TrimSpace(string(buf)); isEscapingLink(f.Name, target, false) {
					out = append(out, finding{pol.symlinkRank, fmt.Sprintf("escaping symlink %q -> %q blocked (TH-101)", f.Name, target)})
				}
			}
		}
	}
	return out
}

func inspectTar(p string, gz bool, pol policy) []finding {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = f
	if gz {
		gr, err := gzip.NewReader(f)
		if err != nil {
			return nil
		}
		defer func() { _ = gr.Close() }()
		r = io.LimitReader(gr, int64(pol.maxBytes)+1024*1024)
	}
	tr, count := tar.NewReader(r), 0
	var out []finding
	var total uint64
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if count++; count > pol.maxEntries {
			out = append(out, finding{pol.bombRank, fmt.Sprintf("archive entry count exceeds max_entries=%d (TH-101)", pol.maxEntries)})
			break
		}
		if hdr.Size < 0 || uint64(hdr.Size) > pol.maxBytes || total > pol.maxBytes-uint64(hdr.Size) {
			out = append(out, finding{pol.bombRank, fmt.Sprintf("archive uncompressed size exceeds max_uncompressed_bytes=%d (TH-101)", pol.maxBytes)})
			break
		}
		total += uint64(hdr.Size)
		out = append(out, checkEntryName(hdr.Name, pol)...)
		if (hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink) && isEscapingLink(hdr.Name, hdr.Linkname, hdr.Typeflag == tar.TypeLink) {
			out = append(out, finding{pol.symlinkRank, fmt.Sprintf("escaping link %q -> %q blocked (TH-101)", hdr.Name, hdr.Linkname)})
		}
	}
	return out
}

func checkEntryName(raw string, pol policy) []finding {
	if strings.ContainsRune(raw, 0) {
		return []finding{{pol.zipSlipRank, fmt.Sprintf("archive entry contains null byte: %q (TH-101)", raw)}}
	}
	norm := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(norm, "/") || winDrive.MatchString(norm) {
		return []finding{{pol.zipSlipRank, fmt.Sprintf("absolute archive entry path %q blocked (TH-101)", raw)}}
	}
	segs := strings.Split(norm, "/")
	for _, seg := range segs {
		if seg == ".." {
			return []finding{{pol.zipSlipRank, fmt.Sprintf("zip-slip path traversal %q blocked (TH-101)", raw)}}
		}
	}
	var out []finding
	for i, seg := range segs {
		low := strings.ToLower(seg)
		if hiddenSeg[low] || (low == ".github" && i+1 < len(segs) && strings.ToLower(segs[i+1]) == "workflows") {
			out = append(out, finding{pol.hiddenRank, fmt.Sprintf("hidden IDE/AI/git archive entry %q requires review (TH-101)", raw)})
			break
		}
	}
	if suspExt[strings.ToLower(path.Ext(norm))] {
		out = append(out, finding{pol.hiddenRank, fmt.Sprintf("suspicious executable archive entry %q requires review (TH-101)", raw)})
	}
	return out
}

func isEscapingLink(entryName, target string, isHardlink bool) bool {
	if target == "" {
		return false
	}
	norm := strings.ReplaceAll(target, "\\", "/")
	if strings.HasPrefix(norm, "/") || winDrive.MatchString(norm) {
		return true
	}
	joined := path.Clean(norm)
	if !isHardlink {
		joined = path.Clean(path.Join(path.Dir(strings.ReplaceAll(entryName, "\\", "/")), norm))
	}
	return joined == ".." || strings.HasPrefix(joined, "../")
}

func parseCommandSegments(s string) [][]string {
	var segs [][]string
	var cur []string
	var tok strings.Builder
	var quote rune
	esc, inTok := false, false
	flushTok := func() {
		if inTok {
			cur, inTok = append(cur, tok.String()), false
			tok.Reset()
		}
	}
	flushSeg := func() {
		if flushTok(); len(cur) > 0 {
			segs, cur = append(segs, cur), nil
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if esc {
			tok.WriteByte(ch)
			esc, inTok = false, true
		} else if ch == '\\' && quote != '\'' {
			esc, inTok = true, true
		} else if quote != 0 {
			if rune(ch) == quote {
				quote = 0
			} else {
				tok.WriteByte(ch)
			}
		} else if ch == '\'' || ch == '"' {
			quote, inTok = rune(ch), true
		} else if ch == ';' || ch == '\n' || ch == '|' || ch == '&' {
			flushSeg()
		} else if ch == ' ' || ch == '\t' || ch == '\r' {
			flushTok()
		} else {
			tok.WriteByte(ch)
			inTok = true
		}
	}
	flushSeg()
	return segs
}

func mergeFindings(findings []finding) sdk.GuardResult {
	best, seen, reasons := actionNone, map[string]bool{}, []string(nil)
	for _, f := range findings {
		if f.rank == actionNone {
			continue
		}
		if f.rank > best {
			best, reasons, seen = f.rank, nil, map[string]bool{}
		}
		if f.rank == best && f.reason != "" && !seen[f.reason] {
			seen[f.reason], reasons = true, append(reasons, f.reason)
		}
	}
	if reason := strings.Join(reasons, "; "); best == actionDeny {
		return sdk.GuardDenyResult("archive-ingress-guard: " + reason)
	} else if best == actionAsk {
		return sdk.GuardAskResult("archive-ingress-guard: " + reason)
	}
	return sdk.GuardResult{}
}

func unwrapMCPTool(tool string, args map[string]any) (string, map[string]any) {
	if !strings.EqualFold(tool, "call_mcp_tool") {
		return tool, args
	}
	inner := strings.TrimSpace(firstNonEmpty(strVal(args["ToolName"]), strVal(args["tool_name"]), strVal(args["name"])))
	if inner == "" {
		return tool, args
	}
	for _, k := range []string{"Arguments", "arguments", "args"} {
		if m, ok := args[k].(map[string]any); ok {
			return inner, m
		}
	}
	return inner, map[string]any{}
}

func baseBin(p string) string { return p[strings.LastIndexAny(p, `/\`)+1:] }
func modeRank(raw string, fb int) int {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deny":
		return actionDeny
	case "ask":
		return actionAsk
	}
	return fb
}
func numOpt(v any, fb int64) int64 {
	switch n := v.(type) {
	case int64:
		if n > 0 {
			return n
		}
	case int:
		if n > 0 {
			return int64(n)
		}
	case float64:
		if n > 0 {
			return int64(n)
		}
	}
	return fb
}
func mergeMaps(base, ov map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(ov))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range ov {
		out[k] = v
	}
	return out
}
func toSet(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}
func strSlice(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	var out []string
	if s, ok := v.([]any); ok {
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
	}
	return out
}
func mapVal(v any) map[string]any { m, _ := v.(map[string]any); return m }
func strVal(v any) string         { s, _ := v.(string); return s }
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
func main() { os.Exit(sdk.RunCLI(newApp(), appMeta(), os.Args[1:], os.Stdin, os.Stdout)) }
