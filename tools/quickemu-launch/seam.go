package main

import "os/exec"

// Command construction seam (ADR-0009): tests substitute stubs to
// observe or fake subprocesses without forking. Restore the original
// via t.Cleanup; never use t.Parallel while a stub is installed.
var execCommand = exec.Command

// execCommandContext is the context-aware sibling of execCommand —
// callers that bound a subprocess with a deadline route through it so
// tests can stub the same way (e.g. taskset in CPU pinning).
var execCommandContext = exec.CommandContext
