package main

import (
	"strings"
	"testing"
)

// QE-174/188: secondary disk lifecycle — spec parsing, format
// validation, extra_disks entry splitting, conf key rewrite.

func TestParseCreateSpec(t *testing.T) {
	cases := []struct {
		in         string
		wantErr    bool
		name, size string
		format     string
	}{
		{"data:32G", false, "data", "32G", "qcow2"},
		{"data:32G:raw", false, "data", "32G", "raw"},
		{"data-disk:512M:vmdk", false, "data-disk", "512M", "vmdk"},
		{"data:1T", false, "data", "1T", "qcow2"},
		// errors
		{"data", true, "", "", ""},
		{"data:", true, "", "", ""},
		{"data:32", true, "", "", ""},  // no suffix
		{"data:32X", true, "", "", ""}, // bogus suffix
		{"data:32G:bogus", true, "", "", ""},
		{"a b:32G", true, "", "", ""},  // spaces break extra_disks
		{"a/b:32G", true, "", "", ""},  // must land in the VM dir
		{"../x:32G", true, "", "", ""}, // traversal
		{"-x:32G", true, "", "", ""},   // option-position hazard
		{"data:32G:qcow2:extra", true, "", "", ""},
	}
	for _, c := range cases {
		n, sz, f, err := parseCreateSpec(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseCreateSpec(%q) should fail, got %q %q %q", c.in, n, sz, f)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseCreateSpec(%q) unexpected error: %v", c.in, err)
			continue
		}
		if n != c.name || sz != c.size || f != c.format {
			t.Errorf("parseCreateSpec(%q) = %q %q %q, want %q %q %q", c.in, n, sz, f, c.name, c.size, c.format)
		}
	}
}

func TestSplitExtraDisk(t *testing.T) {
	cases := []struct{ in, path, format string }{
		{"data.qcow2", "data.qcow2", "qcow2"},
		{"data.qcow2:raw", "data.qcow2", "raw"},
		{"data.img:vmdk", "data.img", "vmdk"},
		// Launcher parity for LOCAL entries: the split at the last
		// colon is unconditional — even a bogus tail becomes the
		// format, because that is the file the launcher would open.
		{"data.qcow2:bogus", "data.qcow2", "bogus"},
		{"no-colon-here", "no-colon-here", "qcow2"},
		// Remote URIs: default raw, suffix splits only on known
		// format words — the URI's own colons must survive.
		{"nbd://host:10809/export", "nbd://host:10809/export", "raw"},
		{"nbd://host:10809/export:raw", "nbd://host:10809/export", "raw"},
		{"ssh://host/vm/disk", "ssh://host/vm/disk", "raw"},
	}
	for _, c := range cases {
		p, f := splitExtraDisk(c.in)
		if p != c.path || f != c.format {
			t.Errorf("splitExtraDisk(%q) = %q %q, want %q %q", c.in, p, f, c.path, c.format)
		}
	}
}

func TestParseAttachSpec(t *testing.T) {
	// qcow2 drops the redundant suffix (launcher default).
	e, p, f, err := parseAttachSpec("data.qcow2")
	if err != nil || e != "data.qcow2" || p != "data.qcow2" || f != "qcow2" {
		t.Fatalf("plain: %q %q %q %v", e, p, f, err)
	}
	// non-default format keeps the suffix.
	e, _, _, err = parseAttachSpec("data.img:raw")
	if err != nil || e != "data.img:raw" {
		t.Fatalf("raw: %q %v", e, err)
	}
	// bogus format on a local path is a typo, not a filename.
	if _, _, _, err = parseAttachSpec("data.qcow2:qco2"); err == nil {
		t.Fatal("typo format must error")
	}
	// spaces break the space-separated conf value.
	if _, _, _, err = parseAttachSpec("my disk.qcow2"); err == nil {
		t.Fatal("spaces must error")
	}
	// remote URIs pass through verbatim.
	e, _, _, err = parseAttachSpec("nbd://host:10809/export")
	if err != nil || e != "nbd://host:10809/export" {
		t.Fatalf("remote: %q %v", e, err)
	}
}

func TestRewriteConfKey(t *testing.T) {
	body := "#!quickemu --vm\nguest_os=\"linux\"\nextra_disks=\"a.qcow2\"\n"
	got := rewriteConfKey(body, "extra_disks", "a.qcow2 b.qcow2")
	if !strings.Contains(got, `extra_disks="a.qcow2 b.qcow2"`) {
		t.Fatalf("update: %s", got)
	}
	// absent key appended
	body = "guest_os=\"linux\"\n"
	got = rewriteConfKey(body, "extra_disks", "a.qcow2")
	if !strings.HasSuffix(got, "extra_disks=\"a.qcow2\"\n") {
		t.Fatalf("append: %q", got)
	}
	// trailing comment survives
	body = "extra_disks=\"a.qcow2\" # main data\nguest_os=\"linux\"\n"
	got = rewriteConfKey(body, "extra_disks", "b.qcow2")
	if !strings.Contains(got, `extra_disks="b.qcow2" # main data`) {
		t.Fatalf("trailing comment: %s", got)
	}
	// single-quote style preserved
	body = "extra_disks='a.qcow2'\n"
	got = rewriteConfKey(body, "extra_disks", "b.qcow2")
	if !strings.Contains(got, "extra_disks='b.qcow2'") {
		t.Fatalf("quote style: %s", got)
	}
}
