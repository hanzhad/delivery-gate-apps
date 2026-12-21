// Package adotransport implements transport dispatch, project root resolution, and JSON/IPC execution for agent-devcontainers-orchestrator.
package adotransport

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hanzhad/delivery-gate-apps/apps/agent-devcontainers-orchestrator/adostate"
	"github.com/hanzhad/delivery-gate/sdk"
)

const DefaultEngine = "devcontainer-orchestrator"

var (
	ownerRepoRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	containerRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	winDriveRe     = regexp.MustCompile(`^[a-zA-Z]:`)
	badPrefixRe    = regexp.MustCompile(`(?i)^(?://wsl(?:\.localhost|\$)|/mnt/[a-zA-Z]/)`)
	safeShellArgRe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
	rootMarkers    = []string{"/ideaprojects/", "/projects/", "/repos/", "/workspace/", "/workspaces/"}
	wslErrMarkers  = []string{"dockerdesktoplinuxengine", "cannot connect to the docker daemon", "the system cannot find the file specified"}
)

// Runner executes a transport command and returns exit code, stdout, stderr, and spawn error.
type Runner func(cmd []string, stdin string, timeoutSec int) (int, string, string, error)

// Client manages transport configuration, project root resolution, and daemon RPC calls.
type Client struct {
	Runner          Runner
	Transport       string
	SSHTarget       string
	EngineContainer string
	EngineBin       string
	ProjectsRoot    string
	StateDir        string
	TokensDir       string
	Repo            string
	ConfiguredRoot  string
	useWSLFallback  bool
}

// New constructs a Client with default docker transport settings.
func New(runner Runner) *Client {
	return &Client{
		Runner:          runner,
		Transport:       "docker",
		EngineContainer: DefaultEngine,
		EngineBin:       DefaultEngine,
		ProjectsRoot:    "/projects",
	}
}

// Configure validates and applies app options and environment overrides.
func (c *Client) Configure(opts map[string]any, env map[string]string) error {
	tr := strings.ToLower(strings.TrimSpace(firstNonEmpty(strVal(opts["transport"]), os.Getenv("AGENT_DEVCONTAINERS_TRANSPORT"))))
	ssh := strings.TrimSpace(firstNonEmpty(strVal(opts["ssh_target"]), os.Getenv("AGENT_DEVCONTAINERS_SSH_TARGET")))
	if tr == "" {
		switch strings.ToLower(ssh) {
		case "local":
			tr, ssh = "local", "local"
		case "wsl":
			tr, ssh = "wsl", ""
		case "", "docker":
			tr, ssh = "docker", ""
		default:
			tr = "ssh"
		}
	}
	if !slices.Contains([]string{"local", "docker", "wsl", "ssh"}, tr) {
		return sdk.NewError(sdk.ErrCodeConfigError, "unsupported transport: "+tr, nil)
	}
	if tr == "ssh" && (ssh == "" || strings.HasPrefix(ssh, "-") || strings.ContainsAny(ssh, " \t\n\x00")) {
		return sdk.NewError(sdk.ErrCodeConfigError, "invalid ssh_target", nil)
	}
	ec := strings.TrimSpace(firstNonEmpty(strVal(opts["engine_container"]), os.Getenv("DEVCONTAINER_ORCHESTRATOR_CONTAINER"), DefaultEngine))
	eb := strings.TrimSpace(firstNonEmpty(strVal(opts["engine_bin"]), DefaultEngine))
	if !containerRe.MatchString(ec) || eb == "" || strings.ContainsAny(eb, " \t\n\x00") {
		return sdk.NewError(sdk.ErrCodeConfigError, "invalid engine_container or engine_bin", nil)
	}
	c.Transport, c.SSHTarget, c.EngineContainer, c.EngineBin, c.useWSLFallback = tr, ssh, ec, eb, false
	c.ProjectsRoot = strings.TrimSpace(strVal(opts["projects_root"]))
	if c.ProjectsRoot == "" {
		if tr == "local" {
			c.ProjectsRoot = firstNonEmpty(env["projects_root"], "~/Projects")
		} else {
			c.ProjectsRoot = firstNonEmpty(env["projects_root_override"], "/projects")
		}
	}
	if tr == "local" {
		c.ProjectsRoot = expandHome(c.ProjectsRoot)
	}
	c.StateDir = firstNonEmpty(env["state_dir"], os.Getenv("PR_GATE_STATE_DIR"))
	if c.StateDir == "" {
		if home := firstNonEmpty(env["home_dir"], os.Getenv("DELIVERY_GATE_HOME")); home != "" {
			c.StateDir = filepath.Join(home, "state")
		}
	}
	c.TokensDir = ""
	if c.StateDir != "" {
		c.TokensDir = filepath.Join(c.StateDir, "agent-devcontainers-tokens")
	}
	return nil
}

