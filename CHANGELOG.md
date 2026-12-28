# Changelog

Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
Versioning follows the structured-contract version in `schemas/v1/`.

## Unreleased

### Fixed — legacy macOS installers rescued (lion..sierra)

- Apple purged every pre-High-Sierra installer product from the
  software-update catalog between September and November 2019, and
  the catalog purge is terminal (payloads are deleted server-side,
  not just delisted) — quickget could no longer fetch lion,
  mountainlion, mavericks, yosemite, elcapitan or sierra at all.
  quickget-vm now falls back to the direct-download installers Apple
  still serves (the HT211683 dmg re-releases, plus the archived App
  Store zip for mavericks), peeling dmg/xar/zip container layers down
  to the InstallESD.dmg payload with a pure-Go xar reader, and pins
  the extracted payload sha1 end-to-end.

### Added — lifecycle hooks (QE-438)

- **Four conf keys run shell commands at lifecycle points**:
  `hook_pre_start` (fail-closed — nonzero exit or timeout aborts the
  launch before QEMU spawns), `hook_post_start` (after the start
  liveness probe, warn-only), `hook_pre_stop` (before user-initiated
  stop/kill/shutdown/powerdown, warn-only — a broken hook must never
  brick the ability to stop your own VM), and `hook_post_stop` (fired
  by the reaper when the QEMU process is confirmed gone **however it
  died** — quit, kill, ACPI, guest poweroff or crash — exactly once
  per real stop, with the conf read at death time).
- Hooks execute via `sh -c` with `QE_HOOK_EVENT`/`QE_VM_NAME`/
  `QE_VM_DIR`/`QE_VM_CONF` in the environment, the VM dir as working
  directory, and inherited stdout/stderr (the VM log for post_stop).
  `hook_timeout` (seconds, default 30) caps each hook. They never run
  in plan mode or under `--dry-run`.
- **`QE_NO_HOOKS` escape hatch**: any non-empty value disables every
  hook everywhere — necessary because a broken fail-closed pre_start
  hook otherwise blocks every launch until the conf is edited; the
  abort error message itself names the hatch.
- Engine lives in qelib (launcher, CLI and reaper must not drift);
  the reaper invocation gained the conf path as a positional arg
  (same-binary re-exec — no version skew).

### Added — secondary disk lifecycle (QE-174/188, master backlog)

