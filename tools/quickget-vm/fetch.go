// tools/quickget-vm/fetch.go: image download + stall-watchdog + hash verify pipeline
package main

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"hash"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
	"golang.org/x/crypto/blake2b"
)

// fetch: web_get/check_hash parity — download url -> dest via a .part
// staging file (atomic rename), resume a partial download with the
// Range header, bounded retries (curl --retry 3), http(s)-only scheme
// restriction, and sha256 verify when provided. Uses net/http so no
// curl/zsync dependency is required.
var fetch = func(url, dest, wantSHA string) int {
	if u, err := neturl.Parse(url); err != nil ||
		(u.Scheme != "http" && u.Scheme != "https") {
		fmt.Printf("ERROR! unsupported URL scheme: %s\n", url)
		return 1
	}
	part := dest + ".part"
	// $QE_FETCH_SEED/<basename> pre-stages a complete payload into .part
	// (e2e reruns reuse big ISOs across throwaway work dirs): the
	// Range resume below then sees the remote size already satisfied.
	if d := os.Getenv("QE_FETCH_SEED"); d != "" {
		if src := filepath.Join(d, filepath.Base(dest)); seedStage(src, part) {
			fmt.Println(" - Staged " + filepath.Base(dest) + " from seed")
		}
	}
	for attempt := 1; attempt <= 3; attempt++ {
		// fetchOnce verifies any known digest; checksum-less .iso
		// payloads get a magic-byte gate — scrape catalogs often
		// carry no hash, and a 200-HTML page used to be renamed
		// into place (bodhi prepare died on the CD001 parse).
		good := fetchOnce(url, part, wantSHA) == 0
		if good && wantSHA == "" {
			good = verifyISO9660(part) == 0
		}
		if good {
			break
		}
		if attempt == 3 {
			return 1
		}
		time.Sleep(time.Duration(attempt) * 2 * time.Second)
	}
	if err := os.Rename(part, dest); err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println(" - Downloaded " + dest)
	return 0
}

// seedStage hardlinks (or copies cross-device) src into the .part
// staging file so fetchOnce resumes straight into the 416-complete
// path. Returns false when the seed is absent or unusable — never
// blocks a normal download.
func seedStage(src, part string) bool {
	st, err := os.Stat(src)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return false
	}
	if err := os.Link(src, part); err == nil {
		return true
	}
	in, err := os.Open(src)
	if err != nil {
		return false
	}
	defer in.Close()
	out, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(part)
		return false
	}
	return out.Close() == nil
}

// stagedComplete reports whether a .part staged by seedStage already
// carries the whole payload: hash-verify it when wantSHA is known,
// else compare its size against a HEAD probe (a mirror that ignores
// Range on GET usually still answers HEAD with Content-Length).
func stagedComplete(url, part, wantSHA string, have int64) bool {
	if wantSHA != "" {
		return fetchVerify(part, wantSHA) == 0
	}
	req, err := http.NewRequest("HEAD", url, nil)
	if err != nil {
		return false
	}
	resp, err := httpDL.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	// NOTE: x-goog-stored-content-length is deliberately not used —
	// on transcoded (gzip-stored → identity-served) objects it reports
	// the stored size, which never matches the served byte count.
	return resp.StatusCode == 200 && resp.ContentLength > 0 &&
		resp.ContentLength == have
}

// resolveClient never follows redirects — resolveFinalURL walks the
// chain hop by hop so no request ever carries a Referer (net/http
// only injects one inside its own redirect loop).
var resolveClient = &http.Client{
	Transport: qelib.HTTPTransport,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// resolveFinalURL walks a URL's redirect chain by hand and returns the
// last hop — the real file endpoint. Kept for the parallel-resume
// path, which needs a concrete worker URL without consuming a body.
// See openDownload for why the walk must stay Referer-free.
func resolveFinalURL(rawurl string) string {
	u := rawurl
	for hop := 0; hop < 10; hop++ {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return u
		}
		// bytes=0-0 keeps the terminal hop to a one-byte body — only
		// the status/Location matter here, never the payload.
		req.Header.Set("Range", "bytes=0-0")
		resp, err := resolveClient.Do(req)
		if err != nil {
			return u
		}
		loc := resp.Header.Get("Location")
		code := resp.StatusCode
		resp.Body.Close()
		if code < 300 || code > 399 || loc == "" {
			return u
		}
		next, err := resp.Request.URL.Parse(loc)
		if err != nil || (next.Scheme != "http" && next.Scheme != "https") {
			return u
		}
		u = next.String()
	}
	return u
}

