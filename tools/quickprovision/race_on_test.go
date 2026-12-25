//go:build race

package main

// raceEnabled gates heavyweight real-subprocess e2e tests out of -race
// runs: their wall clock is dominated by qemu/docker/sshd child
// processes, so the detector doubles suite time while checking none of
// the Go orchestration paths the lighter tests already race-cover.
const raceEnabled = true