// ResolveRoot normalizes a project path or owner/repo slug for the configured transport.
func (c *Client) ResolveRoot(raw string) (string, error) {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if strings.ContainsRune(raw, 0) || norm == "" || badPrefixRe.MatchString(norm) || slices.Contains(strings.Split(norm, "/"), "..") {
		return "", sdk.ErrInvalid("disallowed path: "+raw)
	}
	if ownerRepoRe.MatchString(norm) {
		return norm, nil
	}
	remote, slug, rname := c.Transport != "local", "", ""
	if remote && ownerRepoRe.MatchString(c.Repo) {
		slug, rname = c.Repo, strings.ToLower(strings.SplitN(c.Repo, "/", 2)[1])
	}
	lo := strings.ToLower(strings.TrimRight(norm, "/"))
	cfgN := strings.ToLower(strings.TrimRight(strings.ReplaceAll(c.ConfiguredRoot, "\\", "/"), "/"))
	if slug != "" && (norm == "." || (cfgN != "" && lo == cfgN) || lo == rname || strings.HasSuffix(lo, "/"+strings.ToLower(slug))) {
		return slug, nil
	}
	pick := func(tail string) string {
		if remote && ownerRepoRe.MatchString(tail) {
			return tail
		}
		if slug != "" && strings.ToLower(tail) == rname {
			return slug
		}
		return path.Join(strings.ReplaceAll(c.ProjectsRoot, "\\", "/"), tail)
	}
	for _, mk := range rootMarkers {
		if idx := strings.LastIndex(lo, mk); idx >= 0 {
			if tail := strings.Trim(norm[idx+len(mk):], "/"); tail != "" {
				return pick(tail), nil
			}
		}
	}
	if !remote {
		if strings.HasPrefix(norm, "~") {
			return expandHome(norm), nil
		}
		if !strings.HasPrefix(norm, "/") && !winDriveRe.MatchString(norm) {
			return filepath.Join(expandHome(c.ProjectsRoot), strings.Trim(norm, "/")), nil
		}
		return norm, nil
	}
	if winDriveRe.MatchString(norm) {
		if tail := strings.Trim(strings.SplitN(norm, ":", 2)[1], "/"); tail != "" {
			return pick(path.Base(tail)), nil
		}
		return "", sdk.ErrInvalid("disallowed path: "+raw)
	}
	if strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "~") {
		if slug != "" && strings.ToLower(path.Base(norm)) == rname {
			return slug, nil
		}
		return norm, nil
	}
	return pick(strings.Trim(norm, "/")), nil
}

func (c *Client) buildCmd(devArgs []string) []string {
	switch c.Transport {
	case "local":
		return append([]string{c.EngineBin}, devArgs...)
	case "wsl":
		return append([]string{"wsl.exe", "-e", "docker", "exec", "-i", c.EngineContainer, c.EngineBin}, devArgs...)
	case "ssh":
		return []string{"ssh", "-T", "-o", "BatchMode=yes", c.SSHTarget, "docker exec -i " + posixQuote(c.EngineContainer) + " " + joinPOSIX(append([]string{c.EngineBin}, devArgs...))}
	default:
		base := []string{"docker", "exec", "-i", c.EngineContainer, c.EngineBin}
		if c.useWSLFallback {
			base = append([]string{"wsl.exe", "-e"}, base...)
		}
		return append(base, devArgs...)
	}
}

func (c *Client) dispatch(devArgs []string, stdin string, timeoutSec int, run func([]string) (int, string, string, error)) (int, string, string, error) {
	cmd := c.buildCmd(devArgs)
	if c.Runner != nil {
		return c.Runner(cmd, stdin, timeoutSec)
	}
	rc, out, errOut, err := run(cmd)
	if c.Transport == "docker" && !c.useWSLFallback && runtime.GOOS == "windows" && (err != nil || (rc != 0 && containsAnyLower(errOut, wslErrMarkers))) {
		if _, lpErr := exec.LookPath("wsl.exe"); lpErr == nil {
			c.useWSLFallback = true
			return run(append([]string{"wsl.exe", "-e"}, cmd...))
		}
	}
	return rc, out, errOut, err
}

// Exec runs devcontainer-orchestrator arguments over the configured transport.
func (c *Client) Exec(devArgs []string, stdin string, timeoutSec int) (int, string, string, error) {
	return c.dispatch(devArgs, stdin, timeoutSec, func(argv []string) (int, string, string, error) {
		ctx := context.Background()
		if timeoutSec > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
			defer cancel()
		}
		p := exec.CommandContext(ctx, argv[0], argv[1:]...)
		if stdin != "" {
			p.Stdin = strings.NewReader(stdin)
		}
		var outBuf, errBuf bytes.Buffer
		p.Stdout, p.Stderr = &outBuf, &errBuf
		err := p.Run()
		if ctx.Err() != nil {
			return 1, outBuf.String(), errBuf.String(), ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), outBuf.String(), errBuf.String(), nil
		}
		if err != nil {
			return 1, outBuf.String(), errBuf.String(), err
		}
		return 0, outBuf.String(), errBuf.String(), nil
	})
}