// openDownload issues GET rawurl and follows redirects BY HAND — each
// hop is a fresh request, so no Referer is ever sent (net/http only
// injects one inside its own redirect loop). It returns the terminal
// response with its body still streaming: the walk's last hop IS the
// download, so unlike a resolve-then-fetch split it spends no extra
// request. This matters for SourceForge page-form URLs
// (/files/.../x.iso): their chain passes a /download route that
// answers a 200 text/html interstitial whenever a Referer is present
// — the ~112KB page then landed in .part and failed the ISO9660 gate
// ("not an ISO 9660 image"; mxlinux/clonezilla/emmabuntus died later
// on the CD001 parse). rng is the Range header value ("" sends none);
// the returned string is the final URL range workers should reuse.
func openDownload(rawurl, rng string) (*http.Response, string, error) {
	u := rawurl
	for hop := 0; hop < 10; hop++ {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return nil, "", err
		}
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := resolveClient.Do(req)
		if err != nil {
			return nil, "", err
		}
		loc := resp.Header.Get("Location")
		if resp.StatusCode >= 300 && resp.StatusCode <= 399 && loc != "" {
			next, perr := resp.Request.URL.Parse(loc)
			resp.Body.Close()
			if perr != nil || (next.Scheme != "http" && next.Scheme != "https") {
				return nil, "", fmt.Errorf("redirect to disallowed target %q", loc)
			}
			u = next.String()
			continue
		}
		return resp, u, nil
	}
	return nil, "", fmt.Errorf("too many redirects resolving %s", rawurl)
}

func fetchOnce(url, part, wantSHA string) int {
	// A live parallel sidecar takes over before anything else: the
	// .part may be a sparse preallocation whose size no longer means
	// "bytes written", so the sequential logic below must not see it.
	// fetchParallelResume resolves the worker URL itself when the
	// sidecar predates the url field.
	if rc, ok := fetchParallelResume(url, part, wantSHA); ok {
		return rc
	}
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	// Walk redirects Referer-free up front: the terminal response's
	// body is the download stream itself, so this costs the same
	// handshakes net/http's loop would have — minus the Referer that
	// turns SourceForge's /download route into an HTML page.
	resp, furl, err := openDownload(url, fmt.Sprintf("bytes=%d-", have))
	if err != nil {
		fmt.Println(err)
		return 1
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have == 0 {
		// bytes=0- unsatisfiable — an empty object or a server that
		// rejects Range outright; retry plain, the pre-Range shape.
		resp.Body.Close()
		resp, furl, err = openDownload(url, "")
		if err != nil {
			fmt.Println(err)
			return 1
		}
	}
	defer resp.Body.Close()
	// 416 with a staged file means the local .part is already at/past
	// the remote size — treat as complete and let the SHA verify below
	// decide correctness (curl parity: a finished .part resumes to done).
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0 {
		return fetchVerify(part, wantSHA)
	}
	if resp.StatusCode >= 400 {
		fmt.Printf("download failed: HTTP %d\n", resp.StatusCode)
		return 1
	}
	// Server ignored Range -> restart the staging file — unless the
	// .part already carries the complete payload (seedStage hardlinked
	// it in): prove completeness by hash when we have one, else by a
	// HEAD size probe — Content-Length on this 200 is unreliable
	// (chunked bodies report -1).
	if have > 0 && resp.StatusCode != http.StatusPartialContent {
		if stagedComplete(furl, part, wantSHA, have) {
			return fetchVerify(part, wantSHA)
		}
		have = 0
	}
	// 206 + a big enough remainder + parallel enabled: hand the
	// remainder to range workers. The open stream is dropped — only
	// headers were consumed, so nothing is lost but one handshake.
	// Workers range against furl — the resolved endpoint, Referer-free.
	if resp.StatusCode == http.StatusPartialContent {
		if total, ok := contentRangeTotal(resp); ok && total > have &&
			total-have >= parMinSize && parConns() >= 2 {
			resp.Body.Close()
			return fetchParallelBegin(furl, part, wantSHA, total, have)
		}
	}
	flag := os.O_CREATE | os.O_WRONLY
	if have > 0 {
		flag |= os.O_APPEND
	} else {
		// Unlink before truncating: a staged .part may share its
		// inode with the QE_FETCH_SEED stash — O_TRUNC would write
		// through the hardlink and destroy the seed.
		os.Remove(part)
		flag |= os.O_TRUNC
	}
	f, err := os.OpenFile(part, flag, 0644)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	// curl --speed-limit 1024 --speed-time 60 parity: if the body
	// stalls for 60s the connection is dropped — io.Copy returns an
	// error and the outer retry resumes from the .part.
	var lastRead atomic.Int64
	lastRead.Store(time.Now().UnixNano())
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Second):
				if time.Since(time.Unix(0, lastRead.Load())) > 60*time.Second {
					resp.Body.Close()
					return
				}
			}
		}
	}()
	prog := &progressPrinter{
		total: resp.ContentLength + have, have: have,
	}
	_, err = io.Copy(f, &stallWatchReader{r: resp.Body, last: &lastRead, prog: prog})
	prog.finish()
	close(done)
	if err != nil {
		f.Close()
		fmt.Println(err)
		return 1
	}
	// A failing Close (ENOSPC on delayed-alloc filesystems, NFS) can
	// leave the staged .part short — verify only a fully-flushed file.
	if err := f.Close(); err != nil {
		fmt.Println(err)
		return 1
	}
	return fetchVerify(part, wantSHA)
}

