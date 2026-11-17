# Windows port — incompatibility inventory (QEMU-WIN-1101)

Companion to quickgui `docs/adr/0002-windows-support.md`. This is the
engineering inventory of what a Windows port of **quickemu** would have
to overcome — produced by auditing the Go tree, not by assuming.

## Verdict up front

quickemu is **deeply POSIX-coupled**. It is not a matter of swapping a
few `os/exec` calls — the serial-console provisioning engine, the guest
agent, and the process/identity model all assume a Unix host. A Windows
port is a multi-month project, not a packaging exercise. See the ADR
for why we are *not* doing it now.

## Hard blockers (must be solved for any Windows build)

| Area | Evidence | Why it blocks |
|---|---|---|
| **PTY / terminal** | `pty` referenced ~525×; `quickemu-qga/exec.go`, `provider_serial_*.go` allocate pseudo-terminals for guest serial | Windows has no POSIX pty; `github.com/creack/pty` is Unix-only. ConPTY (`go-pty`/`conpty`) is a different API and does not map 1:1. |
| **`/dev`, `/proc`, `/sys`** | ~412 `/dev/`, ~81 `/proc/`, ~46 `/sys/` refs across `quickemu-qga`, `quickemu-api`, `quickprovision`, `quickemu-cli` | Device nodes, process inspection (`/proc/<pid>`), sysfs — none exist on Windows. KVM-equivalent is WHPX (different device model). |
| **Signals / process groups** | `signal.` ~11×, `syscall.` ~73×, `unix.` ~28× | `SIGTERM`/`SIGHUP`/process-group kill semantics have no Windows equivalent; `os.FindProcess`+`Kill` behaves differently. |
| **Serial provisioning** | `quickprovision/provider_serial_*.go` (alpine, fbsd, netsets, tklclone, macos_golden…) drive installs over a serial TTY with watchdogs, answerfiles, RPM fallback | This is the flagship automation feature and is the *most* Unix-bound code in the repo — it assumes a controllable serial TTY + shell tools inside the flow. |
| **Guest agent exec** | `quickemu-qga` runs commands inside the guest over QGA, using host pty for I/O | Same pty problem, plus QGA guest-exec channel semantics differ. |

## External tool dependencies (must exist on PATH)

`exec.Command`/`LookPath` for: `qemu-system-*`, `qemu-img`, `swtpm`,
`zsync`, `xorriso`, `socat`, `ssh`, `scp`, `qemu-bridge-helper`,
`python3`, `sleep`, `true`, `false`, `sh`, `bash`, `echo`.

On Windows the only plausible sources are Cygwin/MSYS2 or WSL — i.e. you
end up needing a POSIX layer anyway, which defeats a "native" port.

## What is *already* portable

- ~15 files carry Windows build awareness (`statfs_windows.go`,
  `*_windows.go`, GOOS checks) — mostly statfs/path helpers, not the
  core.
- The Go code compiles for `windows/amd64` in principle (pure-Go
  modules), but the Unix-tagged files (`_unix.go`, `!windows`) cover the
  hard parts.

## Realistic paths (ranked)

1. **WSL2 backend** — keep quickemu Linux-only; a Windows *frontend*
   shells into WSL2. Lowest effort, reuses everything. (See quickgui
   ADR-0002.)
2. **Native Windows quickemu** — requires a pty abstraction (ConPTY),
   replacing `/proc`/`/sys`/`/dev` probes with Windows equivalents
   (WMI/PowerShell/`Get-Process`), a WHPX accel path, and reworking or
   gating the serial-provisioning engine. Largest effort; only worth it
   if a Windows-native hypervisor story is a product goal.
3. **Do nothing** — current decision. Windows users can run quickemu
   under WSL2 today with zero code changes.

## Reactivation condition

Resume QEMU-WIN-1102/1103 (platform abstraction layer, QEMU-for-Windows
evaluation) **only if** a concrete Windows-native requirement appears —
e.g. a customer that cannot use WSL2. Until then the inventory above is
the standing reference for why the port is deferred.
