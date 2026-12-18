package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	cmdArgKeys        = strings.Fields("CommandLine commandLine command cmd argv")
	shellOps          = fieldSet("&& || ; | &")
	shellBins         = fieldSet("sh bash dash zsh")
	pwshBins          = fieldSet("pwsh powershell")
	gitOptWithVal     = fieldSet("-C -c --git-dir --work-tree --namespace --super-prefix --exec-path")
	gitCommitValFlags = fieldSet("-F --file -C --reuse-message -c --reedit-message --fixup --squash --author --date -t --template -u --untracked-files --cleanup --trailer --pathspec-from-file")
	winDriveRe        = regexp.MustCompile(`^[A-Za-z]:/`)
)

type guardState struct {
	WorkspaceID         string `json:"workspace_id"`
	Branch              string `json:"branch"`
	HasTestWriterCommit bool   `json:"has_test_writer_commit"`
	ConfirmedCommitSHA  string `json:"confirmed_commit_sha"`
	TestWriterSessionID string `json:"test_writer_session_id"`
	UpdatedAt           string `json:"updated_at"`
}

func resolveStateDir(env map[string]string, ctx map[string]any) string {
	expand := func(p string) string {
		if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
			if h, err := os.UserHomeDir(); err == nil {
				return filepath.Join(h, p[1:])
			}
		}
		return p
	}
	if s := firstNonEmpty(strings.TrimSpace(asStr(ctx["state_dir"])), strings.TrimSpace(env["state_dir"]), strings.TrimSpace(os.Getenv("PR_GATE_STATE_DIR"))); s != "" {
		return expand(s)
	}
	if home := firstNonEmpty(strings.TrimSpace(env["home_dir"]), strings.TrimSpace(os.Getenv("DELIVERY_GATE_HOME"))); home != "" {
		return filepath.Join(expand(home), "state")
	}
	uh, _ := os.UserHomeDir()
	return filepath.Join(uh, ".delivery-gate", "state")
}

func stateFilePath(stateDir, wsID, branch string) string {
	sum := sha256.Sum256([]byte(wsID + "\n" + branch))
	return filepath.Join(stateDir, "test_writer_guard", hex.EncodeToString(sum[:])+".json")
}

func checkNoLinks(paths ...string) error {
	for _, p := range paths {
		if info, err := os.Lstat(p); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("symlink disallowed: %s", p)
		}
	}
	return nil
}

func readGuardState(stateDir, filePath, wsID, branch string) (guardState, error) {
	def := guardState{WorkspaceID: wsID, Branch: branch}
	if err := checkNoLinks(stateDir, filepath.Dir(filePath), filePath); err != nil {
		return def, err
	}
	data, err := os.ReadFile(filePath)
	var st guardState
	if err != nil || json.Unmarshal(data, &st) != nil || st.WorkspaceID != wsID || st.Branch != branch {
		return def, nil
	}
	return st, nil
}

func writeGuardState(stateDir, filePath string, st guardState) error {
	parent := filepath.Dir(filePath)
	if err := checkNoLinks(stateDir, parent, filePath); err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(parent, 0o700)
	if err := checkNoLinks(parent, filePath); err != nil {
		return err
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmp := filepath.Join(parent, fmt.Sprintf(".twg-%d-%s", os.Getpid(), hex.EncodeToString(rnd[:])))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	payload, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(payload, '\n')); err != nil || f.Sync() != nil || f.Close() != nil {
		return errors.New("write guard state failed")
	}
	if err = os.Rename(tmp, filePath); err != nil {
		return err
	}
	ok = true
	return nil
}

func baseExe(raw string) string {
	s := strings.ReplaceAll(raw, "\\", "/")
	return strings.TrimSuffix(strings.ToLower(s[strings.LastIndex(s, "/")+1:]), ".exe")
}

