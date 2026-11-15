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

### What runs always vs. what is gated

- **Always (offline/hermetic):** contract envelope + schema
  conformance, property tests, filesystem matrix, fake QMP/QGA wire
  servers, catalog/URL fixtures via `httptest`, download resilience
  (`.part`, resume, checksum, retries, write failures), lock
  lifecycle, adversarial downloads, smoke contract, provisioning
  *plan* matrix (~107 subtests, no VMs launched).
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

```sh
# Rebuild the dev backend first so integration tests exercise it:
cd ../quickemu && go run ./tools/dev build
cd ../quickgui && flutter test test/integration/
```

Goldens: `test/capture/out/` is gitignored — snapshots are
host-local; regenerate with the documented `--update-goldens`
flow rather than committing drift.

## Cross-repo contract

Both sides pin the same v1 envelope (`schemas/v1/` in quickemu,
`test/contract/` fixtures in quickgui). A schema change must update
both — the drift is caught by `contract_test.go` schema
conformance on the Go side and `structured_quickemu_test.dart` /
`quickemu_response_test.dart` on the Dart side.
