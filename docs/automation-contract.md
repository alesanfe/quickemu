# quickprovision JSONL event contract

`quickprovision run|resume` streams one JSON object per line on stdout
and mirrors the same records into `<artifacts>/events.jsonl`. This
document is the versioned contract GUI/CI consumers code against
(AUT-CON-003).

## Envelope

Every record carries:

| field    | type   | notes                                        |
|----------|--------|----------------------------------------------|
| `seq`    | int    | per-run, monotonically increasing; `0` is the protocol handshake |
| `ts`     | string | UTC `YYYY-MM-DDTHH:MM:SSZ`                   |
| `event`  | string | event type (catalog below)                   |
| `run`    | string | run id (`YYYYMMDD-HHMMSS-xxxxxxxx`)          |
| `vm`     | string | VM name; empty until `plan.resolved`         |
| `data`   | object | event-specific payload; may be `null`        |

Consumers MUST ignore unknown `event` types and unknown `data` keys —
the contract grows by addition only.

## Protocol handshake (contract v1)

The first record of every stream:

```json
{"seq":0,"ts":"…","event":"protocol","run":"…","vm":"…",
 "data":{"name":"quickprovision-jsonl","version":1,
         "producerVersion":"5.0.0"}}
```

- `version` is the **contract** version, not the app version.
- Missing `protocol` ⇒ legacy stream (treat as v0).
- Same major + higher minor ⇒ compatible; higher major ⇒ warn, keep
  consuming known events.
- On `resume` the stdout stream re-opens with a fresh `protocol`
  record; `events.jsonl` keeps only the original one (seq continues).

## Event catalog

| event                | when                              | key `data` fields |
|----------------------|-----------------------------------|-------------------|
| `protocol`           | stream open                       | `name`, `version`, `producerVersion` |
| `run.started`        | fresh run begins                  | `profile`, `os`, `release`, `provider`, `steps[]`, `reuse`, `profileHash`, `origin`; `mode:"reconfigure"` + `targetRun` on reconfigure streams |
| `run.resumed`        | resume begins                     | `profile`, `fromStep`, `steps[]`, `profileHash`, `origin` |
| `plan.resolved`      | VM conf resolved                  | `conf`, `sshPort`, `steps[]`, `vmDir`, `opId` (empty for fresh downloads until `acquire-image`) |
| `run.identity`       | ops-journal identity known        | `vmDir`, `opId` — emitted by `acquire-image` for fresh downloads and by `run.resumed` flows; consumers may poll `quickprovision status --vmdir <vmDir> --id <opId>` from this point on |
| `step.started`       | step begins                       | `step`, `index`, `total` |
| `step.progress`      | mid-step heartbeat                | `step`, `message`, optional `screenshot` (artifact-relative filename) |
| `step.completed`     | step ok                           | `step`, `index`, `total`, `progress` (0–1) |
| `step.failed`        | step error                        | `step`, `index`, `total`, `error` |
| `provision.file`     | per `[[provision.files]]` transfer | `destination`, `index`, `total`, `status` (`started`/`completed`/`failed`), `bytes`, `sha256`, `mode`, `owner`, `error` |
| `provision.command`  | per `[[provision.commands]]`, lifecycle | `name`, `status` (`started`/`completed`/`failed`), `index`, `total`, `as`, `rc`, `durationMs`, `output` (tail), `truncated`, `error` |
| `verify.result`      | per `[[verify]]` check            | `name`, `status`, `pass`, `rc`, `expected`, `matched`, `severity`, `type`, `blockedBy`, `attempts`, `durationMs`, `index`, `total`, `output` (tail); manual checks also carry `instructions` |
| `verify.summary`     | after all checks resolve          | `total`, `counts` (per status), `failed[]`, `warned[]` |
| `run.diagnostics`    | before `run.failed` on install errors | `reason`, `phase`, `serial{path,tail,truncated}`, `seed{path,tail,truncated}`, `screenshots[]{path,capturedAt}`, `errors[]` |
| `artifacts`          | after seal (complete) or on failure (partial, `sealed:false`) | `directory`, `sealed`, `files[]{path,type,size,sha256?}` |
| `run.completed`      | run sealed successfully           | `vm`, `dir`, `artifacts` |
| `run.failed`         | terminal failure                  | `code`, `error`/`message`, `phase`, `recoverable`, `resumable`, `diagnosticsAvailable` |
| `warning`            | non-fatal anomaly                 | `code`, `message` |

