// Package sdk implements the stdlib api_version 1 NDJSON-over-stdio app protocol.
package sdk

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"
)

// APIVersion is the supported NDJSON-over-stdio protocol version.
const APIVersion = 1

// Standard protocol and domain error codes.
const (
	ErrCodeBlockedInfra          = "BLOCKED_INFRA"
	ErrCodeInvalid               = "INVALID"
	ErrCodeFindings              = "FINDINGS"
	ErrCodeConfigError           = "CONFIG_ERROR"
	ErrCodeInvalidJSON           = "INVALID_JSON"
	ErrCodeInvalidRequest        = "INVALID_REQUEST"
	ErrCodeInvalidParams         = "INVALID_PARAMS"
	ErrCodeUnsupportedAPIVersion = "UNSUPPORTED_API_VERSION"
	ErrCodeMethodNotFound        = "METHOD_NOT_FOUND"
	ErrCodeProtocolError         = "PROTOCOL_ERROR"
	ErrCodePermissionDenied      = "PERMISSION_DENIED"
	ErrCodeNotFound              = "NOT_FOUND"
	ErrCodeHostUnavailable       = "HOST_UNAVAILABLE"
	ErrCodeHostEOF               = "HOST_EOF"
	ErrCodeHostError             = "HOST_ERROR"
	ErrCodeInternalError         = "INTERNAL_ERROR"
)

// Guard decision actions.
const (
	GuardAllow   = "allow"
	GuardAsk     = "ask"
	GuardDeny    = "deny"
	GuardRewrite = "rewrite"
)

// ProtoError represents a structured JSON-over-stdio error.
type ProtoError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Error returns the formatted error string.
func (e *ProtoError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewError builds a structured ProtoError with an optional details map.
func NewError(code, message string, details map[string]any) *ProtoError {
	var copied map[string]any
	if details != nil {
		copied = maps.Clone(details)
	}
	return &ProtoError{
		Code:    code,
		Message: message,
		Details: copied,
	}
}

// BlockedInfraError builds a BLOCKED_INFRA error for infrastructure failures.
func BlockedInfraError(message string, details map[string]any) *ProtoError {
	return NewError(ErrCodeBlockedInfra, message, details)
}

// InvalidError builds an INVALID error for contract or input validation failures.
func InvalidError(message string, details map[string]any) *ProtoError {
	return NewError(ErrCodeInvalid, message, details)
}

// FindingsError builds a FINDINGS error for policy or review findings.
func FindingsError(message string, details map[string]any) *ProtoError {
	return NewError(ErrCodeFindings, message, details)
}

// ConfigError builds a CONFIG_ERROR error for invalid app configuration.
func ConfigError(message string, details map[string]any) *ProtoError {
	return NewError(ErrCodeConfigError, message, details)
}

// InvalidParamsError builds an INVALID_PARAMS error for malformed method parameters.
func InvalidParamsError(message string, details map[string]any) *ProtoError {
	return NewError(ErrCodeInvalidParams, message, details)
}

// IsBlockedInfra reports whether err is a BLOCKED_INFRA ProtoError.
func IsBlockedInfra(err error) bool {
	var pe *ProtoError
	return errors.As(err, &pe) && pe.Code == ErrCodeBlockedInfra
}

// BlockedInfraVerdict builds a hook verdict envelope for BLOCKED_INFRA (exit_code=7).
func BlockedInfraVerdict(reason string, details map[string]any) map[string]any {
	d := map[string]any{}
	if details != nil {
		d = maps.Clone(details)
	}
	return map[string]any{
		"decision": "tighten",
		"reason":   reason,
		"verdict": map[string]any{
			"exit_code":   7,
			"status":      ErrCodeBlockedInfra,
			"allow_admin": false,
			"reason":      reason,
			"details":     d,
		},
	}
}

// GuardDecision represents a guard.eval decision payload.
type GuardDecision struct {
	Action           string         `json:"action"`
	Reason           string         `json:"reason"`
	RewrittenCommand string         `json:"rewritten_command,omitempty"`
	RewrittenArgs    map[string]any `json:"rewritten_args,omitempty"`
}

// GuardResult wraps an optional GuardDecision for guard.eval responses.
type GuardResult struct {
	Decision *GuardDecision `json:"decision"`
}

// GuardAllowResult returns an allow guard decision.
func GuardAllowResult(reason string) GuardResult {
	return GuardResult{Decision: &GuardDecision{Action: GuardAllow, Reason: reason}}
}

// GuardAskResult returns an ask guard decision.
func GuardAskResult(reason string) GuardResult {
	return GuardResult{Decision: &GuardDecision{Action: GuardAsk, Reason: reason}}
}

// GuardDenyResult returns a deny guard decision.
func GuardDenyResult(reason string) GuardResult {
	return GuardResult{Decision: &GuardDecision{Action: GuardDeny, Reason: reason}}
}

// GuardRewriteResult returns a rewrite guard decision with rewritten command or args.
func GuardRewriteResult(reason, rewrittenCommand string, rewrittenArgs map[string]any) GuardResult {
	var argsCopy map[string]any
	if rewrittenArgs != nil {
		argsCopy = maps.Clone(rewrittenArgs)
	}
	return GuardResult{
		Decision: &GuardDecision{
			Action:           GuardRewrite,
			Reason:           reason,
			RewrittenCommand: rewrittenCommand,
			RewrittenArgs:    argsCopy,
		},
	}
}

// GuardNoMatchResult returns a nil decision indicating no guard match.
func GuardNoMatchResult() GuardResult {
	return GuardResult{Decision: nil}
}

// AppMeta defines static metadata returned during the initialize handshake.
type AppMeta struct {
	Name                string
	Version             string
	Provides            []string
	Capabilities        []string
	ProtectedPathGlobs  []string
	Actions             map[string]map[string]any
	RunLast             bool
	CountsTowardBreaker bool
	EvaluatesOnFindings bool
	Priority            *int
}

// Handler processes a single RPC method call.
type Handler func(params map[string]any) (any, error)

// App dispatches api_version 1 NDJSON requests over stdin and stdout.
type App struct {
	Meta         AppMeta
	AppAlias     string
	Config       map[string]any
	Env          map[string]string
	OnInitialize func(params map[string]any) error

	mu       sync.Mutex
	handlers map[string]Handler
	reader   *bufio.Reader
	writer   io.Writer
	cbSeq    int
}

// NewApp constructs a new App with normalized default metadata.
func NewApp(meta AppMeta) *App {
	if strings.TrimSpace(meta.Name) == "" {
		meta.Name = "app"
	}
	if strings.TrimSpace(meta.Version) == "" {
		meta.Version = "0.1.0"
	}
	return &App{
		Meta:     meta,
		AppAlias: meta.Name,
		Config:   map[string]any{},
		Env:      map[string]string{},
		handlers: map[string]Handler{},
	}
}

// Register binds a method name to a handler function.
func (a *App) Register(method string, h Handler) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handlers[method] = h
}

