package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestListJSONMetadata(t *testing.T) {
	setupCatalog(t)
	out, rc := runCLI(t, "--list-json")
	if rc != 0 {
		t.Fatalf("list-json rc=%d: %s", rc, out)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("empty catalogue")
	}
	for _, row := range rows {
		for _, key := range []string{"Display Name", "OS", "Release", "Option", "Downloader", "PNG", "SVG"} {
			var value string
			if err := json.Unmarshal(row[key], &value); err != nil {
				t.Fatalf("legacy field %s changed type: %v", key, err)
			}
		}
		var metadata struct {
			SchemaVersion       int      `json:"schemaVersion"`
			SystemArchitectures []string `json:"systemArchitectures"`
			Facts               struct {
				Status       string `json:"status"`
				ImageType    string `json:"imageType"`
				DownloadMode string `json:"downloadMode"`
				License      string `json:"license"`
				BootMode     string `json:"bootMode"`
				SupportLevel string `json:"supportLevel"`
				Homepage     string `json:"homepage"`
			} `json:"facts"`
		}
		if err := json.Unmarshal(row["Metadata"], &metadata); err != nil {
			t.Fatal(err)
		}
		if metadata.SchemaVersion != 1 || len(metadata.SystemArchitectures) == 0 {
			t.Fatalf("missing declared architecture metadata: %+v", metadata)
		}
		if metadata.Facts.Status == "" || metadata.Facts.ImageType == "" ||
			metadata.Facts.DownloadMode == "" || metadata.Facts.License == "" ||
			metadata.Facts.BootMode == "" || metadata.Facts.SupportLevel == "" {
			t.Fatalf("catalog facts dropped for %s: %+v", row["OS"], metadata.Facts)
		}
	}
}

func TestListJSONPreservesArtifactEvidence(t *testing.T) {
	setupCatalog(t)
	dir := os.Getenv("QUICKEMU_CATALOG_DIR")
	data := `{"entries":[{"os":"alpine","releases":["3.19"],"editions":["virt"],"arch":["amd64"],"metadata":{"artifacts":[{"release":"3.19","edition":"virt","architecture":"x86-64","requirements":{"minimumRamMiB":512},"tests":[{"quickemuVersion":"5.0","qemuVersion":"10.0","result":"pass","testedAt":"2026-11-18T10:00:00Z"}]}]}}]}`
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	out, rc := runCLI(t, "--list-json")
	if rc != 0 {
		t.Fatalf("list-json rc=%d: %s", rc, out)
	}
	var rows []struct {
		Metadata struct {
			Artifacts []struct {
				Release      string         `json:"release"`
				Requirements map[string]int `json:"requirements"`
			} `json:"artifacts"`
		} `json:"Metadata"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(rows[0].Metadata.Artifacts) != 1 || rows[0].Metadata.Artifacts[0].Requirements["minimumRamMiB"] != 512 {
		t.Fatalf("artifact metadata lost: %s", out)
	}
}
