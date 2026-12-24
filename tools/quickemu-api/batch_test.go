// batch_test.go — POST /v1/batch endpoint: write-auth rules, request
// validation and the continue-on-error aggregate contract (QE-020).
package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---------- /v1/batch (QE-020) ----------

func TestBatchEndpoint(t *testing.T) {
	isolateTools(t)
	withDataDir(t)
	oldTok := tokens
	tokens = nil
	t.Cleanup(func() { tokens = oldTok })

	post := func(body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/batch", strings.NewReader(body))
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		var m map[string]any
		json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}

	// Tokenless writes are disabled before any per-VM work.
	if c, _ := post(`{"operation":"start","vms":["a"]}`); c != 403 {
		t.Fatalf("tokenless batch = %d, want 403", c)
	}
	// Validation: unknown op, empty vms, traversal names.
	for _, body := range []string{
		`{"operation":"nuclear","vms":["a"]}`,
		`{"operation":"start","vms":[]}`,
		`{"operation":"start","vms":["../x"]}`,
	} {
		if c, _ := post(body); c != 400 {
			t.Fatalf("%s = %d, want 400", body, c)
		}
	}
	// GET is not the batch verb.
	req := httptest.NewRequest("GET", "/v1/batch", nil)
	rec := httptest.NewRecorder()
	newMux().ServeHTTP(rec, req)
	if rec.Code != 405 {
		t.Fatalf("GET batch = %d, want 405", rec.Code)
	}

	// Authed: every VM reports its own row — isolated tools mean the
	// backend fails fast, and the aggregate still enumerates all of
	// them (continue-on-error is the contract).
	tokens = []string{"t"}
	req = httptest.NewRequest("POST", "/v1/batch", strings.NewReader(`{"operation":"start","vms":["a","b","c"]}`))
	req.Header.Set("Authorization", "Bearer t")
	rec = httptest.NewRecorder()
	newMux().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("authed batch = %d", rec.Code)
	}
	var m map[string]any
	json.Unmarshal(rec.Body.Bytes(), &m)
	data, _ := m["data"].(map[string]any)
	if data["total"].(float64) != 3 || data["failed"].(float64) != 3 {
		t.Fatalf("counts = %v", data)
	}
	rows, _ := data["results"].([]any)
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	for i, want := range []string{"a", "b", "c"} {
		r, _ := rows[i].(map[string]any)
		if r["vm"] != want || r["error"] == nil || r["error"] == "" {
			t.Fatalf("row %d = %v", i, r)
		}
	}
}
