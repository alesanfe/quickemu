//go:build linux

package main

// QE-013..017: query verbs honor --format json / OUTPUT_FORMAT with
// v1 envelopes — the last non-JSON query surface in the tool family.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeFakeNet(t *testing.T, name string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("XDG_DATA_HOME"), "quickemu", "nets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// listNets/readState garbage-collect states whose holder pid is dead —
	// pin the fixture to this very process, which outlives the assertion.
	pid := os.Getpid()
	body := `{"name":"` + name + `","pid":` + strconv.Itoa(pid) + `,"subnet":"10.99.0.0/24","gateway":"10.99.0.1","bridge":"qebr00","createdAt":"2026-01-01","dhcp":true}`
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	w.Close()
	os.Stdout = old
	return <-done
}

func TestLsFormatJsonEmitsEnvelope(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmp)
	writeFakeNet(t, "tnet")

	var rc int
	out := captureStdout(t, func() {
		rc = run([]string{"quickemu-net", "ls", "--format", "json"})
	})
	if rc != 0 {
		t.Fatalf("rc = %d", rc)
	}
	var env struct {
		Command string `json:"command"`
		OK      bool   `json:"success"`
		Data    struct {
			Networks []struct {
				Name   string `json:"name"`
				Subnet string `json:"subnet"`
				DHCP   bool   `json:"dhcp"`
			} `json:"networks"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
		t.Fatalf("not a json envelope: %v\nout: %s", err, out)
	}
	if env.Command != "net.list" || !env.OK {
		t.Fatalf("envelope = %+v", env)
	}
	if len(env.Data.Networks) != 1 || env.Data.Networks[0].Name != "tnet" ||
		env.Data.Networks[0].Subnet != "10.99.0.0/24" || !env.Data.Networks[0].DHCP {
		t.Fatalf("networks = %+v", env.Data.Networks)
	}
}

func TestLsFormatJsonViaEnv(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmp)
	t.Setenv("OUTPUT_FORMAT", "json")

	out := captureStdout(t, func() {
		if rc := run([]string{"quickemu-net", "ls"}); rc != 0 {
			t.Errorf("rc = %d", rc)
		}
	})
	if !strings.Contains(out, `"command":"net.list"`) {
		t.Fatalf("OUTPUT_FORMAT=json not honored: %s", out)
	}
}

func TestLsHumanUnchanged(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmp)
	writeFakeNet(t, "tnet")

	out := captureStdout(t, func() {
		if rc := run([]string{"quickemu-net", "ls"}); rc != 0 {
			t.Errorf("rc = %d", rc)
		}
	})
	if !strings.HasPrefix(out, "tnet: 10.99.0.0/24 bridge=qebr00 dhcp=true agent=") {
		t.Fatalf("human output changed: %q", out)
	}
}
