package main

import ("crypto/sha256"; "encoding/hex"; "encoding/json"; "os"; "path/filepath"; "sort"; "strings"; "time")

type cacheEntry struct {
	Verdict  string `json:"verdict"`
	CachedAt int64  `json:"cached_at"`
	Count    int    `json:"package_count"`
}
func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func cacheKeyForPURLs(p []string) string {
	cp := append([]string(nil), p...); sort.Strings(cp)
	return sha256Hex([]byte("purls:" + strings.Join(cp, "\n")))
}
func readCacheHit(stateDir, key string, ttlSec int) bool {
	if ttlSec <= 0 || key == "" || strings.TrimSpace(stateDir) == "" { return false }
	raw, err := os.ReadFile(filepath.Join(stateDir, "cache", "socket-pkg-guard", key+".json"))
	var e cacheEntry
	return err == nil && json.Unmarshal(raw, &e) == nil && e.Verdict == "clean" && time.Since(time.Unix(e.CachedAt, 0)) <= time.Duration(ttlSec)*time.Second
}
func writeCleanCache(stateDir, key string, n int) {
	if dir := filepath.Join(stateDir, "cache", "socket-pkg-guard"); strings.TrimSpace(stateDir) != "" && key != "" && os.MkdirAll(dir, 0o755) == nil {
		if raw, err := json.Marshal(cacheEntry{"clean", time.Now().Unix(), n}); err == nil {
			_ = os.WriteFile(filepath.Join(dir, key+".json"), raw, 0o600)
		}
	}
}