type responseEnvelope struct {
	APIVersion int             `json:"api_version"`
	ID         json.RawMessage `json:"id"`
	OK         bool            `json:"ok"`
	Result     any             `json:"result,omitempty"`
	Error      *ProtoError     `json:"error,omitempty"`
}

func okEnvelope(id json.RawMessage, result any) responseEnvelope {
	if result == nil {
		result = map[string]any{}
	}
	return responseEnvelope{
		APIVersion: APIVersion,
		ID:         normalizeID(id),
		OK:         true,
		Result:     result,
	}
}

func errEnvelope(id json.RawMessage, pe *ProtoError) responseEnvelope {
	return responseEnvelope{
		APIVersion: APIVersion,
		ID:         normalizeID(id),
		OK:         false,
		Error:      pe,
	}
}

func normalizeID(id json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	return trimmed
}

func (a *App) handleInitialize(params map[string]any) (map[string]any, error) {
	if alias, ok := params["app"].(string); ok && strings.TrimSpace(alias) != "" {
		a.AppAlias = alias
	} else {
		a.AppAlias = a.Meta.Name
	}

	if rawCfg, ok := params["config"].(map[string]any); ok {
		a.Config = maps.Clone(rawCfg)
	} else {
		a.Config = map[string]any{}
	}

	env := map[string]string{}
	if rawEnv, ok := params["env"].(map[string]any); ok {
		for k, v := range rawEnv {
			if v != nil {
				env[k] = fmt.Sprint(v)
			}
		}
	}
	a.Env = env

	if a.OnInitialize != nil {
		if err := a.OnInitialize(params); err != nil {
			return nil, err
		}
	}

	provides := []string{}
	if len(a.Meta.Provides) > 0 {
		provides = append(provides, a.Meta.Provides...)
	}
	globs := []string{}
	if len(a.Meta.ProtectedPathGlobs) > 0 {
		globs = append(globs, a.Meta.ProtectedPathGlobs...)
	}
	actions := map[string]map[string]any{}
	if len(a.Meta.Actions) > 0 {
		actions = maps.Clone(a.Meta.Actions)
	}

	out := map[string]any{
		"name":                 a.Meta.Name,
		"version":              a.Meta.Version,
		"provides":             provides,
		"protected_path_globs": globs,
		"actions":              actions,
	}
	if len(a.Meta.Capabilities) > 0 {
		out["capabilities"] = append([]string{}, a.Meta.Capabilities...)
	}
	if a.Meta.RunLast {
		out["run_last"] = true
	}
	if a.Meta.CountsTowardBreaker {
		out["counts_toward_breaker"] = true
	}
	if a.Meta.EvaluatesOnFindings {
		out["evaluates_on_findings"] = true
	}
	if a.Meta.Priority != nil {
		out["priority"] = *a.Meta.Priority
	}
	return out, nil
}