- **`--create-disk name:size[:format]`**: creates a secondary image
  in the canonical VM dir (the same `vmdir()` resolution the launcher
  uses — never the caller's cwd). Bare filenames only: slashes and
  spaces are rejected because `extra_disks` is a space-separated
  grammar; sizes take the qemu-img suffix; formats qcow2 (default),
  raw, vmdk, vdi, vhdx — the launcher's own vocabulary.
  Existing files are never overwritten
  (ALREADY_EXISTS); missing qemu-img reports NO_QEMU_IMG.
- **`--attach-disk path[:format]`**: appends a secondary disk to
  `extra_disks` — validated parseable via `qemu-img info` (remote
  URIs pass through; the launcher probes those at boot), duplicates
  rejected, and attaching the VM's own `disk_img` is refused because
  opening one image twice corrupts it. Conf rewrite is atomic and
  style-preserving; applies at next boot; `--dry-run` supported.
- **`--detach-disk path`**: removes the entry (matching by path part,
  so `data.qcow2` also detaches `data.qcow2:raw`) and always keeps
  the image file — deletion stays the user's call.
- Error-code additions in `docs/error-codes.md`: ALREADY_EXISTS,
  QEMU_IMG_FAILED, UNREADABLE, RULE_CONFLICT.

### Changed — guest-agent error taxonomy follow-up

- Three legacy guest tests pinned pre-QE-361 behavior (socket-missing
  always meant "no channel"); they now pin the intentional state-aware
  taxonomy — a stopped VM reports guest-off, and `guestStatusInfo`
  always carries `agentState` instead of returning nil.

### Added — port-forward lifecycle & network diagnosis (master backlog)

- **QE-264 per-rule protocol selection**: the `port_forwards` grammar
  now accepts `host:guest/tcp` and `host:guest/udp` — udp-only services
  no longer grab the TCP port too (a collision source), tcp-only stops
  claiming udp. Bare `host:guest` keeps emitting both, byte-compatible.
  The grammar lives in qelib (shared by launcher and CLI — one
  definition of a valid rule); malformed tokens now warn loudly at
  launch instead of vanishing silently.
- **QE-258 persistent forward management**: `--port-forward-list` /
  `--port-forward-add host:guest[/proto]` / `--port-forward-remove` —
  validated against the shared grammar, overlapping-protocol collisions
  on one host port rejected up front (tcp+udp coexistence on one port
  stays legal), conf mutations atomic and style-preserving (quote
  style and trailing comments survive), `--dry-run` supported. Applies
  at next boot — no half-persistent runtime mutation.
- **QE-256 persistent range reservations**: quickemu-ports grows
  `reserve-range`/`release-range` — named, pidless, persistent port
  intervals (`<registry>/ranges`, atomic, overlap-rejected) that
  launch-time allocation never hands out, in run and plan modes.
  `find` skips them, `list` reports them. The format lives in qelib.
- **QE-265 `--check-ports`**: broken-rule diagnosis with severity and
  remediation per row — inert rules (port_forwards on a network mode
  that never renders them: bridge/passt/none/qenet), malformed tokens,
  same-conf protocol collisions, cross-VM host-port collisions
  (warn — both VMs cannot run it at once), host ports occupied by
  foreign processes (skipped while the VM itself runs, since it
  legitimately holds its own binds). rc 1 when errors exist;
  vm.check-ports envelope.

### Added — snapshot restore protocol & guest-agent state vocabulary (master backlog)

- **Interrupted-restore recovery + post-restore verification** (QE-10
  audit gap, closes QE-207/208/218 rows): conf mutations are now atomic
  (tmp+fsync+rename — a kill mid-restore can no longer tear the conf);
  snapshot-create/fork write the registry BEFORE repointing the conf
  so any interruption lands in a recoverable state; apply paths
  pre-verify the target chain (refusing to switch onto broken backing)
  and post-verify the mutation with `verified` in the envelope;
  `snapshot-verify` detects the states an interrupted restore leaves —
  missing/unreadable/broken-chain conf tip with exact recovery guidance
  naming intact branches, auto-recovers unregistered active overlays
  (the qcow2 header carries the parent), and reports orphan image files
  no conf, registry entry or chain references.
- **QE-361/362 guest-agent state vocabulary**: `qelib.AgentStateForProbe`
  — closed enum `off|active|absent|no-channel|unknown` ending the
  conflation of guest-off (nothing to fix) with agent-absent in a
  running guest (install qemu-guest-agent). `vm.status` JSON always
  carries `guest.agentState`; probing is skipped for undecidable
  states (a paused VM no longer stalls --status for seconds);
  guest-* verb errors now say plainly whether the VM is off or the
  channel missing. Schema vm-status documents the field.

### Added — profile lifecycle & inventory disk audit (master backlog)

- **QE-110 installation-profile registration**: quickget `--profile
  <name>` writes `profile="name"` into the generated conf (download
  and --create-config paths) — the registration drift detection and
  restore compare against. Validated against conf injection.
- **QE-111 `--profile-diff`**: per-key comparison of conf hardware vs
  the registered profile — drift rows (conf wins over profile),
  customizations, inherited defaults; vm.profile-diff envelope.
- **QE-112 `--profile-restore`**: strips exactly the drifted keys so
  profile defaults apply again (the conf-wins merge makes deletion
  exactly the restore semantic) — style-preserving, idempotent,
  --dry-run supported through the QE-021 registry.
- **QE-172/173/189/191 `--disk-audit`**: inventory-wide analysis —
  broken backing chains with owning VM (rc 1), orphan images,
  disks shared by several VMs (resize/compact hazard), per-disk
  actual/virtual sizing with documented compaction-candidate
  estimates. host.disk-audit envelope; pure classifier unit-tested.

### Added — host-fit checks, profile portability, unified versions (master backlog)

- **QE-051/053 `--check-host`**: compares a VM conf's requirements
  against the host capability probe WITHOUT starting anything —
  RAM fit vs total/available, guest-OS minimums, vCPU overcommit,
  cross-arch TCG/binary absence, EFI/SecureBoot/TPM firmware
  prerequisites, virtiofsd, display session, bridge/tun, hugepages
  pool sizing and USB visibility. Every row carries the reasoned
  detail+howto style of the Host Capability Report; rc 0/1 by
  runnability, `vm.host-check` JSON envelope with rows+summary.
- **QE-012 QEMU version exposure**: `--host-info` gains
  `qemuVersions` {system-x86_64, system-aarch64, img} parsed from
  each binary's `--version` ("" when absent) — version AND
  capability probing now cover every qemu binary, not just x86.
- **QE-011 quickget `--version --format json`**: same v1 envelope
  shape as quickemu (`quickget.version`); bare output unchanged.
- **QE-108 profile validation**: `qelib.ProfileValidate` is the
  canonical hardware-key whitelist + per-key sanity (sizes parse,
  cpu_cores 1-512, strict booleans, pinning charset, no control
  chars) — enforced fail-closed at save AND import time.
- **QE-105 `--profile-export`/`--profile-import`**: profiles are
  portable conf fragments — export prints the re-importable body
  (built-ins double as customization templates), import validates
  and installs under the file's base name.

### Changed
- **Backend is now 100% Go** — `bin/{quickemu,quickget,quickgetc,quickreport}`
  exec the 16 `tools/` binaries directly (resolve `libexec/quickemu/` in
  packages, `tools/*/` in dev trees). The Bash implementation
  (`lib/`, `libexec/`, `bin/*.bash`) has been removed along with its
  internals suite (`spec/unit/`); behavior coverage moved to Go unit
  tests + public-contract specs. No `QUICKEMU_BACKEND` switch remains.
- Runtime deps dropped: `curl`, `jq`, `python3`, `genisoimage`,
  `uuid-runtime`, `unzip`, `socat` (replaced by `net/http`,
  `encoding/json`, `math/big` RSA verify, `diskfs`, `archive/zip`,
  native QMP client). `socat` remains a dev/test-only tool for the
  qemu_boot e2e spec.
- New `tools/qelib` shared module: canonical v1 envelope
  (Emit/EmitOK/Fail), `NormArgs`, EPERM-aware `Alive` and
  `FindTool`/`Tool` sibling resolution — now used by every tool,
  replacing six ad-hoc envelope/arg-normalization copies.
- CLI launch overrides now cross into `quickemu-launch` as a constrained
  JSON environment payload instead of a transient `.<vm>.cli.conf` merge
  file, removing the crash-window artifact and keeping dry-run launches
  write-free.

### Added
- Unified per-VM health rollup (QE-084): closed-vocabulary `health`
  field (ok/broken/transitional/unknown) in CLI `vm.status` JSON and
  `GET /v1/vm/{name}/state`, plus the `vms_health` fleet aggregate in
  `/v1/stats` — one shared mapping in `qelib.HealthForState` so CLI and
  API cannot drift
- Client compatibility negotiation (QE-023/024): `/v1/capabilities` now
  exposes `schemaVersion` so API clients can negotiate envelope shape,
  pinned to `response.schema.json` by drift test; the negotiation rules
  are documented in `docs/quickemu-api.md`
- `--usb-list` host USB enumeration for passthrough planning (QE-13/14/15
  residual): vid:pid spellings ready for `usb_devices=(...)`, read from
  Linux sysfs with no lsusb dependency, reasoned `USB_ENUM_UNAVAILABLE`
  on hosts without USB visibility
- OpenAPI 3.0 specification of the REST API (QE-025): canonical copy at
  `tools/quickemu-api/openapi.json`, embedded in the daemon and served at
  `GET /v1/openapi.json` byte-identical, with drift tests pinning the spec
  against the live mux, the capabilities document and the mutation
  whitelist in both directions
- quickemu-net `status`/`ls` honor `--format json` (or `OUTPUT_FORMAT=json`)
  with v1 envelopes (`net.status`/`net.list`) — closing the last non-JSON
  query surface in the tool family (QE-013..017)
- v1 API pagination (`limit`/`offset`, bounded at 1000) for VM and
  operation listings, plus opt-in VM filters by state, guest OS and
  location; query-less `/v1/vms` responses keep the legacy registry shape
- Transversal `--dry-run` validation for destructive VM operations:
  no-write plans covering the whole vm-op filesystem surface —
  delete/trash, delete-disk, resize, resize-commit, compact, export,
  clone, linked-clone, rename, move, LUKS rekey, backup/restore/prune,
  import, OVA import/export, autostart, shortcuts, trash empty/restore,
  Wake-on-LAN, snapshot-policy, migrate-conf and the full snapshot
  family (internal/external/vmstate create/apply/delete plus rename,
  fork, export, desc, consolidate and register/unregister) — with the
  remaining live-guest/runtime mutations failing closed as
  `DRY_RUN_UNSUPPORTED`; QEMU launch plans probe ports/vsock CIDs
  without writing reservations, VM/socket scaffolding, SPICE TLS material,
  managed-network TAPs or derivative CLI configs
- Host Capability Report (QE-02): `--host-info` now carries the
  reasoned `features` matrix — every host capability (hardware
  acceleration, EFI/Secure Boot firmware, TPM, USB passthrough, SPICE
  viewers, VirGL, shared folders, Samba, network modes, audio, disk
  tooling) reports `available` plus a machine-stable `reason` and
  actionable `howTo` when not. The acceleration ladder distinguishes
  cpu_virt_disabled / kvm_module_not_loaded / kvm_permission_denied /
  nested_virt_unavailable / wsl_without_nested_virt instead of a bare
  missing-/dev/kvm, and `accel` surfaces the acceleration the launcher
  would actually use. Also added: CPU vendor/model/cores/threads/virt
  flags, MemAvailable, hypervisor/WSL detection, IOMMU group and USB
  device counts, session type — all additive over the legacy keys
- Uniform operation cancellation (QE-009): journaled vm ops (export,
  import, OVA import/export) now register their worker pid in the
  journal, so `operation cancel`/`--op-cancel`/`DELETE /v1/ops/<id>`
  actually SIGTERMs the worker instead of only flipping the journal
  while the operation ran to completion behind the user's back. Workers
  trap the signal and abort promptly — in-flight qemu-img converters
  are killed (no orphans), truncated archives and half-imported VM
  directories are removed, streaming reads/writes fail fast, and the
  journal is confirmed `cancelled` with an `OPERATION_CANCELLED` error
  envelope. Terminal journal states are one-way, so a completion that
  races the cancellation can never be silently flipped back
- Unified JSON version exposure (QE-011/012): `--version` is now
  format-aware in either argument order — human mode keeps the bare
  version string scripts parse, `--format json` emits the v1 envelope
  `cli.version` with `version`/`schemaVersion`/`tool` keys. The
  immediate-exit-during-parse behavior would have frozen the output
  shape at argument position; the flag is now a deferred early action
- Unified disk subcommand (QE-09 follow-up): `--disk <op>` follows the
  `--snapshot` grammar for every disk verb — `compact`, `convert <fmt>`,
  `resize <sz>`, `resize-commit`, `check`, `repair`. A pure alias layer
  over the canonical `--disk-*` flags: both spellings dispatch the same
  internal action so locks, dry-run plans and error codes can never
  drift apart (equivalence pinned by parse-level tests)
- Hugepages-backed guest memory (QE-06/07): conf key `hugepages="true"`
  (first hugetlbfs mount, usually /dev/hugepages) or `hugepages="/path"`
  (explicit mount). Validation is reasoned and fatal before spawn —
  platform (Linux-only), mount type (must be hugetlbfs, never silent
  pagecache fallback), and pool sizing with the exact provisioning
  command (`echo N | sudo tee /proc/sys/vm/nr_hugepages`). The memory
  backend now has a single owner (`memoryBackendArgs`): virtiofs keeps
  its byte-identical `/dev/shm,share=on` shape when hugepages is off,
  and the two compose into one backend when both are active. The host
  capability report gains the `hugepages` row with the platform →
  mount → empty-pool reason ladder. NUMA topology exposure evaluated
  and deliberately not implemented: desktop guests gain nothing the
  hypervisor doesn't already schedule around
- User-defined hardware profiles (QE-05): `--profile-save <name>`
  captures the current VM's hardware shape (ram/cpu/video/network/tpm/
  … — never disk/iso paths or runtime knobs) into
  `$XDG_CONFIG_HOME/quickemu/profiles/<name>.conf` as a plain key=value
  fragment; `--profile <name>` resolution now consults user profiles
  first, so a user file shadows the built-in of the same name in both
  launch and tooling; `--profile-list` inventories both origins and
  `--profile-delete` removes user profiles (built-ins are immutable —
  the refusal names the shadowing escape hatch)
