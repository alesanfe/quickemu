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
| `run.started`        | fresh run begins                  | `profile`, `os`, `release`, `provider`, `steps[]`, `reuse`, `profileHash`, `origin` |
| `run.resumed`        | resume begins                     | `profile`, `fromStep`, `steps[]`, `profileHash`, `origin` |
| `plan.resolved`      | VM conf resolved                  | `conf`, `sshPort`, `steps[]`, `vmDir`, `opId` (empty for fresh downloads until `acquire-image`) |
| `run.identity`       | ops-journal identity known        | `vmDir`, `opId` — emitted by `acquire-image` for fresh downloads and by `run.resumed` flows; consumers may poll `quickprovision status --vmdir <vmDir> --id <opId>` from this point on |
| `step.started`       | step begins                       | `step`, `index`, `total` |
| `step.progress`      | mid-step heartbeat                | `step`, `message`, optional `screenshot` (artifact-relative filename) |
| `step.completed`     | step ok                           | `step`, `index`, `total`, `progress` (0–1) |
| `step.failed`        | step error                        | `step`, `index`, `total`, `error` |
| `provision.file`     | per `[[provision.files]]` transfer | `destination`, `index`, `total`, `status` (`started`/`completed`/`failed`), `bytes`, `sha256`, `mode`, `owner`, `error` |
| `provision.command`  | per `[[provision.commands]]`      | `name`, `rc`, `as`, `index`, `total`, `durationMs`, `output` (tail), `truncated` |
| `verify.result`      | per `[[verify]]` check            | `name`, `pass`, `rc`, `expected`, `matched`, `index`, `total`, `output` (tail) |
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
parsing `output`. `provision.file` emits one `started` record followed
by exactly one `completed` or `failed` per file; `provision.command`
is a single record per command (rc + output tail).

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
`OP_CANCEL`, `EXIT_<rc>` (stream died without a terminal event).

`phase` names the step that was dispatching; `resumable` is true only
for `STEP_FAILED` (state.json holds a valid `completedIndex`).

## Run discovery, status and integrity

Three read-only subcommands complement the event stream — all safe to
call while a run is live:

- `quickprovision list --vmdir <vmDir>` → JSON array of
  `runSummary{runId, profile, workdir, vmDir, artifactsDir, opId?,
  origin?, profileHash?, sshPort, completedIndex, status, resumable,
  external}`. `opId` is present once the runner registered its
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
`profile`, `workdir`, `sshPort`, `opId?`, `completedIndex` and
`status` (`running|failed|completed`) — rewritten after every step,
so it is the resume checkpoint AND the discovery record.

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
