// tools/quickget-vm/fetch_parallel.go: range-parallel downloads —
// mirrors throttle per TCP connection, so N concurrent Range streams
// multiply effective bandwidth where a single stream stalls at a few
// KB/s (aria2-style). The .part is preallocated to the remote size and
// each worker pwrite()s its slice; a <part>.ranges sidecar records
// per-range progress so a crash or retry resumes mid-file instead of
// restarting. fetchOnce detects range support on its own GET (a 206
// carries the total in Content-Range; a 200 means single-stream) —
// no probe request is wasted.
package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// parDL is the worker client: same policy as DLClient but with HTTP/2
// disabled. h2 multiplexes every stream onto ONE TCP connection, which
// would collapse N workers back into a single throttled pipe — the
// whole point of range-parallel is N independent connections. The
// client is cloned so CheckRedirect and the transport's TLS/dial
// policy (incl. QUICKGET_INSECURE) carry over untouched.
var parDL = func() *http.Client {
	c := *httpDL
	if t, ok := httpDL.Transport.(*http.Transport); ok {
		nt := t.Clone()
		nt.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		c.Transport = nt
	}
	return &c
}()

const (
	// parDefaultConn is the worker count when QE_DL_PARALLEL is
	// unset; "0"/"1" disables the parallel path entirely. Mirrors
	// throttle per-connection (~50-500KB/s observed on SourceForge),
	// so aggregate throughput scales with worker count — 12 workers
	// measured ~5-7MB/s on unthrottled edges vs ~500KB/s single.
	parDefaultConn = 12
	parMaxConn     = 16
	// parMaxAttempts bounds GET resumes per worker inside one
	// fetchOnce call; the outer fetch()/quickget retries keep
	// resuming via the sidecar across process restarts.
	parMaxAttempts = 30
)

// parMinSize is the smallest remaining span worth splitting — below
// it the extra handshakes cost more than they save. Var for tests.
var parMinSize int64 = 64 << 20

var errRangeIgnored = errors.New("server ignored Range header")

