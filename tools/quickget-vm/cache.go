// tools/quickget-vm/cache.go: secure download cache — every cached
// artifact keeps its validators (ETag/Last-Modified) so revalidation
// is a conditional GET (304 = reuse); downloads stage into a .part
// tmp file, hash-verify, then rename atomically; a per-URL lockdir
// (ports-registry pattern) serialises concurrent downloads of the
// same URL; total size is capped with LRU eviction; --offline serves
// cache hits only.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// dlCacheDir resolves the download-cache root: $QE_DL_CACHE or
// XDG (~/.cache/quickemu/dl). Var for tests.
var dlCacheDir = func() string {
	if p := os.Getenv("QE_DL_CACHE"); p != "" {
		return p
	}
	return filepath.Join(qelib.XDGCache(), "quickemu", "dl")
}

// dlCacheMax bounds the cache in bytes: $QE_CACHE_MAX (decimal bytes or
// K/M/G suffix) or 10 GiB default. Var for tests.
var dlCacheMax = func() int64 {
	if v := os.Getenv("QE_CACHE_MAX"); v != "" {
		if n, err := parseSize(v); err == nil && n > 0 {
			return n
		}
	}
	return 10 << 30
}

// parseSize accepts "123", "10K", "512M", "2G" byte counts.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "K") || strings.HasSuffix(s, "k"):
		mult, s = 1<<10, s[:len(s)-1]
	case strings.HasSuffix(s, "M") || strings.HasSuffix(s, "m"):
		mult, s = 1<<20, s[:len(s)-1]
	case strings.HasSuffix(s, "G") || strings.HasSuffix(s, "g"):
		mult, s = 1<<30, s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("size %q overflows int64", s)
	}
	return n * mult, nil
}

