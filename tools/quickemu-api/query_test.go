// query_test.go: QE-018/019 pagination and VM filtering contract.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func useDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := dataDir
	dataDir = dir
	t.Cleanup(func() { dataDir = old })
	return dir
}

func writeQueryRegistry(t *testing.T, root string) {
	t.Helper()
	poolOne := filepath.Join(root, "pool-one")
	poolTwo := filepath.Join(root, "pool-two")
	rows := map[string]any{}
	for _, spec := range []struct {
		name, pool, osName, state string
	}{
		{"alpha", poolOne, "linux", "running"},
		{"beta", poolTwo, "windows", "stopped"},
		{"gamma", poolOne, "linux", "paused"},
	} {
		vmDir := filepath.Join(spec.pool, spec.name)
		if err := os.MkdirAll(vmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.pool, spec.name+".conf"),
			[]byte("guest_os="+spec.osName+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rows[spec.name] = map[string]any{
			"vm": spec.name, "dir": vmDir, "state": spec.state,
		}
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vms.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func vmNames(data map[string]any) []string {
	rows := data["vms"].([]any)
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.(map[string]any)["name"].(string))
	}
	return out
}

func TestVMsLegacyShapeWithoutQuery(t *testing.T) {
	dir := useDataDir(t)
	writeQueryRegistry(t, dir)

	code, m := apiGet(t, "/v1/vms")
	if code != 200 {
		t.Fatalf("vms: %d", code)
	}
	data := m["data"].(map[string]any)
	if data["alpha"] == nil || data["vms"] != nil {
		t.Fatalf("query-less response must remain the registry map: %v", data)
	}
}

func TestVMsFilters(t *testing.T) {
	dir := useDataDir(t)
	writeQueryRegistry(t, dir)

	cases := []struct {
		query string
		want  []string
	}{
		{"?state=running", []string{"alpha"}},
		{"?os=linux", []string{"alpha", "gamma"}},
		{"?guest_os=windows", []string{"beta"}},
		{"?location=pool-one", []string{"alpha", "gamma"}},
		{"?os=linux&state=paused&location=pool-one", []string{"gamma"}},
		{"?state=running,paused", []string{"alpha", "gamma"}},
	}
	for _, tc := range cases {
		code, m := apiGet(t, "/v1/vms"+tc.query)
		if code != 200 {
			t.Fatalf("%s: %d %v", tc.query, code, m)
		}
		got := vmNames(m["data"].(map[string]any))
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %v want %v", tc.query, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s: got %v want %v", tc.query, got, tc.want)
			}
		}
	}
}

func TestVMsQueryIncludesDiskOnlyInventory(t *testing.T) {
	dir := useDataDir(t)
	writeQueryRegistry(t, dir)
	vmDir := filepath.Join(dir, "vms", "delta")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "delta.conf"),
		[]byte("guest_os=freebsd\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, m := apiGet(t, "/v1/vms?os=freebsd")
	if code != 200 {
		t.Fatalf("disk-only filter: %d %v", code, m)
	}
	data := m["data"].(map[string]any)
	if got := vmNames(data); len(got) != 1 || got[0] != "delta" {
		t.Fatalf("disk-only rows: %v", got)
	}
	row := data["vms"].([]any)[0].(map[string]any)
	if row["state"] != "stopped" || row["location"] != vmDir {
		t.Fatalf("disk-only row metadata: %v", row)
	}
}

func TestGuestOSForVMAcceptsConfWhitespace(t *testing.T) {
	dir := useDataDir(t)
	vmDir := filepath.Join(dir, "vms", "spaced")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "spaced.conf"),
		[]byte("guest_os = \"linux\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := guestOSForVM(vmDir, "spaced"); got != "linux" {
		t.Fatalf("spaced guest_os assignment: got %q", got)
	}
}

