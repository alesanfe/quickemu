# AGENTS.md

Quickemu is a Go wrapper around QEMU that automates VM creation for ~2500 operating-system editions across ~370 OS families (Linux, macOS, Windows, BSDs). Two main tools: `quickget` downloads ISOs and creates configs; `quickemu` launches VMs with optimised hardware detection.

## Project structure

```
bin/quickemu      # VM launcher entrypoint → tools/quickemu-cli
bin/quickget      # OS downloader entrypoint → tools/quickget-cli
bin/quickgetc     # Data-driven downloader → tools/quickgetc
bin/quickreport   # Diagnostics entrypoint → tools/quickreport
                  # (bin/ entries ARE the Go binaries; siblings resolve
                  # via qelib.FindTool: libexec/ and dev-tree tools/*/)
tools/            # Go modules — one dir per tool (naming and
                  # dependency rules in "Module boundaries" below)
  qelib           #   shared helpers: v1 envelope, NormArgs, Alive,
                  #   FindTool/Tool sibling resolution
  quickemu-cli    #   unified CLI: lifecycle, flags, JSON envelopes
  quickemu-launch #   QEMU arg builder + spawn/reaper (the old vm_boot)
  quickemu-vm     #   VM ops: delete/export/clone/snapshots/create-disk
  quickemu-ops    #   op journal: new/set/done/fail/status/watch/cancel
  quickemu-qmp    #   QMP/HMP client, allowlist, socket defenses
  quickemu-qga    #   QEMU Guest Agent client (library, used by cli)
  quickemu-ports  #   port registry: reserve/release/list/check/find
  quickemu-proc   #   process identity + comm checks
  quickemu-env    #   multi-VM orchestration: env.toml [[vm]] specs,
                  #   depends_on DAG, [[net]]/[[share]]/[[healthcheck]]
  quickemu-net    #   unprivileged managed networks ("qenet": netns
                  #   bridge, taps via SCM_RIGHTS, dnsmasq DHCP)
  quickemu-plugin-market# conf-template marketplace client
  quickemu-archive#   export/import with tar-slip validation
  quickemu-toml   #   .conf ⇄ TOML parse/emit
  quickemu-api    #   v1 HTTP/unix-socket API daemon
  quickget-catalog#   catalog data + URL resolution + scrapers
  quickget-cli    #   quickget CLI dispatch (list/check/get/config)
  quickget-vm     #   image fetch/verify + conf generation + mkiso
  quickgetc       #   data-driven downloader (quickgetc entrypoint)
  quickprovision  #   unattended provisioning pipeline
                  #   (resolve→acquire→…→verify→seal, resumable)
  quickreport     #   host diagnostics (the quickreport entrypoint)
go.work           # Workspace joining all modules
vendor/           # `go work vendor` output — offline reproducible builds
schemas/v1/       # Versioned JSON CLI contract (--format json)
catalog/          # OS catalogue data — catalog/data/catalog.json feeds
                  # tools/quickget-catalog; releases/editions left empty
                  # for dynamic OSes are resolved live via the
                  # scrape.go orchestrator + scrape_*.go resolvers
tools/qespec/     # Go spec suite (contract, functional, e2e, security)
tools/dev/        # qedev task runner (build/check/specs/metrics/probe/sbom/bench)
completions/      # Shell completion data (bash/fish/zsh)
flake.nix         # Nix flake for packaging
packaging/nix/package.nix  # Nix package definition
packaging/debian/          # Debian packaging (install, rules, control)
devshell.nix      # Development environment
```

### Module boundaries

One `go.mod` per `tools/<name>` is deliberate (ADR-0003): it keeps
dependency graphs and per-binary SBOMs clean. Naming follows the
product prefix — `quickemu-*` for VM-runtime components,
`quickget-*`/`quickgetc` for download/catalog components — plus
standalone products (`quickprovision`, `quickreport`) and repo
infrastructure (`qelib` shared library, `qespec` spec suite,
`dev` task runner).

