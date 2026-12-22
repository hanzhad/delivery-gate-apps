package main
import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)
type quarantineEntry struct { Path string `json:"path"`; URL string `json:"url,omitempty"`; QuarantinedAt string `json:"quarantined_at"`; Status string `json:"status"`; FindingCount int `json:"finding_count"`; TopRules []string `json:"top_rules"` }
type quarantineDoc struct { Schema int `json:"schema"`; Entries map[string]quarantineEntry `json:"entries"` }
var quarantineLockSeq atomic.Uint64
func withQuarantineLock(stateDir string, fn func() error) error {
	if stateDir == "" { return errors.New("state_dir is not configured") }
	dir := filepath.Join(stateDir, "untrusted-repo-guard")
	if err := os.MkdirAll(dir, 0o700); err != nil { return err }
	lockPath, tok := filepath.Join(dir, "quarantine.json.lock"), fmt.Sprintf("%d-%d-%d", os.Getpid(), quarantineLockSeq.Add(1), time.Now().UnixNano())
	for deadline := time.Now().Add(5 * time.Second); ; {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil { _, _ = f.WriteString(tok); _ = f.Close(); defer func() { if b, e := os.ReadFile(lockPath); e == nil && string(b) == tok { _ = os.Remove(lockPath) } }(); return fn() }
		if !errors.Is(err, os.ErrExist) { return err }
		if st, serr := os.Stat(lockPath); serr == nil && time.Since(st.ModTime()) > 30*time.Second { if stale := lockPath + ".stale." + tok; os.Rename(lockPath, stale) == nil { _ = os.Remove(stale) }; continue }
		if time.Now().After(deadline) { return errors.New("quarantine lock timeout") }
		time.Sleep(10 * time.Millisecond)
	}
}
func loadQuarantine(stateDir string) (quarantineDoc, bool, error) {
	doc := quarantineDoc{Schema: 1, Entries: map[string]quarantineEntry{}}
	if stateDir == "" { return doc, false, nil }
	raw, err := os.ReadFile(filepath.Join(stateDir, "untrusted-repo-guard", "quarantine.json"))
	if errors.Is(err, os.ErrNotExist) { return doc, false, nil }
	if err != nil { return doc, true, err }
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Schema != 1 { return doc, true, errors.New("corrupt quarantine state") }
	if doc.Entries == nil { doc.Entries = map[string]quarantineEntry{} }
	return doc, true, nil
}
func saveQuarantine(stateDir string, doc quarantineDoc) error {
	if stateDir == "" { return errors.New("state_dir is not configured") }
	dir := filepath.Join(stateDir, "untrusted-repo-guard")
	if err := os.MkdirAll(dir, 0o700); err != nil { return err }
	doc.Schema = 1
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil { return err }
	tmp, err := os.CreateTemp(dir, "quarantine-*.tmp")
	if err != nil { return err }
	tmpPath := tmp.Name()
	if _, wErr := tmp.Write(append(raw, '\n')); wErr != nil { _ = tmp.Close(); _ = os.Remove(tmpPath); return wErr }
	if err := tmp.Close(); err != nil { _ = os.Remove(tmpPath); return err }
	if err := os.Chmod(tmpPath, 0o600); err != nil { _ = os.Remove(tmpPath); return err }
	if err := os.Rename(tmpPath, filepath.Join(dir, "quarantine.json")); err != nil { _ = os.Remove(tmpPath); return err }
	return nil
}
func quarantineTarget(stateDir, chmodRoot, targetPath, url string, res scanResult) error {
	if runtime.GOOS != "windows" {
		if err := filepath.WalkDir(chmodRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() { return err }
			if info, e := d.Info(); e == nil && info.Mode()&0o111 != 0 { return os.Chmod(path, info.Mode()&^0o111) }
			return nil
		}); err != nil { return err }
	}
	return withQuarantineLock(stateDir, func() error {
		doc, _, err := loadQuarantine(stateDir)
		if err != nil { return err }
		seen, rules := map[string]bool{}, make([]string, 0, 5)
		for _, f := range res.Findings { if r := strings.TrimSpace(f.Rule); r != "" && !seen[r] && len(rules) < 5 { seen[r], rules = true, append(rules, r) } }
		doc.Entries[canonicalPath(targetPath)] = quarantineEntry{Path: targetPath, URL: url, QuarantinedAt: time.Now().UTC().Format(time.RFC3339), Status: res.Status, FindingCount: len(res.Findings), TopRules: rules}
		return saveQuarantine(stateDir, doc)
	})
}
func canonicalPath(p string) string {
	if p = strings.TrimSpace(p); p == "" { return "" }
	abs, err := filepath.Abs(p); if err != nil { abs = filepath.Clean(p) }
	if r, err := filepath.EvalSymlinks(abs); err == nil { abs = r } else if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil { abs = filepath.Join(r, filepath.Base(abs)) }
	if abs = filepath.Clean(abs); runtime.GOOS == "windows" { return strings.ToLower(abs) }
	return abs
}
func isWithinRoot(target, root string) bool { sep := string(os.PathSeparator); return target != "" && root != "" && (target == root || strings.HasPrefix(target, strings.TrimSuffix(root, sep)+sep)) }
func sortedQuarantineEntries(doc quarantineDoc) []quarantineEntry {
	keys := make([]string, 0, len(doc.Entries)); for k := range doc.Entries { keys = append(keys, k) }
	sort.Strings(keys); out := make([]quarantineEntry, 0, len(keys)); for _, k := range keys { out = append(out, doc.Entries[k]) }
	return out
}