Artifact `type` vocabulary (AUT-EVI-002): `event-log`, `serial-log`,
`http-log`, `summary`, `checksums`, `screenshot`, `state`, `profile`,
`plan`, `command-output`, `unknown`. Renderers must accept `unknown`.

`verify.result`: `pass` is `rc==0 && matched`; `matched` is false only
when `expect` was set and the output lacked it — consumers can tell
"command failed" from "output didn't contain the expectation" without
parsing `output`. `status` is the structured verdict: `passed`,
`failed`, `timedOut` (deadline hit after all retries), `blocked`
(a `needs` dependency did not pass — never executed), or
`needsManualReview` (`type = "manual"` — a human review point; its
`run` text is carried as `instructions`, it never executes and never
fails the run, though dependents of it stay `blocked`), or
`notApplicable` (`platforms` didn't match the guest — never
executed, dependents stay `blocked`). `severity` is `required`
(failure fails the run), `warning`, or `info` (reported only).
`type` is `command` (default), `service`, `file`, `port`, `http`,
`manual`, or `metric` — metric checks read one number from the guest
(`metric`: cpu-count, mem-total-mb, mem-avail-mb, disk-free-pct,
inode-free-pct, load1) and compare it with `op`/`value`; `expected`
carries the `"op value"` threshold. Checks run in dependency order with at most four
concurrent SSH sessions; `verify-results.json` in the artifacts dir
persists one evidence row per check for post-run review. `provision.file` and `provision.command` each emit
one `started` record followed by exactly one `completed` or `failed`
per entry, keyed by `destination`/`name` — consumers fold lifecycle
records onto the same row (AUT-CMD-004). Legacy producers that emit a
single rc-only `provision.command` record remain valid: absence of
`status` means a one-shot completion.

`warning` codes include `SOURCE_CHANGED` (AUT-FILE-004): every
`provision.files[]` source is fingerprinted (`size:sha256`) when the
run starts, and again at transfer time — a mismatch means the host
file was swapped or edited during the install, and the *current*
bytes are uploaded. `plan` exposes the same fingerprints under
`provisionFiles[]` (`destination`, `bytes`, `sha256`, or `error`)
so a reviewer can compare what was planned against what was sent.
`step.progress` may carry `screenshot` (AUT-EVI-007): the
artifact-relative filename of the latest QMP screendump, emitted
when `captureScreen` succeeds during `await-install`.

## `run.failed` codes

`KEYPAIR`, `PORTS`, `CANCELLED`, `STEP_FAILED`, `INSTALL_TIMEOUT`,
`RESUME`, `NO_PROVIDER`, `BAD_ARGS`, `BAD_PROFILE`, `OP_LOOKUP`,
`OP_CANCEL`, `RECONFIGURE`, `RECONFIGURE_LIVE`, `NO_CREDENTIALS`,
`EXIT_<rc>` (stream died without a terminal event).

`phase` names the step that was dispatching; `resumable` is true only
for `STEP_FAILED` (state.json holds a valid `completedIndex`).

## Run discovery, status and integrity

Three read-only subcommands complement the event stream — all safe to
call while a run is live:

