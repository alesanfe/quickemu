# Test traceability map — Quickemu

Every production risk and the concrete evidence that covers it.
Categories: **unit** (per-module `go test ./tools/<mod>`),
**contract**, **functional**, **integration/e2e** (real binaries/QEMU),
**adversarial**, **resilience**, **provisioning**.

Suite entry points:

```sh
go test ./tools/...          # per-module unit tests (always, offline)
go test ./tools/qespec/      # behavioural spec suite (~80 s, mostly offline)
QESPEC_PROVISION_E2E=1 go test ./tools/qespec/ -run Provision  # real installs
```

## Risk → evidence

| Risk | Evidence | Category | Environment |
|---|---|---|---|
| v1 envelope/schema drift (additive compat, error shape, required keys) | `qespec/contract_test.go`, `contract_compat_test.go`; `schemas/v1` fixtures | contract | offline |
| Conf parser hostile input (traversal names, binary, unicode, symlink, perms, races) | `qespec/fuzz_fs_test.go` (FuzzConfParser over real binaries), `qe121_hostpaths_test.go` fs matrix | adversarial + resilience | offline |
| Conf/store corruption degrades safely (never panic, never fake success) | `qespec/storage_fault_test.go` | resilience | offline |
| Snapshot registry silent-write failures | `quickemu-vm/*_test.go` + `qe121_hostpaths_test.go` (RO dir → exit 1) | unit + adversarial | offline |
| Port registry races (exactly one winner, stale reclaim) | `quickemu-ports/*_test.go`, `qe121_hostpaths_test.go` concurrency | unit + adversarial | offline |
| QMP/HMP hostile wire (malformed msgs, deadlines, correlation ids, reconnect) | `qe122_qmp_wire_test.go` fake wire over real unix sockets; `quickemu-qmp/*_test.go` | adversarial + unit | offline |
| VM lifecycle against real QEMU (boot/status/pause/kill) | `qespec/e2e_test.go`, `integration_test.go` | e2e | qemu-system + KVM/TCG (self-skip) |
| CLI surface per tool (usage dispatch, exit codes, stdout contract) | `qespec/smoke_test.go` | contract/smoke | offline |
| Tool functional behaviour (quickget list/check/get, quickgetc, quickreport) | `qespec/functional_*.go` | functional | offline/httptest |
| Download integrity (.part, resume, 416, checksum, ENOSPC, retries, locks) | `qespec/resilience_test.go`; `quickget-vm`, `quickgetc`, `quickget-catalog` module tests | resilience + unit | offline/httptest |
| Injection/escaping (argv, option-list commas, refs, OCI checksum, shellQuote) | `qespec/qe120_adversarial_test.go` (dry-run argv assertions), `security_behavior_test.go`, `security_test.go` | adversarial | offline |
| Archive export/import traversal (tar-slip) | `quickemu-archive/*_test.go` | adversarial | offline |
| API daemon contract/commands | `quickemu-api/*_test.go` | unit/contract | offline |
| Op journal lifecycle (new/set/done/fail/status/watch/cancel) | `quickemu-ops/*_test.go` | unit | offline |
| TOML ⇄ conf round-trip | `quickemu-toml/*_test.go` (hostile corpus) | unit/adversarial | offline |
| Process identity (comm checks, no foreign kills) | `quickemu-proc/*_test.go`; qespec teardown = pidfiles + /proc verify, never `pkill -f` | unit + resilience | offline |
| Provisioning plan matrix (103 cases — steps, timeouts, media, families; inventory pinned by `TestProvisionMatrixInventory`) | `qespec/e2e_provision_test.go` plan section; `qe_provision_helpers_test.go` | provisioning (plan) | offline |
| Provisioning helpers (artifact stash, ISO cleanup, shard/only, WAN probe, pidfiles, events) | `qespec/qe_provision_helpers_test.go` | unit | offline |
| Real unattended installs per family | `QESPEC_PROVISION_E2E=1` gated cases | provisioning (real) | KVM + WAN + disk + hours |
| Host diagnostics redaction (secrets never reach stdout) | `qespec/functional_quickreport_test.go` | functional/security | offline |
| Env/net helpers | `quickemu-env`, `quickemu-net` module tests | unit | offline |
| Plugin market client | `quickemu-plugin-market/*_test.go` | unit | offline/httptest |
| Test-harness integrity (fresh binaries, no stale `bin/`) | `qespec/main_test.go`, `helpers_test.go` | meta | offline |

## Skip / gate table — what each precondition unlocks

| Gate | Variable / precondition | Unlocks |
|---|---|---|
| Offline spec suite | none — always runs | contract, fs-matrix, fake wire, resilience, security, provision *plan* |
| QEMU e2e | `qemu-system-*`/`qemu-img` on PATH | `e2e_test.go`, `integration_test.go` |
| KVM acceleration | `/dev/kvm` openable O_RDWR | faster e2e; required by provisioning |
| WAN | any of 4 mirror endpoints :443 | downloads/provisioning |
| Real provisioning | `QESPEC_PROVISION_E2E=1` + KVM + WAN + `minFreeGB` per case | the 102-case install matrix |
| Provision CI gate | `.github/workflows/provision.yml` — `workflow_dispatch` with `shard=i/n` + `only` family filter, artifact upload on failure | scheduled/manual sharded real installs |
| Case selection | `QESPEC_PROVISION_ONLY=<name\|family>`, `QESPEC_PROVISION_SHARD=i/n` | CI sharding |
| Artifact forensics | `QESPEC_PROVISION_DIR` (+ `QESPEC_PROVISION_KEEP=1`) | post-mortem `serial.log`/`events.jsonl`/`state.json` |

A skip prints its gate — check the reason before calling it a pass or
a regression.

## Coverage honesty

- **Mutation testing** is a manual campaign (`docs/testing/mutation.md`),
  not wired to CI — survivors get pinning tests, results are recorded
  per file.
- **Provisioning real runs** are prepared (gates, shards, artifact
  preservation, bounded timeouts) but executing the full matrix needs
  KVM + multi-GB downloads + hours — CI territory.
- **macOS/Windows hosts** are covered by `go.yml` matrix build+vet;
  behavioural e2e there is limited to what TCG allows.
- Per-module `go test ./tools/...` is the first-line unit gate;
  `qespec` is the behavioural gate. A change that only touches one
  module still owes the module tests *and* the relevant qespec file.
