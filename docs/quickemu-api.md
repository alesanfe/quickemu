# quickemu-api — HTTP/unix-socket API

`quickemu-api` exposes quickemu state over a versioned JSON HTTP API
for third-party integrations (dashboards, CI, orchestration). The read
surface is unauthenticated on loopback; mutations are always gated.

## Running

```bash
quickemu-api [--listen ADDR] [--data-dir DIR]
             [--token TOKEN]... [--token-file PATH]
             [--insecure-allow-exposed]
```

| Flag | Default | Meaning |
|---|---|---|
| `--listen` / `--unix` | `127.0.0.1:8490` | `host:port` for TCP, or an absolute path for a unix socket |
| `--data-dir` | cwd | directory scanned for `*.conf` / `*.toml` VMs |
| `--token` | — | bearer token; repeatable so old+new overlap during rotation |
| `--token-file` | — | reads the token from a file (must be mode ≤ 0600) |
| `--insecure-allow-exposed` | off | allow a non-loopback bind **without** a token — refused otherwise |

Rules:

- Tokens shorter than 16 chars are rejected at startup.
- Binding to anything other than loopback/unix without a token exits
  with an error; loopback + unix socket is the safe default.
- Auth is `Authorization: Bearer <token>` on every `/v1/*` route and
  `/metrics`. `/v1/health` is the only unauthenticated route.
- Mutations (`POST /v1/vm-cmd/…`) additionally require a token to be
  *configured*: with none set the endpoint answers
  `403 WRITE_DISABLED` even on loopback.

## Envelope

Every response is JSON. Success payloads live under `data`; failures
under `errors[]` with a machine-readable `code`. Endpoints migrated to
the QE-080 canonical envelope also carry top-level `ok` and a singular
`error` object while retaining `errors[]` for compatibility:

```json
{"data": { ... }}
{"ok": false, "error": {"code": "INVALID_ARGUMENT", "message": "..."},
 "errors": [{"code": "INVALID_ARGUMENT", "message": "..."}]}
```

Observed codes: `INVALID_ARGUMENT`, `NOT_FOUND`, `UNAUTHORIZED`,
`METHOD`, `WRITE_DISABLED`, `INTERNAL`.

## Endpoints

| Method & path | Auth | Description |
|---|---|---|
| `GET /v1/health` | no | Liveness: `{"data":{"ok":true}}` |
| `GET /v1/vms` | yes | List of VMs discovered in `--data-dir`; queryable/filterable (below) |
| `GET /v1/vm/{name}/state` | yes | Live state of one VM, with the unified `health` rollup (QE-084) |
| `GET /v1/vm/{name}/ops` | yes | Operation journal entries for the VM; `limit`/`offset` pagination |
| `GET /v1/vm/{name}/stats` | yes | Per-VM stats (QE-083 shape) |
| `GET /v1/vm/{name}/events?since=N` | yes | JSONL event log; `since` resumes a cursor |
| `GET /v1/stats` | yes | Host-side structured stats incl. the `vms_health` fleet aggregate |
| `GET /v1/ops` | yes | Cross-VM operation journal; `limit`/`offset` pagination |
| `GET /v1/ops/{id}` | yes | One operation record |
| `DELETE /v1/ops/{id}` | yes | Cancel the operation (uniform cancellation: SIGTERM to the registered worker, rollback of partial output, journal confirmed `cancelled`); 409 when already terminal |
| `GET /v1/capabilities` | yes | Endpoint list + schema info for feature detection |
| `POST /v1/vm-cmd/{name}` | token | Run a whitelisted mutating op (below) |
| `POST /v1/batch` | token | Apply one whitelisted op to several VMs (below) |
| `GET /v1/openapi.json` | yes | OpenAPI 3.0 specification of this API (embedded, byte-identical to the repo copy) |
| `GET /metrics` | yes | Prometheus text scrape |

`{name}` is a VM name (the `.conf` basename). Path-traversal and glob
metacharacters are rejected with `INVALID_ARGUMENT`.

### Pagination and VM filters

`limit` and `offset` paginate large result sets. `limit` must be an
integer from 1 to 1000; `offset` must be a non-negative integer. Invalid
values return `400 INVALID_ARGUMENT`. `offset` may be used alone; the
metadata then echoes `limit: 0` to mean no explicit page-size cap.
Pagination metadata counts the filtered rows before the page window:

```json
{
  "pagination": {
    "total": 137,
    "offset": 20,
    "limit": 20,
    "returned": 20,
    "hasMore": true
  }
}
```

`GET /v1/ops` and `GET /v1/vm/{name}/ops` keep their legacy response
shape when no pagination key is present. With `limit` or `offset`, the
same `operations` array is accompanied by `pagination`.

`GET /v1/vms` is backwards-compatible in the same way: a query-less
request returns the raw registry object. A request using any documented
query key returns normalized rows instead:

```json
{
  "data": {
    "vms": [{"name": "alpine", "state": "running", "guest_os": "linux", "location": "/vms/alpine"}],
    "pagination": {"total": 1, "offset": 0, "limit": 20, "returned": 1, "hasMore": false},
    "filters": {"state": ["running"], "os": [], "location": ""}
  }
}
```

Supported VM filters:

| Query key | Semantics |
|---|---|
| `state` | exact state, case-insensitive; repeat or comma-separate values for OR |
| `os` / `guest_os` | exact guest OS family, case-insensitive; repeat or comma-separate values for OR |
| `location` | case-insensitive filesystem-location fragment |

Different filter dimensions combine with AND; multiple values inside one
dimension combine with OR. `os` and `guest_os` are aliases of the same
guest-OS dimension, so values supplied through either key join that OR set.
`total` is the number of rows after filtering
and before pagination. `/v1/capabilities` advertises these keys under
`data.queries`.