// ExecIPC runs a single-roundtrip IPC command, keeping stdin open until the first response line arrives.
func (c *Client) ExecIPC(devArgs []string, stdin string, timeoutSec int) (int, string, string, error) {
	return c.dispatch(devArgs, stdin, timeoutSec, func(argv []string) (int, string, string, error) {
		ctx := context.Background()
		if timeoutSec > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
			defer cancel()
		}
		p := exec.CommandContext(ctx, argv[0], argv[1:]...)
		stdinPipe, err := p.StdinPipe()
		if err != nil {
			return 1, "", "", err
		}
		stdoutPipe, err := p.StdoutPipe()
		if err != nil {
			return 1, "", "", err
		}
		var errBuf bytes.Buffer
		p.Stderr = &errBuf
		if err := p.Start(); err != nil {
			return 1, "", "", err
		}
		var closeOnce sync.Once
		closeStdin := func() {
			closeOnce.Do(func() {
				_ = stdinPipe.Close()
			})
		}
		defer closeStdin()

		if stdin != "" {
			if _, writeErr := io.WriteString(stdinPipe, stdin); writeErr != nil {
				closeStdin()
			}
		}

		reader := bufio.NewReader(stdoutPipe)
		var out string
		for {
			line, readErr := reader.ReadString('\n')
			if strings.TrimSpace(line) != "" {
				out = line
				break
			}
			if readErr != nil {
				out = line
				break
			}
		}
		closeStdin()

		waitErr := p.Wait()
		if ctx.Err() != nil {
			return 1, out, errBuf.String(), ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			return ee.ExitCode(), out, errBuf.String(), nil
		}
		if waitErr != nil {
			return 1, out, errBuf.String(), waitErr
		}
		return 0, out, errBuf.String(), nil
	})
}

func decodeJSONResult(rc int, out, errOut string, err error, label string) (map[string]any, error) {
	if err != nil {
		return nil, sdk.ErrBlockedInfra(adostate.Redact(err.Error()))
	}
	raw, data := strings.TrimSpace(out), map[string]any{}
	if strings.HasPrefix(raw, "{") {
		_ = json.Unmarshal([]byte(raw), &data)
	}
	if rc != 0 || data["ok"] == false {
		if errObj, ok := data["error"].(map[string]any); ok {
			code, msg := adostate.FormatEngineError(errObj)
			return nil, adostate.MapEngineError(code, msg)
		}
		return nil, adostate.MapEngineError("", adostate.EnrichErrorText(firstNonEmpty(strVal(data["error"]), strings.TrimSpace(errOut), raw, label+" failed")))
	}
	return data, nil
}

// RunJSON executes a JSON-returning engine command and maps failures to sdk.Error.
func (c *Client) RunJSON(args []string, stdin string, timeoutSec int, label string) (map[string]any, error) {
	rc, out, errOut, err := c.Exec(args, stdin, timeoutSec)
	return decodeJSONResult(rc, out, errOut, err, label)
}

// Op runs an `operator <subcmd>` JSON command.
func (c *Client) Op(args []string, stdin string, timeoutSec int) (map[string]any, error) {
	return c.RunJSON(append([]string{"operator"}, args...), stdin, timeoutSec, "operator "+args[0])
}

// IPC invokes the daemon `ipc` JSON-over-stdin endpoint and unwraps the payload object.
func (c *Client) IPC(method string, payload map[string]any, timeoutSec int) (map[string]any, error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	req, _ := json.Marshal(map[string]any{"method": method, "request_id": "dg-" + hex.EncodeToString(b), "payload": payload})
	rc, out, errOut, err := c.ExecIPC([]string{"ipc"}, string(req)+"\n", timeoutSec)
	data, err := decodeJSONResult(rc, out, errOut, err, "ipc "+method)
	if err != nil {
		return nil, err
	}
	if pl, ok := data["payload"].(map[string]any); ok {
		return pl, nil
	}
	return data, nil
}

func posixQuote(arg string) string {
	if arg == "" {
		return "''"
	}
	if safeShellArgRe.MatchString(arg) {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func joinPOSIX(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = posixQuote(a)
	}
	return strings.Join(out, " ")
}

func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

func strVal(v any) string { s, _ := v.(string); return s }
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
func containsAnyLower(s string, subs []string) bool {
	lo := strings.ToLower(s)
	return slices.ContainsFunc(subs, func(k string) bool { return strings.Contains(lo, k) })
}