- `quickprovision list --vmdir <vmDir>` → JSON array of
  `runSummary{runId, profile, workdir, vmDir, artifactsDir, opId?,
  origin?, profileHash?, sshPort, completedIndex, status, resumable,
  external, currentStep?, lastError?, createdAt?, updatedAt?}`.
  `currentStep`/`lastError` carry the in-flight step id and the error
  that failed the run (AUT-STA-003); `createdAt`/`updatedAt` are the
  RFC3339 lifecycle timestamps (AUT-RUN-003). `opId` is present once
  the runner registered its
  ops-journal entry (empty for pre-journal state files and for runs
  that died before `launch`). `origin` is the launcher's declared
  `QUICKPROVISION_ORIGIN` (`gui`, `cli`, `batch`, … — empty when the
  launcher didn't set it); `profileHash` is the sha256 of the profile
  file at run start. Both also appear in `run.started`/`run.resumed`
  and `state.json`. Corrupt `state.json` files are skipped, never
  fatal.
- `quickprovision status --vmdir <vmDir> --id <opId>` → the ops
  journal verdict (`state`, `progress`, `type`, `vm`, `message`,
  `code`) — the engine's authority on liveness, independent of any
  live stdout stream. This is how a GUI answers "is this external
  run still alive?" after a restart (AUT-STA-004).
- `quickprovision verify-artifacts --dir <artDir>` →
  `{dir, checked, ok, bad, results[]{path,status}}` with
  `status ∈ ok|missing|mismatch|invalid-path`. Re-hashes every file
  listed in `SHA256SUMS`; exit 1 when `bad > 0` or the manifest is
  missing (`NO_MANIFEST` envelope). Manifest paths containing `/` or
  `..` are rejected as `invalid-path` — a tampered manifest cannot
  point the checker outside the artifact dir (AUT-SEC-003).

`state.json` (inside each run's artifacts dir) persists `runId`,
`profile`, `workdir`, `sshPort`, `opId?`, `completedIndex`,
`currentStep?`, `lastError?`, `status` (`running|failed|completed`)
and the `createdAt`/`updatedAt` timestamps — rewritten after every
step, so it is the resume checkpoint AND the discovery record.

## `reconfigure` — re-apply provisioning to an installed guest

`quickprovision reconfigure --profile <file.toml> --vmdir <dir>
[--run <runId>]` re-runs only the `provision` + `verify` steps over
SSH against the guest described by the VM dir's newest **completed**
run state (AUT-MID-002/003). It is an action on an existing install,
not a pipeline run: no `state.json`, no ops-journal entry, so
`list`/`resume` never surface it; evidence lands in
`.quickprovision/reconf-<runId>/` (`events.jsonl`, `SHA256SUMS`,
`artifacts` manifest with `sealed:true`).

- Guest power state is probed once up front: reachable →
  `[provision, verify]`; powered off → `[launch, wait-ssh, provision,
  verify]` (the conf's `port_forwards` still map the run's sshPort);
  mid-boot → `[wait-ssh, provision, verify]`. The VM is left running.
- Auth comes from the profile (`identity.ssh_key_file` and/or
  `password`/`password_env`) — the ephemeral run key is deleted at
  `seal` and never reused. No credentials ⇒ `NO_CREDENTIALS`.
- `--run` pins an exact runId; without it the newest completed state
  wins. Unfinished targets and live sibling runs refuse with
  `RECONFIGURE`/`RECONFIGURE_LIVE`.
- `run.started` carries `mode:"reconfigure"` and `targetRun` so
  consumers can badge the stream; `steps[]` reflects the boot
  decision above.

## Compatibility matrix

| quickgui \ quickprovision | legacy (no protocol) | v1 |
|---------------------------|----------------------|----|
| current                   | works, v0 assumed    | full contract |
| older                     | works                | ignores new events, keeps folding known ones |

## Extension policy

- New event types: minor bump, consumers must ignore unknown types.
- New `data` keys on existing events: no bump needed.
- Renames/removals/semantic changes: major bump; producers keep
  emitting the old shape for one minor window where feasible.