Dependency rule: `qelib` is a module's only sanctioned internal
dependency. Cross-product Go imports are exceptional — the sole one
today is `quickemu-cli → quickemu-qga` (a leaf library with no
internal deps of its own). Tools compose at runtime through
sibling binaries resolved via `qelib.FindTool`, not through imports;
prefer that pattern over adding a module dependency. Put code in
`qelib` only when it is genuinely cross-cutting (v1 envelope, tool
discovery, process helpers); give a cohesive domain its own module
when it ships a binary or carries its own dependency set.

## Development environment

```shell
nix develop                    # Enter devshell with all dependencies
direnv reload                  # Update .direnv/bin/* for testing
go run ./tools/dev build       # Build all Go tool binaries (entries → bin/)
```

The devshell exports `QE_FIRMWARE_DIR` so the Go launcher finds
nix-store OVMF/AAVMF firmware without patching sources.

## Build and test commands

- Build Go tools: `go run ./tools/dev build` (required before bin/ entries exist)
- Full Go gate (vet+test+race+coverage+build, all modules): `go run ./tools/dev check`
- Toolchain note: on hosts without the nix devshell, prepend the host's
  Go `bin/` directory to PATH before `go run`/`go build`/`go test`
  (on the current WSL host it is `/usr/local/go/bin`; verify with
  `command -v go` and `go version`).
- Run the spec suite: `go run ./tools/dev specs` (or `go test ./tools/qespec`) — contract, functional, security, resilience and e2e tests in Go; needs `qemu-img`/`qemu-system-*` for full coverage, tests self-skip otherwise.
- TOML hostile-corpus: `go test ./tools/quickemu-toml`
- Test quickget URLs: `./bin/quickget --check <os> [release] [edition]`
- Test ARM64 downloads: `./bin/quickget --arch arm64 --check <os> [release] [edition]`
- Test all architectures: `./bin/quickget --check-all-arch <os> [release] [edition]`
- List all supported OSes: `./bin/quickget --list`
- Run VM: `./bin/quickemu --vm <name>.conf`
- Test files live beside the package they exercise (`tools/<mod>/*_test.go`)
  and are named `<domain>_<aspect>_test.go` after the behaviour under test —
  never by campaign/sweep order. Numbered series (`net2`, `act3`, `ops2`,
  `snap04`), coverage-push names (`lastmile`, `misc_cov`, `*_uncovered`)
  and opaque ticket-only names are retired; spec tickets keep their id
  as `qe<NNN>_<topic>_test.go` (see `tools/qespec/`). Campaign ids
  (EPIC-*, QE-*) stay in the file-header comment for traceability —
  the filename always describes the behaviour under test.
  Helper-only
  `_test.go` files (fixtures, harnesses) are named after what they provide.

## Code style

Go (gofmt, `go vet` clean). All product code, the spec suite and the
dev tooling are Go; `completions/` holds shell-syntax completion data.

**General conventions:**

- UTF-8, LF line endings, final newline
- Trim trailing whitespace (except Markdown)
- Go tools emit the v1 JSON envelope (`schemas/v1/`) for `--format json`
- User-facing errors go to **stdout** (historical contract); only
  integrity/trust warnings go to stderr
- `catalog/data/catalog.json` is ~700KB of bulk generated data —
  never dump it whole into tool output; query it with `jq` or ranged
  reads (`sed -n`), and diff it with `--stat`/`-U0` (it carries
  `-diff` in .gitattributes, so `git diff` already stays quiet)

## Adding a new OS to quickget

