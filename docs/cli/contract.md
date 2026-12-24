# CLI contract for tooling

| Command | Output | Exit |
|---|---|---|
| `--capabilities` | JSON descriptor (schema v1) | 0/1 |
| `--list-vms [--format json]` | VM list | 0/1 |
| `--status --format json` | `{name,state,pid}` | 0/1 |
| `--delete-plan [--format json]` | paths that `--delete-vm` removes | 0/1 |
| `--dry-run` / `--echo` `[--format json]` | QEMU command plan | 0/1 |

All JSON envelopes carry `"schemaVersion": 1`. Human output is the
default; `--format json` opts in per invocation.

## Dry-run validation plans

`--dry-run` (and its alias `--echo`) never performs the requested mutation.
Without an action it keeps its historical meaning and emits the QEMU launch
plan (`vm.plan`).
With a supported filesystem operation it emits the operation's normal
command envelope with `data.dry: true` and operation-specific plan fields:

| Invocation | Plan fields |
|---|---|
| `--delete-vm` / bare `--trash` | `vm`, `delete[]`, `planId`, `trash`, optional `dependents[]`; `noop` when nothing exists |
| `--delete-disk` | `vm`, `delete[]`; `noop` when no disk exists |
| `--disk-resize SIZE` | `disk`, `size`, `currentBytes`, `targetBytes`, `luks` |
| `--export [FILE]` | `vm`, `export`, `members[]`, `memberCount`, `bytes`, `overwrite`, `luksKey` |
| `--clone NAME` | `vm`, `clone`, `conf`, `mode` (`config-only`/`linked`/`full`), `full`, `sourceDisk`, optional `targetDisk`/`diskBytes` |
| `--snapshot-policy` | `create[]`, `delete[]` (the existing policy dry plan) |
| `--migrate-conf` | rendered TOML or diff (the existing config dry plan) |

Dry-run validates the same preconditions that are visible without
executing the operation: stopped-VM guards, missing confs/disks, target
collisions, qemu-img availability, resize size syntax, qcow2 resize
granularity and resize-shrink rejection, export member readability,
destination-directory existence and the LUKS linked-clone prohibition.
It does not create locks, machine state transitions, operation journal
entries, log entries, archives or destination files. For QEMU launch
plans, host port and vsock-CID assignments are point-in-time probes; the
launcher does not write port reservations, VM/socket scaffolding, SPICE
TLS material or derivative CLI override configurations in dry-run mode.
Managed-network (`qenet:`) taps are likewise plan-only: no TAP fd is
allocated and a missing managed network is not auto-provisioned.

The mode is fail-closed: mutating operations without an explicit plan
(for example rename, move, backup, import, snapshot create/apply/delete,
compact, resize-commit, LUKS rekey and device hotplug) return exit 1 with
error code `DRY_RUN_UNSUPPORTED` instead of executing. Read-only queries
keep their normal behavior when `--dry-run` is present. The borderline
`snapshot-verify` operation still reports chain corruption, but orphaned
alias cleanup and corrupt-metadata preservation copies are only reported
as actions that would happen; they are not written.

`--capabilities` advertises the supported operations using their CLI
spellings in `data.dryRunOperations` (`start`, `delete-vm`, `trash`,
`delete-disk`, `disk-resize`, `export`, `clone`, `snapshot-policy` and
`migrate-conf`).
