// net.go: small network helpers — the embedded answer-file server
// and a plain HTTP download for the virtio-win driver ISO.
package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// seedPublicFiles is the allowlist of artDir basenames the embedded
// server may serve — everything else is host-side run state, never
// guest payload: id_ed25519 (the ephemeral SSH private key),
// serial.log, events.jsonl, state.json, manifest.json and every
// dotfile including the .install-done marker itself. Default-deny:
// directory listings are off and a provider that needs a new
// fetchable file must add it here consciously (QP-SEC-001).
var seedPublicFiles = map[string]bool{
	"answer.toml": true, "answer.txt": true, "auto_inst.cfg.pl": true,
	"autoinst.xml": true, "autoinstall.yaml": true, "autounattend.xml": true,
	"configuration-bios.nix": true, "configuration-efi.nix": true,
	"config.yaml": true, "firstboot.sh": true,
	"ignition.json": true, "install.conf": true, "install.sh": true,
	"install.toml": true, "inst.rsc": true, "keys.pub": true,
	"ks.cfg": true, "ks.json": true, "preseed.cfg": true, "qp.pub": true,
	"updates.img":  true,
	"qp-plant.sh":  true,
	"setup.apkovl": true, "user-data": true, "meta-data": true,
	"vendor-data": true, "network-config": true,
	// macOS recovery: qpinst.sh rides the seed ISO but the payload
	// pieces (InstallAssistant era + InstallESD era + the plist the
	// watcher stages) are HTTP-only — every fetch 404'd behind the
	// allowlist and startosinstall died with "an Internet connection
	// is required" on the recovery stub app.
	"macsetup.sh": true, "qpinst.sh": true,
	"InstallAssistant.pkg": true,
	"InstallESDDmg.pkg":    true, "InstallESDDmg.chunklist": true,
	"InstallESD.dmg": true, "InstallESD.chunklist": true,
	"InstallInfo.plist": true,
	// solus-clone: the openssh-server dep closure is staged in the
	// seed dir and installed locally inside the chroot — guest eopkg
	// fetches under TCG proved 30-45min slow. Closure names vary by
	// repo state, so the allowlist admits the .eopkg suffix below
	// instead of fixed basenames.
}

// seedHandler serves allowlisted payloads and appends one line per
// request to <dir>/http.log — QP-OBS-004: which seed file the guest
// asked for, when, and what it got back.
func seedHandler(dir string) http.Handler {
	fileServer := http.FileServer(http.Dir(dir))
	logPath := dir + "/http.log"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		// No subdirectories, no dotfiles, allowlist only — denied
		// requests are logged too: a guest probing for files it
		// shouldn't see is itself diagnostic evidence. Backslashes
		// are rejected outright: path.Base only splits on '/', so a
		// decoded %5c survives every check above and Windows hosts
		// resolve it as a separator inside FileServer (traversal to
		// any *.eopkg on disk).
		if strings.Contains(strings.TrimPrefix(r.URL.Path, "/"), "/") ||
			strings.Contains(r.URL.Path, "\\") ||
			strings.HasPrefix(name, ".") ||
			(!seedPublicFiles[name] && !strings.HasSuffix(name, ".eopkg")) {
			http.NotFound(w, r)
			seedLog(logPath, r, 404)
			return
		}
		lw := &statusWriter{ResponseWriter: w, status: 200}
		fileServer.ServeHTTP(lw, r)
		seedLog(logPath, r, lw.status)
	})
}

// seedLog appends one request line to the guest-fetch log.
// EscapedPath keeps %0a-style encodings encoded — URL.Path arrives
// decoded, so a raw Path would let a request smuggle newlines into
// the log and forge entries (QP-SEC log-injection).
func seedLog(logPath string, r *http.Request, status int) {
	line := fmt.Sprintf("%s %s %s %d\n",
		time.Now().UTC().Format(time.RFC3339),
		r.Method, r.URL.EscapedPath(), status)
	if f, err := os.OpenFile(logPath,
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString(line)
		f.Close()
	}
}

// statusWriter captures the response code for the request log —
// FileServer writes 200/304/404 through WriteHeader.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// startSeedHTTPServer serves dir over loopback HTTP and returns the
// bound port — slirp guests reach the host at 10.0.2.2, so a d-i
// `preseed/url=http://10.0.2.2:PORT/...` lands here. POST /done drops
// a .install-done marker file: installers that can call back (proxmox
// post-installation-webhook) signal completion over the same channel
// instead of a poweroff or serial scrape. The server lives until the
// run closes it at reconfigure (or exits).
func startSeedHTTPServer(dir string) (int, *http.Server, error) {
	return startSeedHTTPServerPref(dir, 0)
}

