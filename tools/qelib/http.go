// Shared HTTP clients and probes — curl --connect-timeout/--max-time
// parity: probes die in 30s, downloads bound dial+header but stream
// unbounded.
package qelib

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// QE_CHAOS_HOSTS="host1,host2" (or "*") makes every dial to those
// hosts fail — runner-side mirror-down injection for chaos/soak
// runs (HP-18). Read lazily per dial so tests can toggle it; the
// per-dial cost is trivial next to a network connection.
func chaosBlocked(addr string) bool {
	hosts := os.Getenv("QE_CHAOS_HOSTS")
	if hosts == "" {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	for _, h := range strings.Split(hosts, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "*" || h == host {
			return true
		}
	}
	return false
}

var chaosDialer = &net.Dialer{Timeout: 15 * time.Second}

// HTTPTransport is the shared transport policy: 15s dial/TLS,
// 30s response-header bounds.
var HTTPTransport = &http.Transport{
	DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if chaosBlocked(addr) {
			return nil, fmt.Errorf("chaos: injected dial failure to %s", addr)
		}
		return chaosDialer.DialContext(ctx, network, addr)
	},
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
}

// TLSInsecure: QUICKGET_INSECURE parity — "1"/"true" disables
// certificate verification (curl --insecure). The flag sets the env
// for spawned tools, so it is read once at transport init.
func TLSInsecure() bool {
	v := os.Getenv("QUICKGET_INSECURE")
	return v == "1" || v == "true"
}

func init() {
	if TLSInsecure() {
		HTTPTransport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // deliberate curl -k parity
	}
}

// ProbeClient for bounded reachability/metadata probes.
var ProbeClient = &http.Client{Timeout: 30 * time.Second, Transport: HTTPTransport}

// redirectGuard enforces proto-redir =http,https parity: redirects
// may never leave the http(s) schemes (blocks redirect -> file://
// etc.) and are bounded like curl --max-redirs.
func redirectGuard(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("too many redirects")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("redirect to disallowed scheme %q", req.URL.Scheme)
	}
	return nil
}

// DLClient for payload downloads — no Timeout: multi-GB transfers
// must not be killed by a blanket deadline (the stall watchdog in
// fetch.go drops hung connections instead).
var DLClient = &http.Client{Transport: HTTPTransport, CheckRedirect: redirectGuard}

// RedirClient resolves redirect chains for metadata probes —
// bounded like ProbeClient so a hung server cannot stall quickget
// forever, with the same scheme/hop guard as downloads.
var RedirClient = &http.Client{Timeout: 30 * time.Second, Transport: HTTPTransport,
	CheckRedirect: redirectGuard}

// WebCheck: HEAD reachability probe with a GET Range:bytes=0-0
// fallback — web_check parity (presigned/CDN URLs that 403 HEAD).
func WebCheck(url string, headers map[string]string) bool {
	req, err := http.NewRequest(http.MethodHead, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "curl/8.0.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if resp, err := ProbeClient.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return true
		}
	}
	req, err = http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("User-Agent", "curl/8.0.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := ProbeClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

// FetchRange GETs bytes [start,end] inclusive of u. Servers that
// ignore Range return the full body — callers must cap reads at
// end-start+1 themselves. Bounded by ProbeClient like WebCheck.
func FetchRange(u string, start, end int64) ([]byte, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("User-Agent", "curl/8.0.0")
	resp, err := ProbeClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, end-start+1))
}

// FetchString GETs a URL and returns the body, bounded to limit
// bytes. Mirrors web_pipe.
func FetchString(u string, limit int64) (string, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return "", err
	}
	// curl UA parity: some CDNs (amazonlinux) reject the Go default.
	req.Header.Set("User-Agent", "curl/8.0.0")
	r, err := ProbeClient.Do(req)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return "", fmt.Errorf("http %d", r.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, limit))
	return string(b), err
}

// FinalURL resolves the last redirect target (web_redirect parity).
func FinalURL(u string) (string, error) {
	r, err := RedirClient.Get(u)
	if err != nil {
		return "", err
	}
	r.Body.Close()
	return r.Request.URL.String(), nil
}

// UbuntuDailyCodename returns the first (newest-first) launchpad
// series name whose daily-live SHA256SUMS exists on cdimage.
// Injectable seams for offline testing (same pattern as checkClient
// in quickget-catalog).
var httpFetch = FetchString
var httpProbeURL = WebCheck

func UbuntuDailyCodename(osName string) (string, error) {
	body, err := httpFetch("https://api.launchpad.net/devel/ubuntu/series", 4<<20)
	if err != nil {
		return "", err
	}
	var j struct {
		Entries []struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	if json.Unmarshal([]byte(body), &j) != nil {
		return "", fmt.Errorf("launchpad parse")
	}
	for _, e := range j.Entries {
		if httpProbeURL(fmt.Sprintf("https://cdimage.ubuntu.com/%s/%s/daily-live/current/SHA256SUMS", osName, e.Name), nil) {
			return e.Name, nil
		}
	}
	return "", nil
}