// HandleLine processes a single NDJSON line and returns the response envelope and exit flag.
func (a *App) HandleLine(rawLine []byte) ([]byte, bool, error) {
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 {
		return nil, false, nil
	}

	if !json.Valid(trimmed) {
		var syntaxErr error
		var discard any
		syntaxErr = json.Unmarshal(trimmed, &discard)
		return marshalEnvelope(errEnvelope(nil, NewError(ErrCodeInvalidJSON, fmt.Sprintf("invalid JSON: %v", syntaxErr), nil))), false, nil
	}
	if trimmed[0] != '{' {
		return marshalEnvelope(errEnvelope(nil, NewError(ErrCodeInvalidRequest, "frame must be an object", nil))), false, nil
	}

	var frame map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &frame); err != nil {
		return marshalEnvelope(errEnvelope(nil, NewError(ErrCodeInvalidRequest, "frame must be an object", nil))), false, nil
	}

	reqID := normalizeID(frame["id"])
	if string(bytes.TrimSpace(frame["api_version"])) != "1" {
		return marshalEnvelope(errEnvelope(reqID, NewError(ErrCodeUnsupportedAPIVersion, fmt.Sprintf("expected api_version=%d", APIVersion), nil))), false, nil
	}

	var method string
	if rawMethod, exists := frame["method"]; !exists || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
		return marshalEnvelope(errEnvelope(reqID, NewError(ErrCodeInvalidRequest, "missing method", nil))), false, nil
	}

	params := map[string]any{}
	if rawParams, exists := frame["params"]; exists {
		tp := bytes.TrimSpace(rawParams)
		if len(tp) > 0 && string(tp) != "null" {
			if tp[0] != '{' || json.Unmarshal(tp, &params) != nil {
				return marshalEnvelope(errEnvelope(reqID, NewError(ErrCodeInvalidParams, "params must be an object", nil))), false, nil
			}
		}
	}

	if method == "initialize" {
		res, err := a.handleInitialize(params)
		if err != nil {
			return marshalEnvelope(errEnvelope(reqID, toProtoError(err))), false, nil
		}
		return marshalEnvelope(okEnvelope(reqID, res)), false, nil
	}
	if method == "shutdown" {
		return marshalEnvelope(okEnvelope(reqID, map[string]any{"stopped": true})), true, nil
	}

	a.mu.Lock()
	handler := a.handlers[method]
	a.mu.Unlock()
	if handler == nil {
		return marshalEnvelope(errEnvelope(reqID, NewError(ErrCodeMethodNotFound, fmt.Sprintf("unknown method: %s", method), nil))), false, nil
	}

	res, err := handler(params)
	if err != nil {
		return marshalEnvelope(errEnvelope(reqID, toProtoError(err))), false, nil
	}
	return marshalEnvelope(okEnvelope(reqID, res)), false, nil
}

func toProtoError(err error) *ProtoError {
	var pe *ProtoError
	if errors.As(err, &pe) {
		return pe
	}
	return NewError(ErrCodeInternalError, err.Error(), nil)
}

