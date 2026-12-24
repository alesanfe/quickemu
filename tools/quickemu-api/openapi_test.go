// openapi_test.go: QE-025 drift guard — the embedded OpenAPI document
// must agree with the live mux in both directions, and the mutation
// vocabulary must match the safeCmds whitelist exactly.
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

type openAPISpec struct {
	OpenAPI string                                `json:"openapi"`
	Paths   map[string]map[string]json.RawMessage `json:"paths"`
}

func loadSpec(t *testing.T) openAPISpec {
	t.Helper()
	var spec openAPISpec
	if err := json.Unmarshal(openapiSpec, &spec); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	return spec
}

func TestOpenAPISpecIsV3(t *testing.T) {
	spec := loadSpec(t)
	if !strings.HasPrefix(spec.OpenAPI, "3.") {
		t.Fatalf("openapi version = %q", spec.OpenAPI)
	}
}

// Forward direction: every path+method the spec declares must route in
// the real mux — a documented endpoint that 404s is a broken promise.
func TestOpenAPISpecPathsRoute(t *testing.T) {
	useDataDir(t)
	spec := loadSpec(t)
	mux := newMux()
	for path, methods := range spec.Paths {
		probe := path
		probe = strings.ReplaceAll(probe, "{name}", "probevm")
		probe = strings.ReplaceAll(probe, "{id}", "probe-id")
		for method := range methods {
			if method == "parameters" {
				continue
			}
			body := strings.NewReader(`{"vm":"probevm","cmd":"start","operation":"start","vms":["probevm"]}`)
			req := httptest.NewRequest(strings.ToUpper(method), probe, body)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code == 404 && method != "delete" && !strings.Contains(path, "{id}") {
				t.Errorf("%s %s documented but routes to 404", strings.ToUpper(method), path)
			}
			if rec.Code == 405 {
				t.Errorf("%s %s documented but method not allowed", strings.ToUpper(method), path)
			}
		}
	}
}

// Reverse direction: the consumer-facing capabilities document must not
// advertise an endpoint the spec omits — that list is what clients
// negotiate on, so it is the authoritative route inventory.
func TestCapabilitiesEndpointsCoveredBySpec(t *testing.T) {
	spec := loadSpec(t)
	rec := httptest.NewRecorder()
	handleCapabilities(rec, httptest.NewRequest("GET", "/v1/capabilities", nil))
	var resp struct {
		Data struct {
			Endpoints []string `json:"endpoints"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for _, ep := range resp.Data.Endpoints {
		if _, ok := spec.Paths[ep]; !ok {
			t.Errorf("capabilities advertises %s but the OpenAPI spec omits it", ep)
		}
	}
}

// The mutation vocabulary in the spec must match the safeCmds whitelist
// exactly — both directions, so tightening or widening one without the
// other fails the build.
func TestMutationEnumMatchesSafeCmds(t *testing.T) {
	spec := loadSpec(t)
	extractEnum := func(path, method string) []string {
		var op struct {
			RequestBody struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]struct {
							Enum []string `json:"enum"`
						} `json:"properties"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		}
		if err := json.Unmarshal(spec.Paths[path][method], &op); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		key := "cmd"
		if path == "/v1/batch" {
			key = "operation"
		}
		for _, media := range op.RequestBody.Content {
			return media.Schema.Properties[key].Enum
		}
		return nil
	}
	want := make([]string, 0, len(safeCmds))
	for c := range safeCmds {
		want = append(want, c)
	}
	sort.Strings(want)
	for _, tc := range [][2]string{
		{"/v1/vm-cmd/{name}", "post"},
		{"/v1/batch", "post"},
	} {
		got := extractEnum(tc[0], tc[1])
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s enum = %v, safeCmds = %v", tc[0], got, want)
		}
	}
}

// The discovery endpoint serves the committed bytes verbatim — consumers
// pin or diff the served document against the repo copy.
func TestOpenAPIEndpointServesEmbeddedSpec(t *testing.T) {
	mux := newMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.String() != string(openapiSpec) {
		t.Fatalf("served spec diverges from embedded bytes (%d vs %d bytes)",
			rec.Body.Len(), len(openapiSpec))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type = %q", ct)
	}
}

// Regression guard against hand-edited JSON syntax rot: the document
// must stay valid for real OpenAPI tooling, which means every $ref
// target inside it must resolve.
func TestOpenAPIRefsResolve(t *testing.T) {
	var raw map[string]any
	if err := json.Unmarshal(openapiSpec, &raw); err != nil {
		t.Fatal(err)
	}
	var walk func(node any, path string)
	walk = func(node any, path string) {
		switch v := node.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") {
					t.Errorf("%s: external ref %q not allowed — the document is self-contained", path, ref)
					return
				}
				cur := any(raw)
				for _, seg := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					m, ok := cur.(map[string]any)
					if !ok {
						t.Errorf("%s: ref %q crosses a non-object at %q", path, ref, seg)
						return
					}
					cur, ok = m[seg]
					if !ok {
						t.Errorf("%s: ref %q does not resolve (missing %q)", path, ref, seg)
						return
					}
				}
			}
			for k, sub := range v {
				walk(sub, path+"/"+k)
			}
		case []any:
			for i, sub := range v {
				walk(sub, path+"[]"+string(rune('0'+i)))
			}
		}
	}
	walk(raw, "")
}