func TestVMsQueryPreservesSameNameInstancesAcrossLocations(t *testing.T) {
	dir := useDataDir(t)
	poolOne := filepath.Join(dir, "pool-one")
	poolTwo := filepath.Join(dir, "pool-two")
	rows := map[string]any{}
	for _, spec := range []struct {
		key, pool, osName string
	}{
		{"z-inst", poolOne, "linux"},
		{"a-inst", poolTwo, "windows"},
	} {
		vmDir := filepath.Join(spec.pool, "dup")
		if err := os.MkdirAll(vmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(spec.pool, "dup.conf"),
			[]byte("guest_os="+spec.osName+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rows[spec.key] = map[string]any{"vm": "dup", "dir": vmDir, "state": "stopped"}
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vms.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	code, m := apiGet(t, "/v1/vms?location=pool-two")
	if code != 200 {
		t.Fatalf("duplicate location filter: %d %v", code, m)
	}
	data := m["data"].(map[string]any)
	vms := data["vms"].([]any)
	if len(vms) != 1 {
		t.Fatalf("same-name instances collapsed across locations: %v", vms)
	}
	row := vms[0].(map[string]any)
	if row["key"] != "a-inst" || row["guest_os"] != "windows" || row["location"] != filepath.Join(poolTwo, "dup") {
		t.Fatalf("wrong duplicate instance row: %v", row)
	}

	_, m = apiGet(t, "/v1/vms?state=stopped")
	vms = m["data"].(map[string]any)["vms"].([]any)
	if len(vms) != 2 {
		t.Fatalf("same-name instances must both remain inventory rows, got %d", len(vms))
	}
	first := vms[0].(map[string]any)
	second := vms[1].(map[string]any)
	if first["location"] != filepath.Join(poolOne, "dup") || second["location"] != filepath.Join(poolTwo, "dup") {
		t.Fatalf("duplicate rows must order by stable location before ephemeral key: %v", vms)
	}
}

func TestOpsDirsPreserveSameNameLocations(t *testing.T) {
	dir := useDataDir(t)
	poolOne := filepath.Join(dir, "pool-one", "dup")
	poolTwo := filepath.Join(dir, "pool-two", "dup")
	rows := map[string]any{
		"inst-one": map[string]any{"vm": "dup", "dir": poolOne, "state": "stopped"},
		"inst-two": map[string]any{"vm": "dup", "dir": poolTwo, "state": "stopped"},
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vms.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	got := opsDirs()
	if got[poolOne] != "dup" || got[poolTwo] != "dup" || len(got) != 2 {
		t.Fatalf("same-name operation journals collapsed: %v", got)
	}
}

func TestAllOpsDuplicateIDsHaveStablePaginationOrder(t *testing.T) {
	dir := useDataDir(t)
	rows := map[string]any{}
	for _, name := range []string{"opa", "opb"} {
		vmDir := filepath.Join(dir, "vms", name)
		if err := os.MkdirAll(filepath.Join(vmDir, "ops"), 0o755); err != nil {
			t.Fatal(err)
		}
		rec := `{"operationId":"op-dupe","type":"start","state":"succeeded","vm":"` + name + `","startedAt":"2024-01-01T00:00:00Z"}`
		if err := os.WriteFile(filepath.Join(vmDir, "ops", "op-dupe.json"), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
		rows[name] = map[string]any{"vm": name, "dir": vmDir, "state": "stopped"}
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vms.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var first string
	for i := 0; i < 20; i++ {
		got := allOps()
		if len(got) != 2 {
			t.Fatalf("ops fixture count: %d", len(got))
		}
		key := got[0].File + "|" + got[1].File
		if first == "" {
			first = key
		} else if key != first {
			t.Fatalf("duplicate journal ordering changed between scans: %q then %q", first, key)
		}
	}
}

func TestVMsPagination(t *testing.T) {
	dir := useDataDir(t)
	writeQueryRegistry(t, dir)

	code, m := apiGet(t, "/v1/vms?limit=1&offset=1")
	if code != 200 {
		t.Fatalf("page: %d %v", code, m)
	}
	data := m["data"].(map[string]any)
	if got := vmNames(data); len(got) != 1 || got[0] != "beta" {
		t.Fatalf("page rows: %v", got)
	}
	p := data["pagination"].(map[string]any)
	if p["total"].(float64) != 3 || p["returned"].(float64) != 1 ||
		p["offset"].(float64) != 1 || p["limit"].(float64) != 1 || p["hasMore"] != true {
		t.Fatalf("pagination metadata: %v", p)
	}

	_, m = apiGet(t, "/v1/vms?os=linux&limit=1")
	p = m["data"].(map[string]any)["pagination"].(map[string]any)
	if p["total"].(float64) != 2 {
		t.Fatalf("filtered total must be pre-window count: %v", p)
	}

	for _, q := range []string{"?limit=0", "?limit=1001", "?limit=abc", "?limit=", "?offset=-1", "?offset="} {
		code, m := apiGet(t, "/v1/vms"+q)
		if code != 400 || m["ok"] != false ||
			m["error"].(map[string]any)["code"] != "INVALID_ARGUMENT" ||
			m["errors"].([]any)[0].(map[string]any)["code"] != "INVALID_ARGUMENT" {
			t.Fatalf("%s: expected canonical INVALID_ARGUMENT 400, got %d %v", q, code, m)
		}
		if m["error"].(map[string]any)["message"] == "" {
			t.Fatalf("%s: validation error must explain the accepted range: %v", q, m)
		}
	}
}

func TestOpsPagination(t *testing.T) {
	dir := useDataDir(t)
	opDir := filepath.Join(dir, "vms", "pager", "ops")
	if err := os.MkdirAll(opDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"op-1", "op-2", "op-3"} {
		rec := `{"operationId":"` + id + `","type":"start","state":"succeeded","vm":"pager",` +
			`"startedAt":"2024-01-0` + string(rune('1'+i)) + `T00:00:00Z"}`
		if err := os.WriteFile(filepath.Join(opDir, id+".json"), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	code, m := apiGet(t, "/v1/ops?limit=2")
	if code != 200 {
		t.Fatalf("ops page: %d %v", code, m)
	}
	data := m["data"].(map[string]any)
	if len(data["operations"].([]any)) != 2 {
		t.Fatalf("ops page rows: %v", data)
	}
	p := data["pagination"].(map[string]any)
	if p["total"].(float64) != 3 || p["returned"].(float64) != 2 || p["hasMore"] != true {
		t.Fatalf("ops pagination: %v", p)
	}

	_, m = apiGet(t, "/v1/ops?offset=2&limit=2")
	ops := m["data"].(map[string]any)["operations"].([]any)
	if len(ops) != 1 || ops[0].(map[string]any)["operationId"] != "op-3" {
		t.Fatalf("ops second page: %v", ops)
	}
	if code, _ := apiGet(t, "/v1/ops?offset=nope"); code != 400 {
		t.Fatalf("bad ops offset must 400, got %d", code)
	}
}

func TestVMOpsPagination(t *testing.T) {
	dir := useDataDir(t)
	opDir := filepath.Join(dir, "vms", "one", "ops")
	if err := os.MkdirAll(opDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"op-1", "op-2"} {
		if err := os.WriteFile(filepath.Join(opDir, id+".json"),
			[]byte(`{"operationId":"`+id+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	code, m := apiGet(t, "/v1/vm/one/ops?limit=1&offset=1")
	if code != 200 {
		t.Fatalf("vm ops page: %d %v", code, m)
	}
	data := m["data"].(map[string]any)
	ops := data["operations"].([]any)
	if len(ops) != 1 || ops[0].(map[string]any)["operationId"] != "op-2" {
		t.Fatalf("vm ops page rows: %v", ops)
	}
	if data["pagination"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("vm ops pagination: %v", data["pagination"])
	}
	if code, _ := apiGet(t, "/v1/vm/one/ops?limit=0"); code != 400 {
		t.Fatalf("bad vm ops limit must 400, got %d", code)
	}
}
