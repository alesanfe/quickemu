package main

// arch_deps_test.go: ARCH-001 — codifies the hub-and-spoke module
// dependency policy documented in AGENTS.md ("Module boundaries"):
// qelib is a module's only sanctioned internal dependency; cross-product
// Go imports are exceptional and must be listed here explicitly.

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const internalPrefix = "github.com/alesanfe/quickemu/tools/"

// allowedInternalEdges is the complete authorised set of module→module
// dependencies beyond "anything → qelib". Every entry needs an ADR or a
// documented reason; adding one here is a deliberate architecture act.
var allowedInternalEdges = map[string][]string{
	// The sole cross-product Go import in the repo: the CLI drives the
	// guest-agent client library in-process (guest.go/guest_exec.go).
	// quickemu-qga is a leaf library with no internal deps of its own.
	"quickemu-cli": {"quickemu-qga"},
}

var internalRequireRe = regexp.MustCompile(
	`^\s*(?:require\s+)?` + regexp.QuoteMeta(internalPrefix) + `([a-z0-9-]+)`)

// internalDeps returns the set of sibling modules a go.mod requires.
func internalDeps(goMod string) (map[string]bool, error) {
	b, err := os.ReadFile(goMod)
	if err != nil {
		return nil, err
	}
	deps := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if m := internalRequireRe.FindStringSubmatch(line); m != nil {
			deps[m[1]] = true
		}
	}
	return deps, nil
}

// TestModuleDependencyGraph enforces the hub-and-spoke policy: scan
// every tools/*/go.mod, collect internal requires, and fail on any edge
// that is not →qelib or an explicitly allowed exception. Also detects
// dependency cycles among product modules.
func TestModuleDependencyGraph(t *testing.T) {
	toolsDir := filepath.Join(root(), "tools")
	entries, err := os.ReadDir(toolsDir)
	if err != nil {
		t.Fatalf("tools dir: %v", err)
	}
	graph := map[string]map[string]bool{}
	var modules []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		gm := filepath.Join(toolsDir, e.Name(), "go.mod")
		if _, err := os.Stat(gm); err != nil {
			continue
		}
		deps, err := internalDeps(gm)
		if err != nil {
			t.Fatalf("%s: %v", gm, err)
		}
		delete(deps, e.Name()) // a module never "depends" on itself
		graph[e.Name()] = deps
		modules = append(modules, e.Name())
	}
	sort.Strings(modules)

	var violations []string
	for _, mod := range modules {
		for dep := range graph[mod] {
			if dep == "qelib" {
				continue
			}
			allowed := false
			for _, a := range allowedInternalEdges[mod] {
				if a == dep {
					allowed = true
				}
			}
			if !allowed {
				violations = append(violations,
					mod+" → "+dep+" is not an authorised internal edge "+
						"(only →qelib plus documented exceptions)")
			}
		}
	}
	if len(violations) > 0 {
		t.Fatalf("unauthorised module dependencies:\n%s",
			strings.Join(violations, "\n"))
	}

	// Cycle detection over the full internal graph (DFS, iterative).
	const (
		white, gray, black = 0, 1, 2
	)
	color := map[string]int{}
	var stack []string
	var cycles []string
	var visit func(n string) bool
	visit = func(n string) bool {
		color[n] = gray
		stack = append(stack, n)
		for d := range graph[n] {
			switch color[d] {
			case gray:
				// Found a back-edge: report the cycle slice.
				i := 0
				for i < len(stack) && stack[i] != d {
					i++
				}
				cycles = append(cycles, strings.Join(append(stack[i:], d), " → "))
			case white:
				visit(d)
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		return len(cycles) > 0
	}
	for _, m := range modules {
		if color[m] == white {
			visit(m)
		}
	}
	if len(cycles) > 0 {
		t.Fatalf("dependency cycles detected:\n%s",
			strings.Join(cycles, "\n"))
	}
}

// TestModuleGraphArtifact writes the resolved dependency graph as a CI
// artifact so drift is diffable across commits (ARCH-001: "generate
// the graph as an artifact"). Runs under `go test -run GraphArtifact`.
func TestModuleGraphArtifact(t *testing.T) {
	if os.Getenv("QE_WRITE_GRAPH") == "" {
		t.Skip("set QE_WRITE_GRAPH=1 to emit the graph artifact")
	}
	toolsDir := filepath.Join(root(), "tools")
	entries, _ := os.ReadDir(toolsDir)
	var b strings.Builder
	b.WriteString("# quickemu module dependency graph (internal edges)\n")
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		deps, err := internalDeps(filepath.Join(toolsDir, e.Name(), "go.mod"))
		if err != nil || len(deps) == 0 {
			continue
		}
		var ds []string
		for d := range deps {
			if d != e.Name() {
				ds = append(ds, d)
			}
		}
		sort.Strings(ds)
		b.WriteString(e.Name() + " -> " + strings.Join(ds, ", ") + "\n")
	}
	out := filepath.Join(root(), "tools", "module-graph.txt")
	if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s", out)
}
