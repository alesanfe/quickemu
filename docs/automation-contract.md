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
| `run.started`        | fresh run begins                  | `profile`, `os`, `release`, `provider`, `steps[]`, `reuse` |
| `run.resumed`        | resume begins                     | `profile`, `fromStep`, `steps[]` |
| `plan.resolved`      | VM conf resolved                  | `conf`, `sshPort`, `steps[]` |
| `step.started`       | step begins                       | `step`, `index`, `total` |
| `step.progress`      | mid-step heartbeat                | `step`, `message`, optional `screenshot` (artifact-relative filename) |
| `step.completed`     | step ok                           | `step`, `index`, `total`, `progress` (0–1) |
| `step.failed`        | step error                        | `step`, `index`, `total`, `error` |
| `provision.command`  | per `[[provision.commands]]`      | `name`, `rc`, `output` (tail) |
| `verify.result`      | per `[[verify]]` check            | `name`, `pass`, `rc`, `output` (tail) |
| `run.diagnostics`    | before `run.failed` on install errors | `reason`, `phase`, `serial{path,tail,truncated}`, `seed{path,tail,truncated}`, `screenshots[]{path,capturedAt}`, `errors[]` |
| `artifacts`          | after seal (complete) or on failure (partial, `sealed:false`) | `directory`, `sealed`, `files[]{path,type,size,sha256?}` |
| `run.completed`      | run sealed successfully           | `vm`, `dir`, `artifacts` |
| `run.failed`         | terminal failure                  | `code`, `error`/`message`, `phase`, `recoverable`, `resumable`, `diagnosticsAvailable` |
| `warning`            | non-fatal anomaly                 | `code`, `message` |

Artifact `type` vocabulary (AUT-EVI-002): `event-log`, `serial-log`,
`http-log`, `summary`, `checksums`, `screenshot`, `state`, `profile`,
`plan`, `command-output`, `unknown`. Renderers must accept `unknown`.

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
  sshPort, completedIndex, status, resumable, external}`. `opId` is
  present once the runner registered its ops-journal entry (empty for
  pre-journal state files and for runs that died before `launch`).
  Corrupt `state.json` files are skipped, never fatal.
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