func tokenizeShellSegs(text string) [][]string {
	var segs [][]string
	var cur []string
	var buf strings.Builder
	q, wp := false, false
	flush := func() {
		if buf.Len() > 0 || q {
			cur, q, wp = append(cur, buf.String()), false, false
			buf.Reset()
		}
	}
	endSeg := func() {
		flush()
		if len(cur) > 0 {
			segs, cur = append(segs, cur), nil
		}
	}
	for i := 0; i < len(text); {
		ch := text[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r':
			flush()
			i++
		case ch == '\'' || ch == '"':
			q, i = true, i+1
			for i < len(text) && text[i] != ch {
				if ch == '"' && text[i] == '\\' && i+1 < len(text) && strings.ContainsRune("\"\\$`\n", rune(text[i+1])) {
					buf.WriteByte(text[i+1])
					i += 2
				} else {
					buf.WriteByte(text[i])
					i++
				}
			}
			i = min(i+1, len(text))
		case ch == '\\' && i+1 < len(text):
			if s := buf.String(); wp || (!q && len(s) == 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z'))) {
				wp = true
				buf.WriteByte(ch)
				i++
			} else {
				q = true
				buf.WriteByte(text[i+1])
				i += 2
			}
		case ch == '\n' || ch == ';':
			endSeg()
			i++
		case ch == '&' || ch == '|':
			if ch == '&' && i+1 < len(text) && text[i+1] == '>' {
				flush()
				cur, i = append(cur, "&>"), i+2
			} else {
				endSeg()
				if i+1 < len(text) && text[i+1] == ch {
					i += 2
				} else {
					i++
				}
			}
		default:
			buf.WriteByte(ch)
			i++
		}
	}
	endSeg()
	return segs
}