// stallWatchReader pings lastRead on every chunk so the watchdog in
// fetchOnce can drop a stalled connection.
type stallWatchReader struct {
	r    io.Reader
	last *atomic.Int64
	prog *progressPrinter
}

func (s *stallWatchReader) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	if n > 0 {
		s.last.Store(time.Now().UnixNano())
		if s.prog != nil {
			s.prog.add(int64(n))
		}
	}
	return n, err
}

// progressPrinter emits curl-style " N.N%" lines on stderr — the
// meter QuickGUI's downloader parses (RegExp "( [0-9.]+%)") for its
// progress bar. Rate-limited to ~1 line/sec like curl's TTY meter;
// a no-op when Content-Length is unknown (GUI shows indeterminate).
type progressPrinter struct {
	total int64
	have  int64 // resume offset — % counts the whole file
	last  time.Time
}

func (p *progressPrinter) add(n int64) {
	p.have += n
	if p.total <= 0 || time.Since(p.last) < time.Second {
		return
	}
	p.last = time.Now()
	fmt.Fprintf(os.Stderr, " %.1f%%\n", float64(p.have)*100/float64(p.total))
}

// finish lands the terminal 100.0% tick so the GUI's bar always
// completes even when the last increment fell inside the 1s window.
func (p *progressPrinter) finish() {
	if p.total > 0 && p.have >= p.total {
		fmt.Fprintln(os.Stderr, " 100.0%")
	}
}

// fetchVerify: check_hash parity — verify the staged .part (streaming;
// multi-GB images never enter memory) and drop it on mismatch. Called
// after a completed body and on the 416 already-complete path. The
// expected digest carries an optional "algo:" prefix (b2sum/blake2
// included); bare digests pick the algorithm by hex length.
func fetchVerify(part, wantSHA string) int {
	if wantSHA == "" {
		return 0
	}
	want, h, algo := hashFor(wantSHA)
	if h == nil {
		if strings.Contains(wantSHA, ":") {
			fmt.Printf("WARNING! Unknown hash algorithm '%s', not checking %s hash.\n",
				strings.ToLower(wantSHA[:strings.Index(wantSHA, ":")]), part)
		} else {
			fmt.Printf("WARNING! Can't guess hash algorithm, not checking %s hash.\n", part)
		}
		return 0
	}
	disp := strings.TrimSuffix(part, ".part")
	fmt.Printf("Checking %s with %ssum... ", disp, algo)
	f, err := os.Open(part)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		fmt.Println(err)
		return 1
	}
	sum := fmt.Sprintf("%x", h.Sum(nil))
	if !strings.EqualFold(sum, want) {
		os.Remove(part)
		fmt.Printf("ERROR!\n%s doesn't match %s. Try running 'quickget' again.\n", disp, want)
		return 1
	}
	fmt.Println("Good!")
	return 0
}