- Clone network identity regeneration (QE-11): clones no longer inherit
  an explicit `macaddr`/`mac_addr`/`extra_macs` byte-identical — two
  guests answering the same address on one segment was the collision
  cloning exists to avoid. Fresh 52:54:00 QEMU-OUI addresses are
  generated for the clone only (the source conf is never mutated), the
  dry-run plan reports `macRegenerated`, and the human output points
  the user at the clone's conf for pinning a specific one
- Standalone disk format conversion (QE-09): `quickemu --disk-convert
  <fmt>` converts the primary disk to qcow2/raw/vmdk/vdi/vhdx/qed as a
  new file beside the untouched original, repointing the conf only
  after success. Fail-closed edges: LUKS sources refused (conversion
  would write plaintext), same-format requests point at compact,
  existing targets never clobbered, backing chains reported as
  flattening in the plan. Full `--dry-run` no-write plan support
- Batch lifecycle operations (QE-020): `quickemu --batch <op>
  [--dry-run] <conf...>` applies start/shutdown/stop/kill/pause/
  resume/reset/restart/status to several VMs in one invocation —
  sequential, always continue-on-error, exit 1 when any VM fails,
  with a single JSON batch envelope carrying per-VM rows (the child
  operation's error code and message verbatim). `--dry-run` forwards
  to every child, so the whole batch validates without writing.
  `POST /v1/batch` is the API twin: same whitelisted ops over the
  per-VM engine, same aggregate shape, per-VM failures reported as
  data rather than aborting the batch
- SECURITY.md, CODE_OF_CONDUCT.md, threat-model, supported-platforms,
  error-codes, adapter-contract docs (QE-09/04/03 governance)
- `quickget --minimum-trust <A-E>` — enforce source integrity policy
- Trust levels inferred/overridable in `tools/quickget-catalog`
- `tools/qespec` e2e — real-QEMU boot cycle (TCG, skip-gated)
- `tools/qespec` UAT scenarios (QE-14)
- Verbosity levels in `tools/quickemu-cli` — quiet/normal/verbose/debug
- `docs/quality/benchmarks.md` — performance baselines (QE-12)
- QMP socket owner/symlink validation + command allowlist (QE-04)
- CI: e2e job + `actions/checkout` pinned to SHA (QE-10)

### Fixed
- JSON failure envelopes for launch/plan failures now carry the
  launcher's actual `ERROR!` reason instead of whatever stdout
  progress echo happened to precede it (`vm.started`/`vm.plan`
  captured stdout only, while quickemu-launch reports failure reasons
  on stderr — e.g. a media-less VM reported the truncated noise
  "Looks unused, booting from" instead of "You haven't specified a
  .iso, .img or floppy image to boot from")
- `snapshot consolidate` leaf-only validation now compares backing
  files (what the registry stores in `Parent`) instead of tags, so
  mid-chain consolidations that would orphan child overlays are
  actually refused
- `web_check` falls back to `GET --range 0-0` on HEAD-403 (presigned URLs)
- `validate.sh` normalizes CRLF in releases/editions lists (Windows jq.exe)
- `elementary` moved to dl.elementaryos.org CDN (8.1)
- `securityonion` via GitHub releases tag (host migrated to SPA)
- `kicksecure` rewritten for libvirt 18 bundle layout
- `uwuntu` via archive.org (site moved to MediaFire)
- Per-VM unix sockets moved to `<vmdir>/.s/<kind>` — QEMU's sun_path
  limit (107 bytes) overflowed with long VM names under deep workdirs
  ("UNIX socket path ... is too long", e.g.
  debian-cloud-13-genericcloud). Launch fails fast with a clear error
  when even `.s/` can't fit; readers resolve live sockets under both
  the `.s/` and the legacy `<vm>-*.sock` layouts.

## [4.9.9] - structured-contract version

- Initial hardening fork of quickemu-project/quickemu
- JSON v1 contract with meta.operationId
- Stable error codes (LOCK_BUSY, PLAN_EXPIRED, OPERATION_NOT_FOUND, PORT_BUSY)
- ~165 OS catalog, verified on real Linux (since grown to 377 families)