The normalized row view is the API's merged disk+registry inventory, so
it can include disk-only VMs that the legacy registry response omits.
Rows preserve distinct instances even when two pools use the same VM
name: `key` and `location` disambiguate them. Inventory rows are ordered
by `name`, `location` and `key`; cross-VM operation rows are ordered by
`startedAt`, `operationId` and journal path, while per-VM operation rows keep
lexical journal filename order. That stable ordering is part of the pagination
contract.

### Unified health rollup (QE-084)

Per-VM state responses and CLI `vm.status` envelopes carry a `health`
field, and `/v1/stats` aggregates the fleet under `vms_health`. The
vocabulary is closed — consumers switch on these four values only,
never on the lifecycle-state list:

| Value | Meaning |
|---|---|
| `ok` | Evidence coherent with the recorded state — nothing needs attention (covers deliberately-inactive states like stopped/archived) |
| `broken` | Contradictory evidence needing intervention: stale pidfile debris, crash landings, error records |
| `transitional` | Mid-transition — the next poll decides |
| `unknown` | Unrecognized or undecidable state — the forward-compatible default, so newer state words never read as healthy |

The mapping lives in `qelib.HealthForState` — the single source both
the CLI and this API consume, so the two surfaces cannot drift.

### Client compatibility negotiation (QE-023/024)

Clients MUST negotiate on `GET /v1/capabilities`, never on version-string
parsing. The negotiation rules:

1. **Envelope shape**: compare `data.schemaVersion` for equality against
   the version the client was built for. A mismatch means the envelope
   contract itself changed — the client must refuse rather than guess.
   The same const lives in `schemas/v1/response.schema.json` and a drift
   test pins them together.
2. **Surface**: treat `data.endpoints` and `data.commands` as the
   authoritative inventory — an absent endpoint or command is a feature
   the server does not have, and the client must degrade (hide the
   affordance), not error. Members of `data.experimental` may change
   shape without a schema bump.
3. **Query capabilities**: `data.queries` names the pagination keys and
   VM filter dimensions the server honors; clients MUST NOT send
   undocumented query keys and expect them to apply.
4. **Version strings**: `data.backend` (`quickemu-api/<semver>`) is
   informational. Semver comparison is a last resort for era-dependent
   behavior the capability lists cannot express — never the primary
   mechanism.
5. **Machine-readable contract**: `GET /v1/openapi.json` serves the
   OpenAPI document byte-identical to the repository copy; clients can
   pin its hash in CI to detect contract drift across upgrades.

### Mutations — POST /v1/vm-cmd/{name}

The VM is carried in the JSON body (`{name}` in the path is accepted
for readability but the body wins):

```json
{"vm": "alpine", "cmd": "start"}
```

Allowed `cmd` values — anything else is `INVALID_ARGUMENT`:

`start`, `stop`, `shutdown`, `pause`, `resume`, `kill`, `reset`

The response is always `200` with `{"data":{"output":…,"error":…}}`;
`error` is empty on success. When no token is configured the endpoint
answers `403 {"errors":[{"code":"WRITE_DISABLED"}]}` — a remote caller
cannot mutate an unauthenticated daemon.

Mutations are proxied to the quickemu CLI, which enforces locks,
delete plans and the state machine — the API never writes state
directly.

### Batch mutations — POST /v1/batch

The batch twin of the per-VM command endpoint:

```json
{"operation": "start", "vms": ["alpine", "debian"]}
```

`operation` is one of the same whitelisted verbs (`start`, `stop`,
`shutdown`, `pause`, `resume`, `kill`, `reset`); anything else, an
empty list, more than 100 VMs or an unsafe name is `INVALID_ARGUMENT`.
The same write-auth rules apply: `403 WRITE_DISABLED` when no token is
configured.

Execution is sequential and always continue-on-error: every VM runs
through the same per-VM engine the single-VM endpoint proxies to, and
the answer is always `200` with the aggregate report — per-VM failures
are data, never an abort:

```json
{"data":{"operation":"start","total":2,"succeeded":1,"failed":1,
 "results":[{"vm":"alpine","output":"…"},
            {"vm":"debian","output":"…","error":"…"}]}}
```

## Examples

```bash
# unix socket, loopback, no token (read-only is safe there)
quickemu-api --unix /run/user/1000/quickemu-api.sock &
curl --unix-socket /run/user/1000/quickemu-api.sock \
     http://localhost/v1/vms

# TCP with token; start a VM remotely
quickemu-api --listen 0.0.0.0:8490 --token-file /etc/qe/token &
curl -H "Authorization: Bearer $TOKEN" \
     -X POST http://host:8490/v1/vm-cmd/alpine \
     -d '{"vm":"alpine","cmd":"start"}'

# journal tail
curl -H "Authorization: Bearer $TOKEN" \
     'http://127.0.0.1:8490/v1/vm/alpine/events?since=0'
```

## Design notes

- ADR 0013 (`docs/adr/0013-api-auth.md`) covers the auth model:
  read-only without a token on local binds, token-required mutations.
- The server sets bounded header/read timeouts on TCP binds.
- `GET /v1/capabilities` is the feature-detection endpoint — call it
  first rather than assuming an endpoint exists.
- `GET /v1/openapi.json` serves the machine-readable contract (QE-025).
  The canonical copy lives at `tools/quickemu-api/openapi.json` in the
  repository; drift tests pin it against the live mux in both directions
  (declared paths must route, advertised endpoints must be documented,
  mutation enums must match the `safeCmds` whitelist).