// parConns resolves QE_DL_PARALLEL: unset → parDefaultConn, <2 →
// disabled, N → clamped worker count.
func parConns() int {
	v := os.Getenv("QE_DL_PARALLEL")
	if v == "" {
		return parDefaultConn
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 2 {
		return 0
	}
	if n > parMaxConn {
		return parMaxConn
	}
	return n
}

// parRange is one worker's inclusive [S,E] span; D counts bytes
// already written inside it.
type parRange struct {
	S int64 `json:"s"`
	E int64 `json:"e"`
	D int64 `json:"d"`
}

// parState is the <part>.ranges sidecar: Total is the remote size,
// Base the trusted sequential prefix [0,Base) already on disk before
// parallel mode took over, and Ranges tile [Base,Total) contiguously.
// URL is the redirect-resolved endpoint the workers ranged against —
// persisted so a resume does not have to re-walk (and re-learn) the
// chain; empty on sidecars written before the field existed.
type parState struct {
	V      int        `json:"v"`
	Total  int64      `json:"total"`
	Base   int64      `json:"base"`
	URL    string     `json:"url,omitempty"`
	Ranges []parRange `json:"ranges"`

	mu sync.Mutex
}

func parSidecar(part string) string { return part + ".ranges" }

// loadParState reads and validates a sidecar: ranges must tile
// [Base,Total) contiguously with sane progress or the state is
// untrustworthy and treated as absent.
func loadParState(path string) *parState {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var st parState
	if json.Unmarshal(b, &st) != nil || st.V != 1 || st.Total <= 0 ||
		len(st.Ranges) == 0 || st.Base < 0 || st.Base >= st.Total {
		return nil
	}
	want := st.Base
	for i := range st.Ranges {
		r := &st.Ranges[i]
		if r.S != want || r.E < r.S || r.E >= st.Total ||
			r.D < 0 || r.D > r.E-r.S+1 {
			return nil
		}
		want = r.E + 1
	}
	if want != st.Total {
		return nil
	}
	return &st
}

func saveParState(path string, st *parState) error {
	st.mu.Lock()
	b, err := json.Marshal(st)
	st.mu.Unlock()
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// contentRangeTotal parses "bytes start-end/TOTAL" — the total size a
// 206 response declares. ok=false on any malformed header.
func contentRangeTotal(resp *http.Response) (int64, bool) {
	cr := resp.Header.Get("Content-Range")
	i := strings.LastIndex(cr, "/")
	if i < 0 {
		return 0, false
	}
	total, err := strconv.ParseInt(cr[i+1:], 10, 64)
	if err != nil || total <= 0 {
		return 0, false
	}
	return total, true
}

// tileRanges splits [base,total) into n contiguous inclusive ranges
// of near-equal size.
func tileRanges(total, base int64, n int) *parState {
	st := &parState{V: 1, Total: total, Base: base}
	span := total - base
	per := span / int64(n)
	extra := span % int64(n)
	pos := base
	for i := 0; i < n; i++ {
		sz := per
		if int64(i) < extra {
			sz++
		}
		if sz <= 0 {
			continue
		}
		st.Ranges = append(st.Ranges, parRange{S: pos, E: pos + sz - 1})
		pos += sz
	}
	return st
}

// fetchParallelResume handles a fetchOnce call whose .part already
// has a parallel sidecar: the staging file must still be the
// preallocated image the sidecar describes, then the ranges resume.
// (0,false) sends the caller down the classic path.
func fetchParallelResume(url, part, wantSHA string) (int, bool) {
	sc := parSidecar(part)
	st := loadParState(sc)
	if st == nil {
		// Missing or corrupt sidecar — drop it so the .part size
		// check sees the real file.
		os.Remove(sc)
		return 0, false
	}
	if fi, err := os.Stat(part); err != nil || fi.Size() < st.Total {
		// The preallocated staging file is gone or truncated — the
		// sequential prefix it held is lost too, so the partial
		// state cannot be honoured. Restart clean.
		os.Remove(sc)
		os.Remove(part)
		return 0, false
	}
	// Workers must range against the redirect-resolved endpoint the
	// sidecar was built with — the caller's url may still be a
	// page-form link whose chain serves an HTML interstitial to the
	// Referer net/http adds per hop. Legacy sidecars lack the field:
	// resolve once here (rare path, one probe).
	wurl := st.URL
	if wurl == "" {
		wurl = resolveFinalURL(url)
	}
	return parRun(wurl, part, sc, st, wantSHA)
}

// fetchParallelBegin takes over a download whose GET just returned
// 206: total/have came from that response's Content-Range, so no
// probe request was needed. The caller has already verified
// total-have >= parMinSize and parConns() >= 2. Tiles the remainder,
// preallocates the staging file and drives the workers.
func fetchParallelBegin(url, part, wantSHA string, total, have int64) int {
	st := tileRanges(total, have, parConns())
	if len(st.Ranges) == 0 {
		return 1
	}
	st.URL = url
	sc := parSidecar(part)
	if err := saveParState(sc, st); err != nil {
		return 1
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		os.Remove(sc)
		return 1
	}
	if err := f.Truncate(total); err != nil {
		f.Close()
		os.Remove(sc)
		return 1
	}
	f.Close()
	rc := runParallel(url, part, sc, st, wantSHA)
	if rc < 0 {
		// Server flipped to ignoring Range mid-flight — drop the
		// sparse staging file; the next attempt's plain 200 takes
		// the single-stream path from zero.
		os.Remove(sc)
		os.Remove(part)
		return 1
	}
	return rc
}

// parRun drives the state machine and translates runParallel's -1
// (server ignored Range mid-flight) into a clean single-stream
// fallback: drop the sparse staging file and its sidecar so the
// classic path restarts from zero.
func parRun(url, part, sc string, st *parState, wantSHA string) (int, bool) {
	rc := runParallel(url, part, sc, st, wantSHA)
	if rc < 0 {
		os.Remove(sc)
		os.Remove(part)
		return 0, false
	}
	return rc, true
}

// runParallel drives every range to completion. Returns fetchVerify's
// rc on success, 1 on failure (state saved for the next resume), and
// -1 when the server flipped to ignoring Range mid-flight.
func runParallel(url, part, sc string, st *parState, wantSHA string) int {
	f, err := os.OpenFile(part, os.O_WRONLY, 0)
	if err != nil {
		return 1
	}
	defer f.Close()

	prog := &progressPrinter{total: st.Total, have: st.Base}
	st.mu.Lock()
	for i := range st.Ranges {
		prog.have += st.Ranges[i].D
	}
	st.mu.Unlock()
	var pmu sync.Mutex
	add := func(n int64) {
		pmu.Lock()
		prog.add(n)
		pmu.Unlock()
	}

	var wg sync.WaitGroup
	errCh := make(chan error, len(st.Ranges))
	norange := make(chan struct{}, 1)
	for i := range st.Ranges {
		wg.Add(1)
		go func(rg *parRange) {
			defer wg.Done()
			if err := parWorker(url, f, st, rg, add); err != nil {
				if errors.Is(err, errRangeIgnored) {
					select {
					case norange <- struct{}{}:
					default:
					}
				} else {
					errCh <- err
				}
			}
		}(&st.Ranges[i])
	}
	// Sidecar flush: workers update D under st.mu; a 2s ticker keeps
	// on-disk progress fresh enough that a kill loses ~2s per range,
	// and the post-Wait save lands the final state.
	saveStop := make(chan struct{})
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-saveStop:
				return
			case <-t.C:
				saveParState(sc, st)
			}
		}
	}()
	wg.Wait()
	close(saveStop)
	saveParState(sc, st)
	pmu.Lock()
	prog.finish()
	pmu.Unlock()

	select {
	case <-norange:
		return -1
	default:
	}
	if len(errCh) > 0 {
		return 1
	}
	if err := os.Remove(sc); err != nil {
		return 1
	}
	return fetchVerify(part, wantSHA)
}