Follow the [guide in the wiki](https://github.com/quickemu-project/quickemu/wiki/06-Advanced-quickget-features#adding-a-new-os-to-quickget). Each OS requires:

1. An entry in `catalog/data/catalog.json` (releases, editions, arch,
   url/hash templates) — or `"scrape": true` plus a `case` in the
   matching mechanism file under `tools/quickget-catalog/scrape_*.go`
   (github/sourceforge/mirror-index/json-api/ubuntu/html; scrape.go
   only orchestrates) for dynamic resolution
2. An `os_info` row (tools/quickget-catalog/info.go data)
3. Guest-OS quirks in `tools/quickget-vm` (guestFor/osTweaks) if it
   needs non-default hardware or post-download fixups

### Catalog contract checklist

Every entry must satisfy the enforced contract (CI fails otherwise):

- `metadata.artifacts`: at least one tagged row covering **every**
  declared edition (exact row or `edition: ""` wildcard).
  Tags come from the closed vocabulary — the 37 ids in
  `knownArtifactTags` (tools/quickget-catalog/url.go), mirrored by
  the `tags` enum in catalog/schema/catalog-entry.schema.json. Add a
  new tag in BOTH places in the same commit.
- Availability is data, not convention: `arch` declares supported
  arches globally; `release_arches`/`edition_arches` override it per
  release/edition; `release_editions` restricts which editions exist
  per release. quickget-cli rejects invalid `release × edition ×
  arch` combos **before any network access**, and
  `archSupportedFor` re-gates inside quickget-catalog so direct
  resolver calls cannot bypass it.
- Arch spellings that differ from `amd64`/`arm64`/`x86_64`/`aarch64`
  are declared in `archProfiles` (url.go) — resolvers call
  `SpellArch(profile, arch)`; templates consume the same data
  through the `%TOKEN%` aliases in `archSpellings`. Never spell an
  arch ad hoc inside a resolver.
- Availability/integrity is typed, not inferred: `VariantStatus`
  gates release × edition × arch with an actionable reason;
  `ArtifactVariant` carries the resolved URL + `Integrity`
  (kind digest|none + source). `quickget-catalog variants <os>`
  emits the full matrix JSON (incl. closed-vocab tags) — this is
  the structured metadata quickgui consumes for facet filtering.
  `integrity` also rides check-json probe rows end-to-end.
- Integrity: a resolvable artifact SHOULD ship a digest
  (`hash_url` template or resolver-returned sha). Variants without
  one grade D and need an entry in
  [docs/catalog/trust-matrix.md](docs/catalog/trust-matrix.md)'s
  exception table.
- Scrape resolvers: GitHub resolvers go through `ghISO`/`ghISOsha`/
  `ghISOsums`, which order assets stable-first, prerelease-fallback
  — never rank prereleases above stable releases.

## Versioning

`tools/qelib/qelib.go` `QEVersion` is the single source of truth —
packaging/nix reads it at build time and release.yml refuses to
publish a tag that disagrees. Before every commit, decide whether the
version should move: patch for fixes, minor for new features, major
only when the conf/CLI/contract surface breaks compatibility.

## Commit message format

Commits must follow [Conventional Commits](https://www.conventionalcommits.org/). PR titles are validated against this format.

**Common prefixes:**

- `fix(quickget):` - Fix distro downloads, update editions/releases
- `fix(quickemu):` - Fix VM configuration or runtime issues
- `feat(quickget):` - Add new OS support
- `feat(quickemu):` - Add new VM features
- `ci:` - CI/workflow changes
- `docs:` - Documentation updates

**Examples from recent history:**

```
fix(quickget): update Zorin OS download method and editions
fix(quickget): handle Solus Xfce beta naming for older releases
fix(quickget): remove Athena OS (no longer getting updates)
```

## Pull request guidelines

- PR titles must match Conventional Commits format (enforced by CI)
- Single-commit PRs: commit message must match PR title
- Run `go run ./tools/dev check` before submitting (shellcheck is no
  longer relevant — the product is pure Go)
- Test affected OS downloads with `./bin/quickget --check <os> <release>`

## CI workflows

| Workflow | Trigger | Purpose |
|----------|---------|---------|
| go | PR | `qedev check` gate (vet, tests, race, build) |
| ci | PR | qespec suite (contract/functional/e2e) vs Go binaries |
| lint-pr | PR | Validates PR title matches Conventional Commits |
| test-quickget | PR | Per-distro download checks via `bin/quickget` |
| test-build-quickemu | PR | .deb + .nix build verification |
| coverage | PR/push | `go test -cover` per module |
| flake-checker | PR | Nix flake validation |
| quickprovision-quality | PR (paths) | quickprovision gate: gofmt + vet + unit + `-race` + staticcheck + coverage |
| quickprovision-quality | nightly | 14 fuzz targets (matrix) + benchmarks vs `testdata/bench-baseline.txt` |
| quickprovision-quality | weekly | gremlins mutation testing (`--threshold-efficacy 80`) |
| provision | manual / nightly | real-ISO unattended-install matrix; schedule runs smoke subset `cirros,alpine,debian-netinst,ubuntu-server,openbsd,mikrotik-chr` |
| darwin-arm64 | nightly 01:40 UTC / manual | native Apple-Silicon module+spec gate with real qemu+PyYAML — non-blocking because hosted arm64 capacity is a lottery (GitHub adds capacity Jan-Feb 2027) |
| circleci (.circleci/config.yml) | push master | same gate on CircleCI Apple Silicon (m4pro.medium, no acquisition lottery); free OSS tier ≈30k mac-credits/mes (~10-15 runs) |
| macos-arm64-probe | manual | diagnostic: per-label acquisition, brew-qemu timing, HVF — use before changing the arm64 label |

## Platform support

- Host: Linux (x86_64, aarch64), macOS (x86_64, aarch64)
- Guest: x86_64 (default), aarch64 (set `arch="aarch64"` in VM config)
- ARM64 guests use AAVMF firmware and `virt` machine type
- Cross-arch emulation uses TCG (no KVM acceleration)
- OVMF/UEFI firmware: Linux only (`QE_FIRMWARE_DIR` overrides the
  distro search paths)

### brew QEMU caveats (macOS)

Every macOS QEMU formula (brew, macports) diverges from distro builds
in ways that kill guests on start if assumed otherwise — all three are
probe-gated in quickemu-launch, extend the probes rather than adding
ad-hoc platform checks:

- **No SPICE**: `spice-protocol` is only a build-time header dep, the
  formula has no spice-server — `-spice`, `spicevmc`/`spiceport`
  chardevs and `-audiodev spice` all die instantly. `qemuHasSpice`
  probes `-spice help` output ("spice support is disabled" vs the
  options list; `-chardev help` is useless — spicevmc is a dynamic
  module). Degrades to headless monitor/serial/qga sockets + null
  audio.
- **smbd path is compile-time**: QEMU execs smbd only from the path
  baked at configure time (brew: `<prefix>/sbin/samba-dot-org-smbd`),
  never from PATH. macOS ships its own incompatible `/usr/sbin/smbd`,
  so a host PATH probe lies — `smbdUsableForQemu` scans the QEMU
  binary strings for the baked path instead.
- **x86 EFI firmware broken upstream**: qemu 11.x bottles ship
  `edk2-x86_64-code.fd` but not the `edk2-i386-vars.fd` their own
  firmware descriptor references — x86_64 EFI guests cannot boot on
  brew QEMU at all (packaging gap, not a quickemu bug). aarch64
  firmware ships both pieces.

## Key dependencies

Runtime (exec'd by the Go tools): qemu-system-*, qemu-img, swtpm,
virtiofsd, samba (smbd via QEMU netdev), spice-gtk, zsync, xrandr,
usbutils, util-linux. Spec tooling only: socat (QMP socket probing),
jq (schema assertions).
Firmware: OVMF (x86_64), AAVMF (aarch64) — `QE_FIRMWARE_DIR` override
Linux-specific: usbutils, mesa-demos