// startSeedHTTPServerPref is startSeedHTTPServer with a preferred
// port: resume rebinds the port the previous incarnation recorded so
// answer-file media (whose fetch URL was baked at prepare time) keeps
// resolving. When the preferred port is taken the bind falls back to
// an ephemeral one — serial providers re-type the fresh URL into the
// guest, so only baked-media installs depend on the exact port.
func startSeedHTTPServerPref(dir string, prefPort int) (int, *http.Server, error) {
	mux := http.NewServeMux()
	mux.Handle("/", seedHandler(dir))
	mux.HandleFunc("/done", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		// A real installer webhook always carries a payload — an empty
		// POST is not a completion signal (QP-COMP-015).
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
		if err != nil || len(body) == 0 {
			http.Error(w, "empty body", http.StatusBadRequest)
			return
		}
		if len(body) > 1<<20 {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		if err := os.WriteFile(dir+"/.install-done", body, 0o644); err == nil {
			w.WriteHeader(http.StatusNoContent)
		} else {
			http.Error(w, "marker", http.StatusInternalServerError)
		}
	})
	var ln net.Listener
	var err error
	if prefPort > 0 {
		ln, err = net.Listen("tcp",
			fmt.Sprintf("127.0.0.1:%d", prefPort))
	}
	if ln == nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return 0, nil, err
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	return ln.Addr().(*net.TCPAddr).Port, srv, nil
}

// startSyslogSink binds a UDP listener on loopback and appends every
// datagram to <dir>/anaconda-syslog.log — the receiving end of
// `inst.syslog=10.0.2.2:PORT`: the installer environment's rsyslog
// forwards its full log set (anaconda.log, storage.log, dbus.log,
// program.log) so module crashes that leave only "exited with
// status" on the tmux pane become debuggable from the host. Returns
// the bound port; the socket lives for the process lifetime (the run
// dir outlives any single install VM anyway).
func startSyslogSink(dir string) (int, error) {
	logPath := dir + "/anaconda-syslog.log"
	write := func(b []byte) {
		f, err := os.OpenFile(logPath,
			os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(b)
			if len(b) == 0 || b[len(b)-1] != '\n' {
				_, _ = f.WriteString("\n")
			}
			f.Close()
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	// UDP on the same port: rsyslog's `@host` (UDP) vs `@@host` (TCP)
	// depends on the dracut hook vintage — anaconda's own remotelog
	// path uses plain sockets. Listening on both costs nothing and
	// guarantees whichever wire format the image emits, lands.
	udp, uerr := net.ListenUDP("udp",
		&net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port})
	if uerr == nil {
		go func() {
			buf := make([]byte, 64*1024)
			for {
				n, err := udp.Read(buf)
				if err != nil {
					return
				}
				write(buf[:n])
			}
		}()
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(struct{ io.Writer }{writeFunc(write)}, c)
			}()
		}
	}()
	return port, nil
}

type writeFunc func([]byte)

func (w writeFunc) Write(p []byte) (int, error) { w(p); return len(p), nil }

// fetchFile downloads url to dest — used for the virtio-win ISO the
// Windows provider needs when quickget was told --disable-unattended,
// and for NetBSD's serial boot-com companion. Writes via a .part file
// so a torn download can't masquerade as done. $QE_FETCH_SEED/<base>
// pre-stages a complete payload (hardlink when same-fs, else copy) —
// the same contract quickget's fetch uses so e2e retries never
// re-download media the stash already verified.
func fetchFile(url, dest string) error {
	if d := os.Getenv("QE_FETCH_SEED"); d != "" {
		// The stash mirrors remote artifacts — key on the URL's
		// basename (boot-com.iso), not the local dest name.
		src := d + "/" + url[strings.LastIndexByte(url, '/')+1:]
		if err := os.Link(src, dest); err == nil {
			return nil
		}
		if in, err := os.Open(src); err == nil {
			if out, err := os.Create(dest); err == nil {
				_, err = io.Copy(out, in)
				cerr := out.Close()
				in.Close()
				if err == nil && cerr == nil {
					return nil
				}
			} else {
				in.Close()
			}
		}
	}
	var resp *http.Response
	var err error
	// One flaky hop shouldn't seal a run — the boot-com.iso fetch sits
	// behind the same CDN the catalog ISO survived, and a single torn
	// body used to be a permanent prepare failure.
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
		resp, err = http.Get(url)
		if err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	// Random O_EXCL temp name in the dest dir — a predictable ".part"
	// suffix would let a planted symlink redirect the download.
	pf, err := os.CreateTemp(filepath.Dir(dest), ".part-*")
	if err != nil {
		return err
	}
	part := pf.Name()
	n, err := io.Copy(pf, resp.Body)
	cerr := pf.Close()
	// A torn body with no Content-Length (chunked) ends io.Copy with
	// io.EOF — the partial file would be renamed as if complete and
	// blow up later with "unexpected EOF" (netbsd's boot-com.iso hit
	// exactly that on a flaky link).
	if err == nil && resp.ContentLength >= 0 && n != resp.ContentLength {
		err = fmt.Errorf("GET %s: short read %d/%d bytes", url, n, resp.ContentLength)
	}
	if err != nil {
		os.Remove(part)
		return err
	}
	if cerr != nil {
		os.Remove(part)
		return cerr
	}
	return os.Rename(part, dest)
}
