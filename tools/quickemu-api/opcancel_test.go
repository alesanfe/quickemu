// API surface for uniform cancellation (QE-009): DELETE /v1/ops/<id>
// proxies the quickemu-ops cancel verb; terminal ops conflict; the
// read paths stay unchanged.
package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// cancelOpFixture lays one journal entry in state st under a VM dir and
// points dataDir at the parent — the layout scanOps walks.
func cancelOpFixture(t *testing.T, state string) (opDir, id string) {
	t.Helper()
	dir := t.TempDir()
	old := dataDir
	dataDir = dir
	t.Cleanup(func() { dataDir = old })
	opDir = filepath.Join(dir, "vms", "c1", "ops")
	if err := os.MkdirAll(opDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id = "op-cancel-me"
	rec := `{"operationId":"` + id + `","type":"export","state":"` + state + `","vm":"c1","workerPid":1234,"startedAt":"2024-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(opDir, id+".json"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
	return opDir, id
}

// fakeOpsTool installs a quickemu-ops shell double on PATH that records
// its argv and applies the cancel transition the real verb would.
func fakeOpsTool(t *testing.T) (argvFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script tool doubles are posix-only")
	}
	bin := t.TempDir()
	argvFile = filepath.Join(bin, "argv")
	script := `#!/bin/sh
echo "$@" > "` + argvFile + `"
vmdir=""
id=""
while [ $# -gt 0 ]; do
  case "$1" in
    --vmdir) vmdir="$2"; shift 2;;
    --id) id="$2"; shift 2;;
    *) shift;;
  esac
done
f="$vmdir/ops/$id.json"
[ -f "$f" ] && sed 's/"state":"running"/"state":"cancelRequested"/' "$f" > "$f.tmp" && mv "$f.tmp" "$f"
exit 0
`
	p := filepath.Join(bin, "quickemu-ops")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argvFile
}

// apiMethod: one non-GET against the mux, mirroring apiGet's shape.
func apiMethod(t *testing.T, method, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	newMux().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("%s %s: bad JSON %q", method, path, rec.Body.String())
	}
	return rec.Code, m
}

func apiDelete(t *testing.T, path string) (int, map[string]any) {
	t.Helper()
	return apiMethod(t, "DELETE", path)
}

func TestOpCancelEndpoint(t *testing.T) {
	opDir, id := cancelOpFixture(t, "running")
	argvFile := fakeOpsTool(t)

	code, m := apiDelete(t, "/v1/ops/"+id)
	if code != 200 {
		t.Fatalf("cancel rc=%d %v", code, m)
	}
	got := m["data"].(map[string]any)["state"]
	if got != "cancelRequested" {
		t.Fatalf("state after cancel: %v", got)
	}
	// The proxy must pass the op's own journal dir and id — the
	// ownership proof and SIGTERM live in the real binary.
	b, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("fake tool never ran: %v", err)
	}
	argv := string(b)
	if !strings.Contains(argv, "cancel") || !strings.Contains(argv, "--id "+id) ||
		!strings.Contains(argv, filepath.Dir(opDir)) {
		t.Fatalf("proxied argv: %s", argv)
	}
}

func TestOpCancelTerminalConflict(t *testing.T) {
	_, id := cancelOpFixture(t, "completed")
	argvFile := fakeOpsTool(t)
	code, _ := apiDelete(t, "/v1/ops/"+id)
	if code != 409 {
		t.Fatalf("terminal cancel rc=%d, want 409", code)
	}
	if _, err := os.Stat(argvFile); !os.IsNotExist(err) {
		t.Fatal("terminal op must not invoke the cancel verb at all")
	}
}

func TestOpCancelMethodNotAllowed(t *testing.T) {
	_, id := cancelOpFixture(t, "running")
	code, _ := apiMethod(t, "PUT", "/v1/ops/"+id)
	if code != 405 {
		t.Fatalf("PUT rc=%d, want 405", code)
	}
}
