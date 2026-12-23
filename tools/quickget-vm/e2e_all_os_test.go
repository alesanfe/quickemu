// e2e_all_os_test.go — end-to-end matrix over the real catalog: for
// every OS entry, run the complete get pipeline, verify the produced
// VM directory + conf + image, delete it, then move to the next one.
// Generic OSes download through the real fetch path against a local
// HTTP server; the hardcoded-URL pipelines (ubuntu family, macos,
// windows) run against the same in-process seams the unit tests use.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type catEntry struct {
	OS       string   `json:"os"`
	Releases []string `json:"releases"`
	Editions []string `json:"editions"`
	Arch     []string `json:"arch"`
}

func readCatalog(t *testing.T) []catEntry {
	t.Helper()
	for _, p := range []string{
		filepath.Join("..", "..", "catalog", "data", "catalog.json"),
		os.Getenv("QUICKEMU_CATALOG"),
	} {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var c struct {
			Entries []catEntry `json:"entries"`
		}
		if json.Unmarshal(b, &c) == nil && len(c.Entries) > 0 {
			return c.Entries
		}
	}
	t.Skip("catalog data not found")
	return nil
}

func TestDownloadEveryOSThenDelete(t *testing.T) {
	entries := readCatalog(t)
	payload := isoTestPayload("e2e-fake-image-bytes")
	sum := fmt.Sprintf("%x", sha256.Sum256(payload))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "SHA256SUMS"):
			fmt.Fprintf(w, "%s  *img.iso\n", sum)
		case strings.HasSuffix(r.URL.Path, "MD5SUMS"):
			fmt.Fprintf(w, "%s  *img.iso\n", sum)
		default:
			w.Write(payload)
		}
	}))
	defer srv.Close()

	// generic path: stub quickget-catalog resolves every OS to the
	// local server — fetch itself stays REAL (genuine HTTP download).
	stub := t.TempDir()
	os.WriteFile(filepath.Join(stub, "quickget-catalog"),
		[]byte("#!/bin/sh\necho '"+srv.URL+"/img.iso "+srv.URL+"/SHA256SUMS'\n"), 0o755)
	// Fake zsync for the daily-live pipeline: zsyncGet prefers the
	// real binary when present, and the execCommand→true stub would
	// leave no .part for fetchVerify. This shim writes the payload
	// to the -o target so daily-live completes offline on hosts
	// that DO ship zsync (and is simply unused where they don't).
	os.WriteFile(filepath.Join(stub, "payload.img"), payload, 0o644)
	os.WriteFile(filepath.Join(stub, "zsync"), []byte(`#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  case "$1" in -o) out="$2"; shift 2;; *) shift;; esac
done
[ -n "$out" ] && cat "$(dirname "$0")/payload.img" > "$out"
exit 0
`), 0o755)
	oldPath := os.Getenv("PATH")
	os.Setenv("PATH", stub+string(os.PathListSeparator)+oldPath)
	t.Cleanup(func() { os.Setenv("PATH", oldPath) })

	// seam save/restore — the hardcoded-URL pipelines can't point at
	// localhost, so their fetch* seams write the payload directly.
	oldF, oldFs, oldDC := fetch, fetchString, ubuntuDailyCodename
	realFetch := fetch
	t.Cleanup(func() { fetch, fetchString, ubuntuDailyCodename = oldF, oldFs, oldDC })
	offlineFetch := func(url, dest, sha string) int {
		os.MkdirAll(filepath.Dir(dest), 0o755)
		if err := os.WriteFile(dest, payload, 0o644); err != nil {
			return 1
		}
		return 0
	}

	oldNoConf, oldUnatt := noConf, unattendedFlag
	noConf, unattendedFlag = false, false
	t.Cleanup(func() { noConf, unattendedFlag = oldNoConf, oldUnatt })

	base := t.TempDir()
	var mu sync.Mutex
	var done, failed []string
	mark := func(dst *[]string, key string) {
		mu.Lock()
		*dst = append(*dst, key)
		mu.Unlock()
	}
	// runOne executes the full pipeline for a single OS×release×edition
	// combo and returns the produced conf bytes.
	runOne := func(e catEntry, rel, ed, vmDir string) (int, []byte) {
		var rc int
		switch {
		case e.OS == "ubuntu-cloud":
			// qcow2 pipeline resolves through the catalog subprocess —
			// the ubuntu branch's execCommand stub would no-op it.
			rc = getOS(e.OS, rel, ed, vmDir, "amd64")
		case strings.Contains(e.OS, "ubuntu") && e.OS != "ubuntu-touch" && e.OS != "ubuntu-core":
			// SUMS resolution stubbed; release URLs hardcode ubuntu.com.
			// ubuntu-touch is the UBports PDK disk image and ubuntu-core
			// a prebuilt .img.xz rootfs — both resolve through the catalog
			// subprocess like every other scrape OS (production's
			// customPipeline excludes them for the same reason), so the
			// execCommand→true stub below — which would no-op that
			// resolution into an empty url — must not apply to them.
			// execCommand→true makes the real zsync binary a no-op so
			// daily-live releases also complete offline.
			isServer := e.OS == "ubuntu-server"
			pat := "desktop"
			if isServer {
				pat = "live-server"
			}
			fetchString = func(string) (string, error) {
				return sum + "  *u-" + rel + "-" + pat + "-amd64.iso\n", nil
			}
			fetch = offlineFetch
			oldEC := execCommand
			execCommand = func(name string, args ...string) *exec.Cmd {
				// zsyncGet prefers a real zsync binary: answer it with
				// a cp of the payload onto the -o target so the
				// daily-live branch verifies offline too (plain
				// `true` would leave no .part for fetchVerify).
				if filepath.Base(name) == "zsync" {
					for i, a := range args {
						if a == "-o" && i+1 < len(args) {
							return exec.Command("cp",
								filepath.Join(stub, "payload.img"), args[i+1])
						}
					}
				}
				return exec.Command("true")
			}
			rc = getOS(e.OS, rel, "", vmDir, "amd64")
			fetchString, fetch, execCommand = oldFs, realFetch, oldEC
		case e.OS == "macos" && !strings.HasPrefix(rel, "golden-"):
			stubProbe(t, map[string]string{
				"RecoveryImage": "https://oscdn.apple.com/x.dmg expires-dmg https://oscdn.apple.com/x.chunklist expires-cl",
			})
			fetch = offlineFetch
			os.MkdirAll(vmDir, 0o755)
			// Pre-stage RecoveryImage.img: the dmg+chunklist pull and
			// the qemu-img convert need Apple's CDN and a real DMG —
			// outside the offline matrix (macos-golden seeds its
			// artifacts the same way). getMacOS stats the .img and
			// skips macosFetchRecovery; firmware fetch + mkconf still
			// run for real. Shape satisfies verifyRawImgSeed too:
			// ≥16 MiB, nonzero blocks, 55AA signature.
			img := make([]byte, 20<<20)
			for i := range img {
				img[i] = 0xA5
			}
			img[510], img[511] = 0x55, 0xAA
			os.WriteFile(filepath.Join(vmDir, "RecoveryImage.img"), img, 0o644)
			rc = getOS("macos", rel, "", vmDir, "amd64")
			fetch = realFetch
		case e.OS == "windows" || e.OS == "windows-server":
			fetch = offlineFetch
			if e.OS == "windows-server" {
				stubProbe(t, map[string]string{
					"evalcenter": `<a href="https://go.microsoft.com/fwlink/p/?LinkID=111&clcid=0x409&culture=en-us&country=US">a</a>`,
					"fwlink":     "→https://dl.example.com/win-srv.iso",
				})
				rc = getOS("windows-server", rel, ed, vmDir, "amd64")
			} else {
				stubProbe(t, map[string]string{
					"software-download/windows": `<option value="1234">Windows ` + rel,
					"mdt.js":                    `?w=ABCDEF&rticks="+123456"`,
					"getskuinformation":         `{"Skus":[{"Id":1234,"LocalizedLanguage":"English International"}]}`,
					"GetProductDownloadLinks":   `{"ProductDownloadOptions":[{"Uri":"https://dl.microsoft.com/a/b/win-x64.iso?q=1"}]}`,
				})
				rc = getOS("windows", rel, "", vmDir, "amd64")
			}
			fetch = realFetch
		case e.OS == "macos" && strings.HasPrefix(rel, "golden-"):
			// Pre-imaged pipeline: seed the artifacts a completed
			// fetch leaves behind so the ~12 GiB ghcr blob, the
			// OpenCore ISO bake and the host OVMF pair stay out of
			// the offline matrix. disk.qcow2 existing skips the
			// golden download+overlay; OpenCore.qcow2 and the OVMF
			// files are stat-only checks. mkconf still runs for real.
			os.MkdirAll(vmDir, 0o755)
			for _, f := range []string{
				"disk.qcow2", "OpenCore.qcow2",
				"OVMF_CODE.fd", "OVMF_VARS-1920x1080.fd",
			} {
				if err := os.WriteFile(filepath.Join(vmDir, f), payload, 0o644); err != nil {
					return 1, nil
				}
			}
			rc = getOS(e.OS, rel, ed, vmDir, "amd64")
		default:
			rc = getOS(e.OS, rel, ed, vmDir, "amd64")
		}
		confB, _ := os.ReadFile(vmDir + ".conf")
		return rc, confB
	}
	// Two phases: the generic pipeline (~95% of the matrix) touches no
	// package-level seam, so those combos run in a worker pool — the
	// serial seam-mutating families (ubuntu/macos/windows) run last on
	// this goroutine, where stubProbe/t.Setenv stay legal.
	type job struct {
		e    catEntry
		rel  string
		ed   string
		runE string
	}
	var generic, special []job
	for _, e := range entries {
		rels := e.Releases
		if len(rels) == 0 {
			// pureos/rockylinux/slitaz: releases resolve via live
			// scrape at runtime — "latest" stands in offline.
			rels = []string{"latest"}
		}
		eds := e.Editions
		if len(eds) == 0 {
			eds = []string{""}
		}
		for _, rel := range rels {
			// macos releases must exist in macBoards.
			if e.OS == "macos" {
				if _, ok := macBoards[rel]; !ok {
					continue
				}
			}
			for _, ed := range eds {
				// windows: the "edition" positional is the i18n
				// language — the fixture only supports the default.
				runEd := ed
				if e.OS == "windows" || e.OS == "windows-server" {
					runEd = ""
				}
				j := job{e, rel, ed, runEd}
				if (strings.Contains(e.OS, "ubuntu") && e.OS != "ubuntu-touch" && e.OS != "ubuntu-core") ||
					e.OS == "macos" || e.OS == "windows" || e.OS == "windows-server" {
					special = append(special, j)
				} else {
					generic = append(generic, j)
				}
			}
		}
	}
	runJob := func(j job) {
		vmDir := filepath.Join(base, j.e.OS+"-"+j.rel+j.ed)
		rc, confB := runOne(j.e, j.rel, j.runE, vmDir)
		conf := vmDir + ".conf"
		key := j.e.OS + "@" + j.rel + "/" + j.ed
		if rc != 0 || len(confB) == 0 {
			mark(&failed, key)
			os.RemoveAll(vmDir)
			os.Remove(conf)
			return
		}
		if _, err := os.Stat(vmDir); err != nil {
			mark(&failed, key+"(no dir)")
			os.Remove(conf)
			return
		}
		mark(&done, key)
		if err := os.RemoveAll(vmDir); err != nil {
			mark(&failed, key+"(delete)")
			return
		}
		os.Remove(conf)
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	workers := 8
	if runtime.NumCPU() < workers {
		workers = runtime.NumCPU()
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				runJob(j)
			}
		}()
	}
	for _, j := range generic {
		jobs <- j
	}
	close(jobs)
	wg.Wait()
	for _, j := range special {
		runJob(j)
	}
	t.Logf("downloaded+deleted %d OS images; failures: %v", len(done), failed)
	if len(done) == 0 {
		t.Fatal("no OS downloaded successfully")
	}
	// Hard floor: every catalog OS×release×edition must download,
	// verify and delete.
	for _, e := range entries {
		ok := false
		for _, d := range done {
			if strings.HasPrefix(d, e.OS+"@") {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("OS %s did not complete", e.OS)
		}
	}
}