func marshalEnvelope(env responseEnvelope) []byte {
	data, err := json.Marshal(env)
	if err != nil {
		fallback, _ := json.Marshal(errEnvelope(env.ID, NewError(ErrCodeInternalError, err.Error(), nil)))
		return fallback
	}
	return data
}

// CallHost sends a callback request to the host over the active stdio streams and waits for its reply.
func (a *App) CallHost(method string, params map[string]any) (any, error) {
	a.mu.Lock()
	reader := a.reader
	writer := a.writer
	if reader == nil || writer == nil {
		a.mu.Unlock()
		return nil, NewError(ErrCodeHostUnavailable, "host stdio streams are not bound", nil)
	}
	a.cbSeq++
	reqID := fmt.Sprintf("cb-%d", a.cbSeq)
	a.mu.Unlock()

	if params == nil {
		params = map[string]any{}
	}
	frame := map[string]any{
		"api_version": APIVersion,
		"id":          reqID,
		"method":      method,
		"params":      params,
	}
	payload, err := json.Marshal(frame)
	if err != nil {
		return nil, NewError(ErrCodeInternalError, fmt.Sprintf("marshal host callback: %v", err), nil)
	}
	if err := writeLine(writer, payload); err != nil {
		return nil, NewError(ErrCodeHostError, fmt.Sprintf("write host callback: %v", err), nil)
	}

	var line []byte
	for {
		raw, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			line = trimmed
			break
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil, NewError(ErrCodeHostEOF, fmt.Sprintf("unexpected EOF waiting for %s", method), nil)
			}
			return nil, NewError(ErrCodeHostError, fmt.Sprintf("read host response: %v", readErr), nil)
		}
	}

	if !json.Valid(line) {
		return nil, NewError(ErrCodeInvalidJSON, "invalid host JSON", nil)
	}
	if line[0] != '{' {
		return nil, NewError(ErrCodeProtocolError, "host response must be an object", nil)
	}

	var resp map[string]json.RawMessage
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, NewError(ErrCodeProtocolError, "host response must be an object", nil)
	}
	var gotID string
	if string(bytes.TrimSpace(resp["api_version"])) != "1" || json.Unmarshal(resp["id"], &gotID) != nil || gotID != reqID {
		return nil, NewError(ErrCodeProtocolError, fmt.Sprintf("unexpected host response for %s", method), nil)
	}

	var okFlag bool
	_ = json.Unmarshal(resp["ok"], &okFlag)
	if !okFlag {
		var errObj ProtoError
		if rawErr, exists := resp["error"]; exists && json.Unmarshal(rawErr, &errObj) == nil {
			if errObj.Code == "" {
				errObj.Code = ErrCodeHostError
			}
			if errObj.Message == "" {
				errObj.Message = fmt.Sprintf("%s failed", method)
			}
			return nil, &errObj
		}
		return nil, NewError(ErrCodeHostError, fmt.Sprintf("%s failed", method), nil)
	}

	var result any
	if rawRes, exists := resp["result"]; exists {
		_ = json.Unmarshal(rawRes, &result)
	}
	return result, nil
}

// ServeStdio reads NDJSON requests from in and writes NDJSON responses to out until shutdown or EOF.
func (a *App) ServeStdio(in io.Reader, out io.Writer) error {
	br := bufio.NewReader(in)
	a.mu.Lock()
	a.reader = br
	a.writer = out
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.reader = nil
		a.writer = nil
		a.mu.Unlock()
	}()

	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 {
			resp, shouldExit, err := a.HandleLine(line)
			if err != nil {
				return err
			}
			if resp != nil {
				if err := writeLine(out, resp); err != nil {
					return err
				}
			}
			if shouldExit {
				return nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func writeLine(w io.Writer, payload []byte) error {
	buf := make([]byte, len(payload)+1)
	copy(buf, payload)
	buf[len(payload)] = '\n'
	_, err := w.Write(buf)
	return err
}

// RunCLI parses standard CLI flags (--stdio) and runs the app over stdio.
func RunCLI(app *App, args []string, in io.Reader, out io.Writer) int {
	fs := flag.NewFlagSet(app.Meta.Name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("stdio", false, "Run the api_version 1 NDJSON protocol over stdin and stdout.")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := app.ServeStdio(in, out); err != nil {
		return 1
	}
	return 0
}
