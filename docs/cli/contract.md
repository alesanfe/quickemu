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
| `--clone NAME` | `vm`, `clone`, `conf`, `mode` (`config-only`/`linked`/`full`), `full`, `sourceDisk`, optional `targetDisk`/`diskBytes`, `macRegenerated` when the source pins NIC identity |
| `--snapshot-policy` | `create[]`, `delete[]` (the existing policy dry plan) |
| `--migrate-conf` | rendered TOML or diff (the existing config dry plan) |
| `--rename NEWNAME` | `vm`, `targetDir`, `targetConf`, `confRewrite` |
| `--move DIR` | `vm`, `targetDir`, `targetConf`, `confRewrite` |
| `--linked-clone NAME` | `vm`, `clone`, `conf`, `mode`, `targetDisk` (backing-chain plan) |
| `--compact` | `disk`, compaction plan without touching the image |
| `--disk-convert FMT` | `disk`, `sourceFormat`, `targetFormat`, `target`, `virtualBytes`, `backingFlattened`, `confUpdate` |
| `--resize-commit` | backing-file probe + commit plan |
| `--luks-rekey` | key rotation plan (no `.new` key written) |
| `--backup` / `--backup-restore` / `--backup-prune` | archive/restore/prune plans; nothing is written or removed |
| `--import` / `--ova-import` | archive scan plan: members, sizes and target layout without extraction |
| `--ova-export` | OVA write plan (no archive created) |
| `--autostart` / `--shortcut` / `--delete-shortcut` | integration files that would be written/removed |
| `--trash-empty` / `--trash-restore` | trash enumeration/restore plans |
| `--wol` | the magic-packet target that would be signalled (no packet sent) |
| `--snapshot-create/-apply/-delete` and `--snapshot <verb>` | per-verb plans: internal qcow2 table ops, external overlay chains, vmstate (`--memory`) monitor operations, rename/fork/export/desc/consolidate |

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
return exit 1 with error code `DRY_RUN_UNSUPPORTED` instead of executing.
The remaining unsupported surface is the live-guest/runtime family —
device hotplug/hotunplug, monitor commands, send-keys/type, screenshot,
incremental backup (`backup_incr`, a live QMP operation), guest agent
operations, migration, `disk-check --repair` (a permanent fail-closed
fixture) and console/viewer launches — plus `config set` and
`operation cancel`. Read-only queries keep their normal behavior when
`--dry-run` is present. The borderline `snapshot-verify` operation still
reports chain corruption, but orphaned alias cleanup and corrupt-metadata
preservation copies are only reported as actions that would happen; they
are not written.

Memory snapshots (`--memory`) validate the same preconditions as the
live operation — running-VM requirement, qcow2 disk format, free space
for the vmstate — and report the monitor command that would be issued
(`savevm`/`loadvm`/`delvm`, or the `-loadvm` cold boot for a stopped
VM). No monitor traffic, locks, machine-state transitions or events are
produced in dry-run mode.

`--capabilities` advertises the supported operations using their CLI
spellings in `data.dryRunOperations`; the current list is `start`,
`delete-vm`, `trash`, `delete-disk`, `disk-resize`, `export`, `clone`,
`snapshot-policy`, `migrate-conf`, `rename`, `move`, `linked-clone`,
`disk-compact`, `disk-convert`, `resize-commit`, `luks-rekey`, `backup`,
`backup-restore`, `backup-prune`, `import`, `ova-import`, `ova-export`,
`autostart`, `shortcut`, `delete-shortcut`, `trash-empty`,
`trash-restore`, `wol` and `snapshot`.

## Operation cancellation

`--op-cancel <id>` (and `DELETE /v1/ops/{id}` on the API) is the uniform
cancellation surface for journaled operations. The contract:

- The journal records the worker's pid (`workerPid`); cancel SIGTERMs
  it after the same ownership proof the pidfile consumers require, and
  the journal moves to `cancelRequested`.
- The worker aborts promptly: in-flight converter subprocesses
  (qemu-img) are killed rather than orphaned, streaming reads/writes
  fail fast, partial artifacts (truncated archives, staging dirs,
  half-imported VM directories and their confs) are removed, and the
  journal is confirmed `cancelled` — terminal. The operation exits 1
  with error code `OPERATION_CANCELLED`.