func splitToks(toks []string) [][]string {
	var segs [][]string
	var cur []string
	for _, t := range toks {
		if t == "\n" || shellOps[t] {
			if len(cur) > 0 {
				segs, cur = append(segs, cur), nil
			}
		} else {
			cur = append(cur, t)
		}
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

func hasTestWriterCommitSeg(segs [][]string, depth int) bool {
segLoop:
	for _, cur := range segs {
		for d := 0; depth < 8 && d < 8 && len(cur) > 0; d++ {
			exe, i := baseExe(cur[0]), 1
			switch {
			case exe == "env":
				resplit := false
				for i < len(cur) && (strings.HasPrefix(cur[i], "-") || (strings.Contains(cur[i], "=") && !strings.HasPrefix(cur[i], "="))) {
					if cur[i] == "-u" || cur[i] == "--unset" || cur[i] == "-C" || cur[i] == "--chdir" {
						i += 2
					} else if (cur[i] == "-S" || cur[i] == "--split-string") && i+1 < len(cur) {
						next := []string{"env"}
						for _, seg := range tokenizeShellSegs(cur[i+1]) {
							next = append(next, seg...)
						}
						cur = append(next, cur[i+2:]...)
						resplit = true
						break
					} else {
						i++
					}
				}
				if !resplit {
					cur = cur[min(i, len(cur)):]
				}
			case shellBins[exe]:
				for i < len(cur) && cur[i] != "--" {
					if cur[i] == "-o" || cur[i] == "+o" {
						i += 2
					} else if strings.HasPrefix(cur[i], "-") && !strings.HasPrefix(cur[i], "--") && strings.Contains(cur[i][1:], "c") && i+1 < len(cur) {
						if hasTestWriterCommitSeg(tokenizeShellSegs(cur[i+1]), depth+1) {
							return true
						}
						continue segLoop
					} else if len(cur[i]) > 1 && (cur[i][0] == '-' || cur[i][0] == '+') {
						i++
					} else {
						break
					}
				}
				if i < len(cur) && cur[i] == "--" {
					i++
				}
				cur = cur[min(i, len(cur)):]
			case pwshBins[exe]:
				for i < len(cur) {
					lo := strings.ToLower(cur[i])
					if (lo == "-command" || lo == "-c") && i+1 < len(cur) {
						if hasTestWriterCommitSeg(tokenizeShellSegs(strings.Join(cur[i+1:], " ")), depth+1) {
							return true
						}
						continue segLoop
					}
					if lo == "-file" || lo == "-f" {
						i++
						break
					}
					if lo == "-executionpolicy" || lo == "-ep" {
						i += 2
					} else if strings.HasPrefix(lo, "-") {
						i++
					} else {
						break
					}
				}
				cur = cur[min(i, len(cur)):]
			case exe == "cmd":
				for i < len(cur) && strings.HasPrefix(cur[i], "/") {
					if lo := strings.ToLower(cur[i]); (lo == "/c" || lo == "/k") && i+1 < len(cur) {
						if hasTestWriterCommitSeg(tokenizeShellSegs(strings.Join(cur[i+1:], " ")), depth+1) {
							return true
						}
						continue segLoop
					}
					i++
				}
				cur = cur[min(i, len(cur)):]
			default:
				d = 8
			}
		}
		if isTestWriterCommitCmd(cur) {
			return true
		}
	}
	return false
}

func isTestWriterCommitCmd(seg []string) bool {
	if len(seg) == 0 || baseExe(seg[0]) != "git" {
		return false
	}
	i, sub := 1, ""
	for i < len(seg) && seg[i] != "--" {
		if gitOptWithVal[seg[i]] && i+1 < len(seg) {
			i += 2
		} else if strings.HasPrefix(seg[i], "-") {
			i++
		} else {
			sub, i = strings.ToLower(seg[i]), i+1
			break
		}
	}
	if sub != "commit" {
		return false
	}
	for i < len(seg) && seg[i] != "--" {
		tok := seg[i]
		switch {
		case (tok == "-m" || tok == "--message") && i+1 < len(seg):
			return strings.HasPrefix(seg[i+1], testWriterPrefix)
		case strings.HasPrefix(tok, "--message="):
			return strings.HasPrefix(strings.SplitN(tok, "=", 2)[1], testWriterPrefix)
		case strings.HasPrefix(tok, "-m") && len(tok) > 2:
			return strings.HasPrefix(tok[2:], testWriterPrefix)
		case strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "--") && strings.HasSuffix(tok, "m") && len(tok) > 1 && i+1 < len(seg):
			return strings.HasPrefix(seg[i+1], testWriterPrefix)
		case gitCommitValFlags[tok] && i+1 < len(seg):
			i += 2
		default:
			i++
		}
	}
	return false
}

func hasTestWriterCommit(tokens []string, args any) bool {
	if len(tokens) > 0 {
		return hasTestWriterCommitSeg(splitToks(tokens), 0)
	}
	if m, ok := args.(map[string]any); ok {
		for _, k := range cmdArgKeys {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				return hasTestWriterCommitSeg(tokenizeShellSegs(s), 0)
			}
			if ss := asStrSlice(m[k]); len(ss) > 0 {
				return hasTestWriterCommitSeg(splitToks(ss), 0)
			}
		}
	} else if ss := asStrSlice(args); len(ss) > 0 {
		return hasTestWriterCommitSeg(splitToks(ss), 0)
	}
	return false
}

func relCandidatePath(raw string, ctx map[string]any, toolName string) string {
	rawS := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	roots := append(asStrSlice(ctx["writable_roots"]), asStr(ctx["project_root"]), asStr(ctx["cwd"]))
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })
	for _, r := range roots {
		if nr := strings.TrimRight(strings.TrimSpace(strings.ReplaceAll(r, "\\", "/")), "/"); nr != "" {
			pfx := nr + "/"
			if (winDriveRe.MatchString(nr) && strings.HasPrefix(strings.ToLower(rawS), strings.ToLower(pfx))) || strings.HasPrefix(rawS, pfx) {
				rawS = rawS[len(pfx):]
				break
			}
		}
	}
	if slotRelativeTools[toolName] && !strings.HasPrefix(rawS, "/") {
		pr := strings.TrimRight(strings.TrimSpace(strings.ReplaceAll(asStr(ctx["project_root"]), "\\", "/")), "/")
		if repoDir := pr[strings.LastIndex(pr, "/")+1:]; repoDir != "" && strings.HasPrefix(rawS, repoDir+"/") {
			rawS = rawS[len(repoDir)+1:]
		}
	}
	return normPath(rawS)
}
