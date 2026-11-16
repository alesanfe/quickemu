# Testing guide — operational reference

Risk-by-risk coverage lives in [test-traceability.md](test-traceability.md).

How to run, gate and interpret the test suites of the Quickemu
workspace. Covers `tools/qespec` (Go) and the sibling Quickgui
Flutter suite (`../quickgui/test/`).

## Quickemu — `tools/qespec`

The spec suite is plain `go test` — no shell harness, no fixed ports,
no Python servers. `TestMain` builds **every** product binary fresh
into a per-run temp dir (modules are discovered from `go.work`,
built in parallel, laid out flat so sibling resolution works), so a
modified source can never be masked by a stale artifact. `Bin()`
resolves only inside that dir.

```sh
go test ./tools/qespec/                    # full suite (~80 s)
go test ./tools/qespec/ -run TestContract  # focused
go test ./tools/qespec/ -v                 # per-test output
```

Environment knobs:

| Variable | Effect |
|---|---|
| `QUICKEMU_DATA_DIR` | set by `TestMain` to the repo root so catalog/data resolve |
| `QUICKEMU_REPO` | (quickgui side) override for the sibling-checkout probe |
| `QESPEC_PROVISION_E2E=1` | enable the real-install matrix (see below) |
| `QESPEC_PROVISION_ONLY=<substr>` | restrict the provision matrix by case-name substring |
| `QESPEC_PROVISION_DIR=<dir>` | run-dir for provision artifacts (default: largest-free filesystem) |
| `QESPEC_JSON_OUT=<file>` | `qedev specs` also writes the machine-readable report |
| `QUICKGUI_STRICT_SKIPS=1` | (quickgui side) turns declared skips into failures |

### What runs always vs. what is gated

- **Always (offline/hermetic):** contract envelope + schema
  conformance, property tests, filesystem matrix, fake QMP/QGA wire
  servers, catalog/URL fixtures via `httptest`, download resilience
  (`.part`, resume, checksum, retries, write failures), lock
  lifecycle, adversarial downloads, smoke contract, provisioning
  *plan* matrix (103 cases pinned by `TestProvisionMatrixInventory`,
  no VMs launched).
- **Self-skipping:** tests needing `qemu-system-*`/`qemu-img`,
  `/dev/kvm`, WAN, or a bootable conf skip with a printed reason —
  a skip is a precondition miss, not a pass.
- **`QESPEC_PROVISION_E2E=1`:** the real multi-GB install matrix.
  Requires `/dev/kvm` usable (O_RDWR), outbound network (probed
  against several mirror families — a single dead mirror does not
  skip the suite), and host free space ≥ each case's `minFreeGB`
  (checked via `statfs` before anything downloads). Cases record
  `installMin`/`sshMin` budgets; `Timeout()` kills the runner so a
  hung install cannot orphan QEMU. Cleanup uses recorded pids and
  workdir tokens — never `pkill -f`. ISOs are always removed;
  `--delete-vm` is permanent, not trash.

### Reading failures

- `binary %q not in test build dir` → `TestMain` build incomplete;
  the error carries the compiler output — it is a build failure,
  not a functional one.
- `timed out after` → the child exceeded its `Timeout()`; the
  process was killed (deadline kills surface as timeouts, not exit
  codes).
- Provision skips print which gate failed: env var, KVM, WAN, or
  free space — check the skip reason before assuming a regression.
  The real-install matrix has no GitHub-hosted lane (hosted runners
  lack KVM): `.github/workflows/provision.yml` is a
  `workflow_dispatch` + `shard=i/n` gate for a self-hosted runner,
  uploading failure artifacts (serial.log, events.jsonl, state.json,
  manifest.json) per case.

### Skip taxonomy (quickemu side)

A skip is a precondition miss, never a pass. The gates, in order:

| Gate | Reason printed | Alternative lane |
|---|---|---|
| `qemu-system-*`/`qemu-img` missing | binary not found | install qemu; CI image has it |
| `/dev/kvm` not openable O_RDWR | no KVM | TCG fallback where the test allows; provision needs KVM |
| WAN unreachable | `wanReachable()` probes 4 mirror families | offline subtests still run (e.g. `--url` catalog) |
| Free space < `minFreeGB` | `statfs` check | `QESPEC_PROVISION_DIR` on a bigger volume |

## Quickgui — `test/`

```sh
cd ../quickgui
flutter analyze     # must stay at 0 issues
flutter test        # unit + widget + contract + flows + integration
```

Layout and intent:

| Dir | Runs | Backend |
|---|---|---|
| `unit/` `widget/` `contract/` `architecture/` `i18n/` `performance/` `resilience/` `security/` `smoke/` `state_machine/` | always, offline | fakes |
| `flows/` | always | `FakeVirtualizationBackend` — screen-level flows, **not** device e2e |
| `integration/` | skips unless a v1 quickemu answers | real backend |
| `capture/` | tagged, ~4 min | golden screenshots |
| `golden/` | CI mode | Alchemist goldens |
| `integration_test/` | device/xvfb only | real app |

Real-backend resolution (`test/support/real_backend_probe.dart`):
the sibling dev build `../quickemu/bin/quickemu` wins when it
answers `--capabilities --format json` with a `schemaVersion: 1`
envelope; PATH is the fallback under the same probe; otherwise the
suite skips with an actionable reason. A bash quickemu (no
envelope) never runs envelope assertions.

Quickgui skip taxonomy (`test/support/skip_reasons.dart`): every
skip carries a `SkipKind` — `tool` (binary missing), `platform`
(unsupported OS), `device` (needs display/device), `backend` (no
v1 quickemu), `kvm`, `fixture` (e.g. `BATTERY_CONF` unset — provide
a bootable conf; minimal fixture recipe in `../quickgui/AGENTS.md`),
`n/a`. `QUICKGUI_STRICT_SKIPS=1` turns any skip into a failure —
use it in lanes that must be fully green. Lane detail, golden
regeneration and capture policy live in `../quickgui/docs/testing/README.md`.

```sh
# Rebuild the dev backend first so integration tests exercise it:
cd ../quickemu && go run ./tools/dev build
cd ../quickgui && flutter test test/integration/
```

Goldens and captures: `test/capture/out/` and `test/golden/failures/`
are gitignored — snapshots are host-local. Regenerate deliberately:
`flutter test --tags capture` (capture matrix) and
`flutter test --update-goldens test/golden` (Alchemist baselines,
CI mode only). Never commit drift; review diffs before updating.
Failure artifacts are per-run and safe to delete.

## Cross-repo contract

Both sides pin the same v1 envelope (`schemas/v1/` in quickemu,
`test/contract/` fixtures in quickgui). A schema change must update
both — the drift is caught by `contract_test.go` schema
conformance on the Go side and `structured_quickemu_test.dart` /
`quickemu_response_test.dart` on the Dart side.