// parWorker streams one range to completion, resuming its own GET
// after every dropped connection. rg.D tracks bytes written and is
// guarded by st.mu for the sidecar flush.
func parWorker(url string, f *os.File, st *parState, rg *parRange, add func(int64)) error {
	end := rg.E // inclusive
	off := rg.S + rg.D
	attempts := 0
	for off <= end {
		if attempts >= parMaxAttempts {
			return fmt.Errorf("range %d-%d: %d attempts exhausted", rg.S, rg.E, attempts)
		}
		attempts++
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, end))
		resp, err := parDL.Do(req)
		if err != nil {
			time.Sleep(retryBackoff(attempts))
			continue
		}
		if resp.StatusCode == http.StatusOK {
			resp.Body.Close()
			return errRangeIgnored
		}
		if resp.StatusCode != http.StatusPartialContent {
			resp.Body.Close()
			if resp.StatusCode >= 500 {
				time.Sleep(retryBackoff(attempts))
				continue
			}
			return fmt.Errorf("range %d-%d: HTTP %d", rg.S, rg.E, resp.StatusCode)
		}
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
		w := &offsetWriter{f: f, off: off}
		// rg.D tracks WRITTEN bytes continuously — io.Copy only
		// returns at range end or connection loss, so accounting at
		// copy-return would forfeit minutes of in-flight progress on
		// every kill. The callback fires per WriteAt chunk.
		w.onWrite = func(abs int64) {
			st.mu.Lock()
			rg.D = abs - rg.S
			st.mu.Unlock()
		}
		remaining := end - off + 1
		_, cerr := io.Copy(w, &parReader{
			r:    io.LimitReader(resp.Body, remaining),
			last: &lastRead,
			add:  add,
		})
		close(done)
		resp.Body.Close()
		off = w.off
		if cerr != nil {
			time.Sleep(retryBackoff(attempts))
			continue
		}
		// Clean EOF short of the range end: the server truncated the
		// body without an error — loop around for a fresh Range.
	}
	return nil
}

// parReader mirrors stallWatchReader for the parallel workers: pings
// the stall watchdog and reports bytes for the progress meter.
type parReader struct {
	r    io.Reader
	last *atomic.Int64
	add  func(int64)
}

func (p *parReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.last.Store(time.Now().UnixNano())
		p.add(int64(n))
	}
	return n, err
}

// offsetWriter pwrite()s each chunk at its absolute file offset —
// concurrent workers never share a file position. onWrite, when set,
// reports the absolute offset after every successful write so range
// progress survives mid-stream kills.
type offsetWriter struct {
	f       *os.File
	off     int64
	onWrite func(abs int64)
}

func (w *offsetWriter) Write(p []byte) (int, error) {
	n, err := w.f.WriteAt(p, w.off)
	w.off += int64(n)
	if w.onWrite != nil {
		w.onWrite(w.off)
	}
	return n, err
}

func retryBackoff(attempt int) time.Duration {
	d := time.Duration(attempt) * 2 * time.Second
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}