- Cancellation is best-effort before the operation's commit point. An
  operation that completes first reports completion; terminal journal
  states are one-way and never flip back. The artifact is always
  either complete or absent — never half-written.
- An op whose journal entry shows no live worker (crashed or never
  started) is marked `cancelled` immediately without signalling
  anything.

## Host capability report

`--host-info` data carries the legacy flat keys plus the QE-02 reasoned
surface: `cpu` (vendor/model/cores/threads/virtualization flag),
`memory` (total/available), `hypervisor`/`wsl` nesting detection,
`accel` (the acceleration the launcher would use), and `features` — a
map of capability rows `{available, reason?, howTo?, detail?}`. Reason
codes are machine-stable snake_case and exhaustive per row; consumers
must treat unknown codes as generically unavailable. The report never
fails: undetectable facts degrade to zero values and unavailable rows,
never to an error envelope.

## Batch operations

`--batch <op> [--dry-run] <conf...>` applies one lifecycle operation to
several VMs in a single invocation. `op` is one of `start`, `shutdown`,
`stop`, `kill`, `pause`, `resume`, `reset`, `restart` or `status`; the
confs are positional. The batch driver re-invokes the CLI once per VM
with the operation's single-VM spelling, so every per-VM invariant —
locks, machine-state transitions, journal entries, dry-run plans,
fail-closed validation — is exactly the single-VM behavior this
contract defines. Batch is orchestration, not a second engine.

Execution is sequential (deterministic journal ordering, no resource
thundering herd) and always continue-on-error: a batch means "apply to
all", and the aggregate enumerates every requested VM so nothing is
silently skipped. Exit codes: 0 when every VM succeeded, 1 when any
failed, 2 on batch-level usage errors (unknown operation, no confs).

With `--format json` the aggregate is a single `batch` envelope whose
data carries `operation`, `dryRun`, `total`, `succeeded`, `failed` and
`results[]` — one row per VM in request order with `vm` (the conf path
as given), `success`, and on failure the child envelope's first error
`code`/`message` verbatim. Children never write to the batch's stdout:
the aggregate is the only output contract. Without `--format json` the
driver prints one `OK`/`FAIL` line per VM plus a `Batch <op>: N/M
succeeded` summary.

`--dry-run` forwards to each child, so the whole batch validates
without writing: a dry batch of `start` produces per-VM boot plans —
including each one's failure reasons, lifted from the launcher stderr
into the row error — and no VM writes locks, state transitions or port
reservations.

`POST /v1/batch` is the API twin: `{"operation": ..., "vms": [...]}`
with the same write-auth rules as `/v1/vm-cmd` (403 when no token is
configured, 400 on an unknown operation, an empty list, more than 100
VMs or unsafe names). It iterates the same per-VM engine the single-VM
command endpoint proxies to and answers 200 with the same aggregate
shape — `operation`, `total`, `succeeded`, `failed` and per-VM rows
carrying `output`/`error`. Per-VM failures never abort the batch and
never change the response status: the aggregate is the report.

## Host-fit check — `vm.host-check` (--check-host)

Compares the conf requirements against the host capability probe.
Data: `conf`, `runnable` (bool — false when any row fails),
`summary` {ok, warn, fail}, `checks` rows of
{requirement, status ok|warn|fail, detail, howto}. Exit status 0 when
runnable, 1 when a blocking requirement fails or the conf is missing.

## Profile portability — `host.profile-export` / `host.profile-import`

Profile portability (QE-105). Export prints the conf-format body to
stdout (no envelope in human mode; JSON mode wraps metadata).
Import validates fail-closed — invalid profiles never reach disk.
Errors: `PROFILE_NOT_FOUND`, `PROFILE_INVALID`, `INVALID_ARGS`.

## Profile drift — `vm.profile-diff` / `vm.profile-restore`

Diff data: `profile`, `drifted` (count), `rows` of {key, kind
override|match|conf-only|profile-default, conf, profile}. Always rc 0
when the comparison runs — drift is legitimate customization, the data
carries it. Errors: `NO_PROFILE` (no profile registered or unresolvable).

Restore: removes drifted keys so profile defaults apply. Honors
--dry-run (registered in the QE-021 support table); idempotent — a
second run restores nothing and succeeds. Data: `restored` key list.

## Disk audit — `host.disk-audit`