// verifyISO9660 sanity-checks unverified .iso payloads: scrape-type
// catalogs often carry no checksum, so a mirror that answers 200 with
// an HTML interstitial/stub page used to be renamed to .iso and only
// blew up later inside the provisioner's ISO parser (real KVM: bodhi
// prepare died on `volume descriptor " clas" != "CD001"` — fragments
// of an HTML page; mxlinux died on "/sche" with a CD001 further out,
// a download carrying a garbage prefix before the real image). The
// primary volume descriptor MUST sit at sector 16 (ECMA-119) — the
// provisioner reads exactly that sector — so accept nothing less;
// anything else fails the attempt so the retry loop gets another
// mirror.
func verifyISO9660(part string) int {
	if !strings.HasSuffix(part, ".iso.part") {
		return 0
	}
	if isoPVDat16(part) {
		return 0
	}
	os.Remove(part)
	fmt.Printf("ERROR!\n%s is not an ISO 9660 image (no primary volume descriptor at sector 16) — likely an HTML error page or a truncated/prefixed download.\n", part)
	return 1
}

// isoPVDat16 reports whether path holds an ISO 9660 primary volume
// descriptor at sector 16 — the same check verifyISO9660 applies to
// staging files, exposed so the dl cache can gate stored bodies whose
// hash-free URLs never got checked on the way in (a poisoned cache
// entry otherwise survives forever: size-match hits and 304
// revalidations keep reusing it — mxlinux/antix reran into
// "volume descriptor ... != CD001" every pass).
func isoPVDat16(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 6)
	n, err := f.ReadAt(buf, 16*2048)
	return err == nil && n >= 6 && buf[0] == 1 && string(buf[1:6]) == "CD001"
}

// isoURL reports whether the URL path spells an .iso payload — the
// gate that decides whether a sha-less download needs the PVD check.
func isoURL(u string) bool {
	if p, err := neturl.Parse(u); err == nil {
		return strings.HasSuffix(strings.ToLower(p.Path), ".iso")
	}
	return false
}

// hashFor resolves the digest string to (bare-hex, hasher): explicit
// "algo:hex" prefixes win over the length guess — 32 md5, 40 sha1
// (trisquel), 64 sha256, 128 sha512.
func hashFor(digest string) (string, hash.Hash, string) {
	if i := strings.Index(digest, ":"); i >= 0 {
		algo := strings.ToLower(digest[:i])
		digest = digest[i+1:]
		switch algo {
		case "md5":
			return digest, md5.New(), "md5"
		case "sha1":
			return digest, sha1.New(), "sha1"
		case "sha256":
			return digest, sha256.New(), "sha256"
		case "sha512":
			return digest, sha512.New(), "sha512"
		case "b2sum", "blake2", "blake2b":
			b, err := blake2b.New512(nil)
			if err != nil {
				return "", nil, ""
			}
			return digest, b, "b2"
		}
		return "", nil, "" // unknown prefix: warn+skip like Bash
	}
	switch len(digest) {
	case 32:
		return digest, md5.New(), "md5"
	case 40:
		return digest, sha1.New(), "sha1"
	case 64:
		return digest, sha256.New(), "sha256"
	case 128:
		return digest, sha512.New(), "sha512"
	}
	return "", nil, ""
}

// prettyNameFor: PRETTY_OS_NAME parity — the catalog info Name field
// (pretty_name), falling back to the bare OS name on any miss.
func prettyNameFor(osName string) string {
	if cat, err := qelib.FindTool("quickget-catalog"); err == nil {
		if out, err := execCommand(cat, "info", osName).Output(); err == nil {
			if f := strings.SplitN(strings.TrimSpace(string(out)), "|", 2); f[0] != "" {
				return f[0]
			}
		}
	}
	return osName
}
