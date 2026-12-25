// Package install manages shell profile editing and platform installation helpers.
package install

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MarkerBegin marks the start of the managed shell-harness profile block.
	MarkerBegin = "# >>> delivery-gate shell-harness >>>"
	// MarkerEnd marks the end of the managed shell-harness profile block.
	MarkerEnd = "# <<< delivery-gate shell-harness <<<"

	// ErrProfileMarkerCorrupt indicates invalid or malformed profile markers.
	ErrProfileMarkerCorrupt = "PROFILE_MARKER_CORRUPT"

	noEOLMarker = "# dg-no-trailing-eol"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// Error reports a coded installation helper error.
type Error struct {
	Code, Message string
	Err           error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// ToMSYSPath converts a Windows drive path to an MSYS-style path.
func ToMSYSPath(p string) string {
	s := strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) {
		return "/" + strings.ToLower(s[:1]) + s[2:]
	}
	return s
}

func resolveProfile(path, home string) (string, error) {
	if st, err := os.Lstat(path); err != nil || st.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	res, err := filepath.EvalSymlinks(path)
	if err == nil && home != "" {
		ah, _ := filepath.Abs(home)
		if rh, e := filepath.EvalSymlinks(ah); e == nil {
			ah = rh
		}
		if at, e := filepath.Abs(res); e == nil {
			if rel, re := filepath.Rel(ah, at); re != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return "", &Error{Code: ErrProfileMarkerCorrupt, Message: "symlink escapes home: " + path}
			}
		}
	}
	return res, err
}

func findMarkers(body []byte) (int, int, bool, error) {
	b, e := bytes.Index(body, []byte(MarkerBegin)), bytes.Index(body, []byte(MarkerEnd))
	if b < 0 && e < 0 {
		return 0, 0, false, nil
	}
	if b < 0 || e < 0 || e < b || bytes.Count(body, []byte(MarkerBegin)) != 1 || bytes.Count(body, []byte(MarkerEnd)) != 1 {
		return 0, 0, false, &Error{Code: ErrProfileMarkerCorrupt, Message: "corrupt harness marker"}
	}
	end := e + len(MarkerEnd)
	if bytes.HasPrefix(body[end:], []byte("\r\n")) {
		end += 2
	} else if end < len(body) && body[end] == '\n' {
		end++
	}
	return b, end, true, nil
}

func isPowerShellProfile(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".ps1")
}

func formatProfileLine(path, shimsDir string) string {
	if isPowerShellProfile(path) {
		escaped := strings.ReplaceAll(shimsDir, `"`, "`\"")
		return fmt.Sprintf(`$env:PATH = "%s;$env:PATH"`, escaped)
	}
	return fmt.Sprintf(`export PATH=%q:"$PATH"`, shimsDir)
}

func writeProf(path string, data []byte) error {
	perm := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		perm = st.Mode().Perm()
	}
	return os.WriteFile(path, data, perm)
}

func editProfile(path, home, shimsDir string, remove bool) ([]byte, bool, error) {
	t, err := resolveProfile(path, home)
	if err != nil {
		return nil, false, err
	}
	raw, err := os.ReadFile(t)
	ex := err == nil
	if (err != nil && !os.IsNotExist(err)) || (remove && !ex) {
		return nil, ex, err
	}
	hasBOM, body := bytes.HasPrefix(raw, utf8BOM), bytes.TrimPrefix(raw, utf8BOM)
	s, e, found, err := findMarkers(body)
	if err != nil || (remove && !found) {
		return raw, ex, err
	}
	eol := "\n"
	if bytes.Contains(body, []byte("\r\n")) {
		eol = "\r\n"
	}
	var out bytes.Buffer
	if hasBOM {
		out.Write(utf8BOM)
	}
	if found {
		if remove && bytes.Contains(body[s:e], []byte(noEOLMarker)) {
			if s >= 2 && body[s-2] == '\r' && body[s-1] == '\n' {
				s -= 2
			} else if s >= 1 && body[s-1] == '\n' {
				s--
			}
		}
		out.Write(body[:s])
	} else {
		out.Write(body)
	}
	if !remove {
		flag := ""
		if (found && bytes.Contains(body[s:e], []byte(noEOLMarker))) || (!found && len(body) > 0 && !bytes.HasSuffix(body, []byte("\n"))) {
			if !found {
				out.WriteString(eol)
			}
			flag = noEOLMarker + eol
		}
		line := formatProfileLine(t, shimsDir)
		fmt.Fprintf(&out, "%s%s%s%s%s%s%s", MarkerBegin, eol, flag, line, eol, MarkerEnd, eol)
	}
	if found {
		out.Write(body[e:])
	}
	_ = os.MkdirAll(filepath.Dir(t), 0o700)
	return raw, ex, writeProf(t, out.Bytes())
}

// DefaultWindowsPowerShellProfiles returns the standard PowerShell 5.1 and 7 profile paths.
func DefaultWindowsPowerShellProfiles(userHome string) []string {
	if userHome == "" {
		return nil
	}
	return []string{
		filepath.Join(userHome, "Documents", "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1"),
		filepath.Join(userHome, "Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1"),
	}
}