Data: `brokenBacking` rows {image, backing, vm}, `orphans` paths,
`shared` rows {path, vms}, `disks` rows {path, format, virtualSize,
actualSize, vms, compactionCandidate, error}, `totals`. All arrays are
never null. rc 1 when broken chains or unreadable images exist.

## Guest agent state — `guest.agentState` in vm.status

QE-361/362 closed vocabulary, always present in the vm.status JSON
data.guest object: `off` (VM not running — nothing to fix), `active`
(agent answers), `absent` (running VM, channel present, no answer —
install/start qemu-guest-agent), `no-channel` (launched without the
agent channel), `unknown` (paused/transitional — undecidable; probing
is skipped so --status never stalls). The legacy `agent` boolean and
ipv4/ipv6/agentVersion keys ride along only when the probe answers.

## Snapshot restore protocol — vm.snapshot-apply / vm.snapshot-verify

Apply paths refuse switching onto a broken backing chain (pre-verify),
mutate the conf atomically, and re-read the post-state — `verified:
true` in the envelope. Verify detects interrupted-restore debris:
missing/unreadable/broken conf tip (rc 1, with the intact branches
that recover the VM), unregistered active overlays (registration
auto-recovered from the qcow2 backing pointer), and orphan image
files (informational — deletion is the user's call).

## Port forwards — `vm.port-forward-list/add/remove` / `vm.check-ports`

Rules are `host:guest[/tcp|/udp]` (bare = both, QE-264). add/remove
mutate the conf atomically and style-preservingly; errors:
INVALID_ARGS (bad rule), RULE_CONFLICT (overlap or missing on
remove), MALFORMED_RULES (conf carries tokens the launcher ignores).
Both honor --dry-run via the QE-021 registry.

check-ports is read-only. Findings carry severity (error|warn), kind
(inert-network|malformed|self-collision|cross-vm-collision|
host-occupied), rule, detail, remedy. rc 1 when any error-severity
finding exists; cross-VM collisions are warn (both VMs stopped is a
legal state). Occupation is not probed while the VM runs — it
legitimately holds its own binds.

## Port range reservations — `ports.reserve-range` / `ports.release-range`

Ranges are pidless and persistent (unlike per-port reservations,
which die with their owner). Overlapping intervals are rejected
(RANGE_TAKEN); release needs the exact lo-hi pair (RANGE_NOT_FOUND).
`list` grows a `ranges` array; `find` never returns a reserved port;
launch-time allocation (run and plan modes) skips reserved intervals.

## Secondary disks — `vm.create-disk` / `vm.attach-disk` / `vm.detach-disk`

QE-174/188: the `extra_disks` lifecycle. create-disk takes
`name:size[:format]` — a bare filename (no slashes, no spaces; they
would break the space-separated conf grammar), a size with the
qemu-img suffix (K/M/G/T), and qcow2|raw|vmdk|vdi|vhdx format
(the launcher's own vocabulary)
(default qcow2). The image lands in the canonical VM dir (the
vmdir() resolution launch itself uses). Errors: INVALID_ARGS (bad
spec), ALREADY_EXISTS (overwrite refused), QEMU_IMG_FAILED,
NO_QEMU_IMG.

attach-disk takes `path[:format]` — an existing image (validated
parseable via qemu-img info unless it is a remote URI, which the
launcher itself probes at boot), appends it to extra_disks
preserving conf style, and rejects attaching the VM's own disk_img
(opening the image twice corrupts it) or duplicates (RULE_CONFLICT).
detach-disk matches by path part — `data.qcow2` also detaches
`data.qcow2:raw` — removes the entry, and always keeps the image
file (deletion is the user's call). Both honor --dry-run and emit
`conf`, `key`, `resulting` in the envelope.

## Lifecycle hooks — conf keys hook_pre/post_start, hook_pre/post_stop (QE-438)

No CLI surface: hooks are conf keys documented in quickemu_conf(5).
pre_start is fail-closed (aborts the launch, error names the
QE_NO_HOOKS escape hatch); everything else is warn-only. pre_stop
fires only on user-initiated stop paths (--stop/--kill/--shutdown/
--powerdown); post_stop fires in the reaper for every real process
death, however caused, exactly once per stop (the ownership guard
suppresses it when a relaunch already owns the dir). Hooks never run
in plan mode or under --dry-run; QE_NO_HOOKS=<non-empty> disables
them everywhere. hook_timeout (seconds, default 30) caps execution.
