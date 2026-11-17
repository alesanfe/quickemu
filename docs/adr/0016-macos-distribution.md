# ADR 0016: macOS distribution — .pkg installer + Homebrew + tarball

## Status: accepted

## Context
Quickemu ships macOS as a `quickemu-<ver>-darwin-<arch>.tar.gz` of raw
binaries (`bin/` entrypoints + `libexec/quickemu/` modules +
`share/quickemu/` data + completions). The tarball is not an installer:
it does not place files in a prefix, does not set permissions beyond the
archive, and does not check the runtime dependencies the tools actually
exec (`qemu`, `samba`, `swtpm`, `zsync` — all expected from Homebrew per
`quickemu.1`). Quickgui's `.dmg` needs a clear, documented route to
install this backend on both Intel and Apple Silicon.

Constraints:
- No KVM on macOS — guests run under TCG, so the QEMU dependency is
  mandatory but its accel is not.
- Homebrew prefixes differ by arch: `/usr/local` (Intel) vs
  `/opt/homebrew` (ARM). A `.pkg` payload must not assume either is the
  "right" place for *dependencies* — those come from `brew`.
- The toolset resolves siblings relative to the executable
  (`qelib.FindTool`: `<prefix>/bin/<entry>` → `<prefix>/libexec/quickemu/<name>`),
  so binaries + libexec + share must live under ONE prefix to stay
  self-consistent.
- Signing/notarization requires an Apple Developer ID Installer cert +
  notary credentials; until those secrets exist the .pkg ships unsigned
  and clearly labelled (Gatekeeper will warn — documented, not hidden).

## Decision
Ship **three** macOS channels, in order of recommendation:

1. **`.pkg` installer** (new, `packaging/macos/`): installs the toolset
   to `/usr/local` on **both** arches (a neutral, self-consistent prefix
   — it does not collide with Homebrew's `/opt/homebrew`). `postinstall`
   runs a dependency probe and prints the exact `brew install` command
   for missing deps — it never runs `brew` itself (no silent system
   mutation; Risk-5 mitigation). A `--vol`/`--target` override and a
   relocatable-prefix env are documented for non-default installs.
2. **Homebrew formula** (new tap or core contribution, follow-up):
   `brew install quickemu` for users already in the Homebrew workflow.
   Formula wraps the same staged payload; `depends_on` declares the
   brew-provided deps (`qemu`, `samba`, `swtpm`, `zsync`) so brew
   resolves them — this is the channel where dependency automation is
   idiomatic.
3. **Tarball** (existing): kept for air-gapped/manual installs;
   documented as "not an installer — extract under a prefix".

`quickreport`/`quickemu --doctor` is the canonical dependency check on
all platforms (QEMU-MAC-303) — the .pkg postinstall and the Homebrew
formula both point at it rather than duplicating probe logic.

## Alternatives
- **.pkg that auto-installs Homebrew deps in postinstall** — rejected:
  silently mutating the user's Homebrew/system in an installer script is
  unauditable and fragile (network, sudo, arch detection).
- **Install into `/opt/homebrew` on ARM** — rejected for the .pkg: it
  couples the package to Homebrew's prefix choice and breaks if the user
  has an Intel-prefix Homebrew under Rosetta; `/usr/local` is uniform.
- **Only Homebrew, no .pkg** — rejected: not all users want/ have
  Homebrew, and quickgui's DMG flow needs a GUI-double-clickable backend
  install for the common case.
- **Universal .pkg (both arches in one)** — deferred: doubles size for a
  niche benefit; per-arch .pkg matches the existing tarball matrix.

## Consequences
- (+) GUI users get a double-click install; CLI/Homebrew users get a
  formula; tarball remains for manual cases.
- (+) Dependency detection is explicit and non-invasive.
- (−) Until notarized, Gatekeeper warns on first launch — mitigated by
  documenting `xattr -d com.apple.quarantine` and by signing once the
  Developer ID cert lands (QEMU-MAC-304, parked on secrets).
- (−) Two packaging surfaces (pkg scripts + formula) to keep in sync —
  both consume the same `stage/` layout from `release.yml`, so drift is
  limited to install-path glue.

## Review when
- Apple notarization credentials are provisioned (then sign + staple).
- A core Homebrew formula is accepted (then the tap may be retired).
- quickemu gains a compiled dependency or a non-brew QEMU source.