// cacheMeta is the sidecar JSON kept beside every cached payload.
type cacheMeta struct {
	URL          string `json:"url"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
	Size         int64  `json:"size"`
	LastUsed     int64  `json:"last_used"`
}

// cacheKey names a cache entry: sha256(url) so any URL maps to a
// filesystem-safe key and collisions are impossible in practice.
func cacheKey(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:])
}

func cachePaths(key string) (data, meta string) {
	dir := dlCacheDir()
	return filepath.Join(dir, key), filepath.Join(dir, key+".meta")
}

// cacheLock takes the per-URL lockdir (quickemu-ports registry
// pattern): mkdir is atomic, a stale lock whose pid is dead is
// reclaimed. Returns the unlock func.
func cacheLock(key string) (func(), error) {
	lk := filepath.Join(dlCacheDir(), key+".lock")
	for i := 0; i < 100; i++ {
		if err := os.Mkdir(lk, 0o700); err == nil {
			if err := os.WriteFile(filepath.Join(lk, "pid"),
				[]byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
				os.RemoveAll(lk)
				continue
			}
			return func() { os.RemoveAll(lk) }, nil
		}
		// Reclaim ONLY a provably-dead holder: the pid file must parse
		// cleanly AND the pid must be gone. An empty/partially-written
		// pid file (the window between the winner's mkdir and its
		// pid write) is treated as a live lock — reclaiming it would
		// let two downloads of the same URL run concurrently.
		if b, err := os.ReadFile(filepath.Join(lk, "pid")); err == nil && len(b) > 0 {
			var pid int
			if _, err := fmt.Sscanf(string(b), "%d", &pid); err == nil &&
				pid > 0 && !qelib.Alive(pid) {
				os.RemoveAll(lk)
				continue
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("download for this URL is already in progress")
}

// cacheRead loads a meta sidecar; nil when absent/corrupt.
func cacheRead(meta string) *cacheMeta {
	b, err := os.ReadFile(meta)
	if err != nil {
		return nil
	}
	var m cacheMeta
	if json.Unmarshal(b, &m) != nil || m.URL == "" {
		return nil
	}
	return &m
}

func cacheWrite(meta string, m *cacheMeta) {
	b, err := json.Marshal(m)
	if err == nil {
		os.WriteFile(meta, b, 0o644)
	}
}

// cachedFetch downloads url into the cache and returns the cached path.
// Revalidation uses the stored validators: If-None-Match /
// If-Modified-Since; a 304 refreshes LastUsed and reuses the body.
// offline=true never issues a request — cache hit or error.
func cachedFetch(url, wantSHA string, offline bool) (string, error) {
	key := cacheKey(url)
	data, meta := cachePaths(key)
	if err := os.MkdirAll(dlCacheDir(), 0o755); err != nil {
		return "", err
	}
	unlock, err := cacheLock(key)
	if err != nil {
		return "", err
	}
	defer unlock()
	if m := cacheRead(meta); m != nil {
		if st, err := os.Stat(data); err == nil && st.Size() == m.Size {
			// A .iso stored before the PVD gate existed (or corrupted
			// after verify — .part resumes and concurrent writers can
			// leave a body whose recorded sha no longer describes it)
			// must not ride the size-match hit out — evict and refetch.
			// The check is unconditional: a valid ISO ALWAYS carries
			// CD001 at sector 16, so gating on the digest buys nothing
			// and opens the post-verify corruption hole (mxlinux served
			// "/sche" != "CD001" every pass — its .sha256 sidecar made
			// wantSHA non-empty and skipped the check entirely).
			if isoURL(url) && !isoPVDat16(data) {
				os.Remove(data)
				os.Remove(meta)
			} else if offline {
				m.LastUsed = time.Now().Unix()
				cacheWrite(meta, m)
				return data, nil
			} else {
				return cacheRevalidate(url, data, meta, m, wantSHA)
			}
		}
	}
	if offline {
		return "", fmt.Errorf("offline: %s not in cache", url)
	}
	return cacheDownload(url, data, meta, key, nil, wantSHA)
}

// cacheRevalidate issues a conditional GET: 304 keeps the entry (touch
// LastUsed), 200 replaces it via the staging path, other errors keep
// the cached copy (a flaky mirror must not evict a good artifact).
func cacheRevalidate(url, data, meta string, m *cacheMeta, wantSHA string) (string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	if m.ETag != "" {
		req.Header.Set("If-None-Match", m.ETag)
	}
	if m.LastModified != "" {
		req.Header.Set("If-Modified-Since", m.LastModified)
	}
	resp, err := httpDL.Do(req)
	if err != nil {
		// Network trouble: prefer the known-good cached copy.
		return data, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		m.LastUsed = time.Now().Unix()
		cacheWrite(meta, m)
		return data, nil
	}
	if resp.StatusCode != http.StatusOK {
		return data, nil
	}
	// A failed revalidation store must not cost the good artifact
	// already in hand: sourceforge's mirror lottery can answer the
	// unconditional-200 replace with interstitial HTML, which the PVD
	// gate rightly rejects — but the cached copy passed every gate
	// when it was stored, so falling back to it is strictly better
	// than failing the acquire outright (mxlinux-25.4 probe: good
	// cache + one bad revalidate roll = spurious hard failure).
	stored, err := cacheStore(url, data, meta, m, resp, wantSHA)
	if err != nil {
		m.LastUsed = time.Now().Unix()
		cacheWrite(meta, m)
		return data, nil
	}
	return stored, nil
}

// cacheStore drains resp into <key>.part, verifies wantSHA (when the
// catalog gave one) or records the computed digest, renames into place
// and refreshes the validators from the response.
func cacheStore(url, data, meta string, m *cacheMeta, resp *http.Response, wantSHA string) (string, error) {
	part := data + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(f, io.TeeReader(resp.Body, h))
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		os.Remove(part)
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if wantSHA != "" {
		if rc := fetchVerify(part, wantSHA); rc != 0 {
			return "", fmt.Errorf("%s failed checksum verification", url)
		}
		sum = wantSHA
	}
	// Unconditional like cacheDownload's — a vacuously-passed garbage
	// digest must not wave interstitial HTML into the cache.
	if isoURL(url) && !isoPVDat16(part) {
		os.Remove(part)
		return "", fmt.Errorf("%s is not an ISO 9660 image (no primary volume descriptor at sector 16)", url)
	}
	if err := os.Rename(part, data); err != nil {
		return "", err
	}
	if m == nil {
		m = &cacheMeta{}
	}
	m.URL = url
	m.SHA256 = sum
	m.Size = n
	m.LastUsed = time.Now().Unix()
	m.ETag = resp.Header.Get("ETag")
	m.LastModified = resp.Header.Get("Last-Modified")
	cacheWrite(meta, m)
	evictLRU()
	return data, nil
}

// cacheDownload performs the first fetch of a URL: same staging
// (Range resume on the .part via fetchOnce, which handles 206/416),
// verify, rename, meta. Reuses fetchOnce so resume/stall-watchdog
// semantics match the plain fetch path.
func cacheDownload(url, data, meta, key string, m *cacheMeta, wantSHA string) (string, error) {
	part := data + ".part"
	// The PVD gate is unconditional for .iso URLs — a digest in hand
	// buys nothing here: sourceforge's interstitial HTML answered BOTH
	// the hash probe (wantSHA became the literal "<!doctype", which no
	// hex length classifies so verification silently vacated) and the
	// ISO fetch, and the wantSHA != "" carve-out waved the poison into
	// the cache — every later acquire evicted, re-downloaded the same
	// HTML and re-poisoned itself (mxlinux-25.4, probe-verified).
	//
	// The interstitial is a mirror lottery, not a verdict — probing
	// the same URL seconds apart flips between text/html and real
	// octet-stream bytes. Re-rolling the redirect chain a few times
	// with backoff rides the lottery out; each attempt fails fast
	// (the interstitial is ~130KB), so the cost of a bad roll is
	// seconds rather than a re-downloaded gigabyte.
	attempts := 1
	if isoURL(url) {
		attempts = 4
	}
	var err error
	for try := 0; try < attempts; try++ {
		if try > 0 {
			time.Sleep(time.Duration(try*3) * time.Second)
		}
		if fetchOnce(url, part, wantSHA) != 0 {
			return "", fmt.Errorf("download failed: %s", url)
		}
		if !isoURL(url) || isoPVDat16(part) {
			break
		}
		os.Remove(part)
		err = fmt.Errorf("%s is not an ISO 9660 image (no primary volume descriptor at sector 16)", url)
	}
	if err != nil {
		return "", err
	}
	if err := os.Rename(part, data); err != nil {
		return "", err
	}
	st, err := os.Stat(data)
	if err != nil {
		return "", err
	}
	if m == nil {
		m = &cacheMeta{}
	}
	m.URL = url
	m.Size = st.Size()
	m.LastUsed = time.Now().Unix()
	// fetchOnce does not surface the headers — a HEAD probe fills the
	// validators so the next lookup can still go conditional.
	if req, err := http.NewRequest("HEAD", url, nil); err == nil {
		if resp, err := httpProbe.Do(req); err == nil {
			m.ETag = resp.Header.Get("ETag")
			m.LastModified = resp.Header.Get("Last-Modified")
			resp.Body.Close()
		}
	}
	if wantSHA != "" {
		m.SHA256 = wantSHA
	}
	cacheWrite(meta, m)
	evictLRU()
	return data, nil
}

// linkOrCopy hardlinks src to dst when the filesystem allows — the
// VM-dir ISO then shares the cache entry's inode at zero extra bytes
// (cache artifacts are never rewritten in place: revalidation stores
// a fresh inode via .part+rename, and eviction only unlinks). Falls
// back to a real copy for cross-device or existing destinations.
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFile(src, dst)
}

// stalePartAge bounds how long an orphaned .part may sit in the
// cache: fetch resumes in-flight parts, but a crash or a killed
// process leaves one forever — a single 4 GB remnant would survive
// every eviction pass since only data files are counted.
const stalePartAge = 24 * time.Hour

// liveLock reports whether a *.lock dir names a still-running pid —
// the same liveness contract cacheLock uses for reclaim. A lockdir
// whose pid file is absent or still empty counts as live while its
// mtime is inside the creation window: reclaiming in that gap is
// exactly the race cacheLock refuses to take.
func liveLock(lockdir string) bool {
	b, err := os.ReadFile(filepath.Join(lockdir, "pid"))
	var pid int
	if err == nil {
		if _, serr := fmt.Sscanf(string(b), "%d", &pid); serr == nil && pid > 0 {
			return qelib.Alive(pid)
		}
	}
	if st, err := os.Stat(lockdir); err == nil &&
		time.Since(st.ModTime()) < time.Minute {
		return true
	}
	return false
}

// cacheHygiene removes entries the LRU pass must never count: stale
// .part remnants, orphan .meta sidecars whose data file is gone and
// .lock dirs left by dead downloaders.
func cacheHygiene(dir string, ents []os.DirEntry) {
	live := map[string]bool{}
	for _, e := range ents {
		n := e.Name()
		if strings.HasSuffix(n, ".lock") && e.IsDir() {
			live[strings.TrimSuffix(n, ".lock")] = liveLock(filepath.Join(dir, n))
		}
	}
	data := map[string]bool{}
	parts := map[string]bool{}
	for _, e := range ents {
		n := e.Name()
		if strings.HasSuffix(n, ".part") && e.Type().IsRegular() {
			parts[n] = true
		}
		if !strings.HasSuffix(n, ".meta") && !strings.HasSuffix(n, ".lock") &&
			!strings.HasSuffix(n, ".part") && !strings.HasSuffix(n, ".part.ranges") &&
			e.Type().IsRegular() {
			data[n] = true
		}
	}
	for _, e := range ents {
		n := e.Name()
		p := filepath.Join(dir, n)
		switch {
		case strings.HasSuffix(n, ".part.ranges"):
			// Parallel-download progress sidecar: lives and dies
			// with its .part — an orphan means the staging file is
			// already gone.
			if !parts[strings.TrimSuffix(n, ".part.ranges")+".part"] {
				os.Remove(p)
			}
		case strings.HasSuffix(n, ".part"):
			key := strings.TrimSuffix(n, ".part")
			if live[key] {
				continue // in-flight download — resumable, keep
			}
			if st, err := e.Info(); err == nil &&
				time.Since(st.ModTime()) > stalePartAge {
				os.Remove(p)
				os.Remove(p + ".ranges")
			}
		case strings.HasSuffix(n, ".meta"):
			key := strings.TrimSuffix(n, ".meta")
			if !data[key] {
				os.Remove(p)
			}
		case strings.HasSuffix(n, ".lock") && e.IsDir():
			if !live[strings.TrimSuffix(n, ".lock")] {
				os.RemoveAll(p)
			}
		}
	}
}

// evictLRU drops least-recently-used entries until the cache fits
// dlCacheMax(). Lock dirs and in-flight .part files are skipped —
// an entry being downloaded by another process is never evicted.
func evictLRU() {
	dir := dlCacheDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cacheHygiene(dir, ents)
	type item struct {
		path string
		size int64
		used int64
	}
	var items []item
	var total int64
	for _, e := range ents {
		n := e.Name()
		if strings.HasSuffix(n, ".meta") || strings.HasSuffix(n, ".lock") ||
			strings.HasSuffix(n, ".part") || strings.HasSuffix(n, ".part.ranges") {
			continue
		}
		p := filepath.Join(dir, n)
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		used := st.ModTime().Unix()
		if m := cacheRead(p + ".meta"); m != nil && m.LastUsed > 0 {
			used = m.LastUsed
		}
		items = append(items, item{p, st.Size(), used})
		total += st.Size()
	}
	sort.Slice(items, func(i, j int) bool { return items[i].used < items[j].used })
	for _, it := range items {
		if total <= dlCacheMax() {
			break
		}
		key := filepath.Base(it.path)
		if _, err := os.Stat(filepath.Join(dir, key+".lock")); err == nil {
			continue // in-flight download — never evict under the lock
		}
		if os.Remove(it.path) == nil {
			os.Remove(it.path + ".meta")
			total -= it.size
		}
	}
}

// cmdCache implements `quickget-vm cache <list|prune|clear>` —
// operator-facing cache management.
func cmdCache(args []string) int {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	dir := dlCacheDir()
	switch sub {
	case "list", "":
		ents, _ := os.ReadDir(dir)
		var total int64
		for _, e := range ents {
			n := e.Name()
			if strings.HasSuffix(n, ".meta") || strings.HasSuffix(n, ".lock") ||
				strings.HasSuffix(n, ".part") || strings.HasSuffix(n, ".part.ranges") {
				continue
			}
			p := filepath.Join(dir, n)
			st, err := os.Stat(p)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			total += st.Size()
			url := n
			if m := cacheRead(p + ".meta"); m != nil {
				url = m.URL
			}
			fmt.Printf("%10d  %s\n", st.Size(), url)
		}
		fmt.Printf("%10d  total (limit %d)\n", total, dlCacheMax())
		return 0
	case "prune":
		evictLRU()
		return cmdCache([]string{"list"})
	case "clear":
		os.RemoveAll(dir)
		return 0
	}
	fmt.Println("usage: quickget-vm cache <list|prune|clear>")
	return 2
}
