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
| `level`  | string | derived severity: `error` (`*.failed`), `warn` (`warning`, `verify.repair*`), else `info` |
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
| `step.completed`     | step ok                           | `step`, `index`, `total`, `progress` (0–1), `durationMs` |
| `step.failed`        | step error                        | `step`, `index`, `total`, `durationMs`, `error` |
| `provision.file`     | per `[[provision.files]]` transfer | `destination`, `index`, `total`, `status` (`started`/`completed`/`failed`), `bytes`, `sha256`, `mode`, `owner`, `error` |
| `provision.command`  | per `[[provision.commands]]`, lifecycle | `name`, `status` (`started`/`completed`/`failed`/`rebooting`/`notApplicable`), `index`, `total`, `as`, `rc`, `durationMs`, `output` (tail), `truncated`, `error` |
| `provision.skip`     | provision item the dialect cannot apply | `section` (`packages`/`sysctl`/`files`/`commands`/`env`/`identity`/`locale`), `item`, `detail` (`mode`/`owner`/`as`/`env`), `reason`, `items`, `dialect` — mirrored into `provision-results.json` |
| `provision.scrub`    | per `finalize.scrub` guest-wipe item  | `item`, `status` (`done`/`partial`), `output` (tail) |
| `verify.result`      | per `[[verify]]` check            | `name`, `status`, `pass`, `rc`, `expected`, `matched`, `severity`, `type`, `blockedBy`, `attempts`, `durationMs`, `index`, `total`, `output` (tail), `repaired`, `repairPending`, `repairLevel`, `rebootRequired`, `postRepairOf`; manual checks also carry `instructions` |
| `verify.repair`      | per repair action or gated repair | `name`, `status` (`running`/`ok`/`failed`/`skipped`/`pending-approval`/`manual-required`), `action` (`package-install`/`command`), `package`, `rc`, `output`, plus the declared `level`, `repairId`, `risk`, `flags`, `command`, `packages`, `rollback`, `postRepairChecks` when gated |
| `verify.summary`     | after all checks resolve          | `total`, `counts` (per status), `failed[]`, `warned[]` |
| `run.diagnostics`    | before `run.failed` on install errors | `reason`, `phase`, `serial{path,tail,truncated}`, `seed{path,tail,truncated}`, `screenshots[]{path,capturedAt}`, `errors[]` |
| `artifacts`          | after seal (complete) or on failure (partial, `sealed:false`) | `directory`, `sealed`, `files[]{path,type,size,sha256?}` |
| `run.completed`      | run sealed successfully           | `vm`, `dir`, `artifacts` |
| `run.failed`         | terminal failure                  | `code`, `error`/`message`, `phase`, `recoverable`, `resumable`, `diagnosticsAvailable` |
| `warning`            | non-fatal anomaly                 | `code`, `message` |

Artifact `type` vocabulary (AUT-EVI-002): `event-log`, `serial-log`,
`http-log`, `summary`, `test-report`, `checksums`, `screenshot`,
`state`, `profile`, `plan`, `command-output`, `unknown`. Renderers
must accept `unknown`.

`verify.result`: `pass` is `rc==0 && matched`; `matched` is false only
when `expect` was set and the output lacked it — consumers can tell
"command failed" from "output didn't contain the expectation" without
parsing `output`. `expect` substring-matches by default (probe output
carries noise); `match_exact = true` pins exact equality against the
trimmed output instead — the right semantics for identity values
(a substring `void` must never greenlight a guest still running as
`void-live`). `status` is the structured verdict: `passed`,
`failed`, `timedOut` (deadline hit after all retries), `blocked`
(a `needs` dependency did not pass — never executed), or
`needsManualReview` (`type = "manual"` — a human review point; its
`run` text is carried as `instructions`, it never executes and never
fails the run, though dependents of it stay `blocked`), or
`notApplicable` (`platforms` didn't match the guest — never
executed, dependents stay `blocked`). `severity` is `required`
(failure fails the run), `warning`, or `info` (reported only).

`phase` selects when a check runs: `"install"` (the default; the
normal post-provision pass) or `"post-reboot"` (deferred until after
a controlled guest reboot — reboot-persistence evidence). Install
checks may never `needs` a post-reboot check (validation rejects the
cycle); post-reboot checks may `needs` install checks freely. When a
profile contains any post-reboot check, `run`/`resume` schedule
`shutdown-installed` → `wait-ssh-down` → `launch-installed` →
`wait-ssh` between the install verify pass and a second verify pass
that executes only the deferred checks — the run only completes when
persistence evidence exists. `reconfigure` honours the same split.

`type` is `command` (default), `service`, `file`, `port`, `http`,
`manual`, `package`, `process`, `binary`, `mount`, `listener`, `dns`,
`version`, `log`, `sysctl`, `metric`, or the host-side set
`tcp`/`banner`/`tls`/`qmp`/`qmp-probe`/`proc`/`snapshot`/`manifest` —
metric checks read one
number from the guest (`metric`: cpu-count, mem-total-mb,
mem-avail-mb, disk-free-pct, inode-free-pct, disk-free-mb, load1,
load5, load15, mem-psi) and compare it
with `op`/`value`; `expected` carries the `"op value"` threshold.
`package` probes cross-distro presence (`package` field; `expect`
pins a version substring); `process` matches `pgrep -f <process>`;
`binary` is the presence atom — `command -v <bin>` and nothing else,
self-repairing through `repair_packages` (defaults to `bin` itself).
The remaining atoms each ask one question: `mount` — is a filesystem
mounted AT `path` (findmnt/`mount`/`/proc/mounts`); `listener` — is a
socket LISTENing locally on `port` (`ss`/`netstat`; distinct from
`port`, which *connects*); `dns` — does `host` resolve through the
guest's resolver and PRINT the first answer (`getent`/`dig` answer
probes first, `nslookup`/`host`/`drill` as rc-only last resorts;
`record` selects a typed dig/drill query — A|AAAA|PTR|TXT|MX|… —
and `expect` pins a substring of the resolved answer);
`version` — is the first dotted-version token of
`<bin> --version` ordered `op` vs `expect` (component-wise compare);
`log` — does the journal hold *zero* entries at-or-above `state`
severity (default `err`) in the last `value` seconds (default 600),
optionally restricted to unit `service` (vacuous pass without
journalctl); `sysctl` — does `sysctl -n <path>` report a value
(`expect` pins the value substring).

Depth fields: `service` takes `state` = active (default) | enabled |
failed | inactive — `failed` probes explicit fault states only
(systemd `is-failed`, SMF `faulted`, rc-script status greps; a
stopped service is NOT failed) and `inactive` negates the whole
active probe. `file` takes `kind` = file (default) | dir | symlink |
any, `absent` (invert to a bare `! -e` probe), `owner`/`group`
(GNU+BSD stat names) and `sha256` (sha256sum→shasum→openssl chain).
`http` takes `expect_status`/`expect_body`/`expect_header` — any of
them switches the probe to a curl-only path that captures the status
line, body and header dump (a curl-less guest fails honestly rather
than passing blind) — plus `insecure` (`curl -k`) for self-signed
lab certs. Host-side `banner` grabs the protocol banner a TCP
service emits on connect (`host`/`port`, port 0 = 22; `expect`
matches the banner text — SSH-2.0-…, 220 FTP/SMTP). Host-side `tls`
performs a real TLS handshake and inspects the peer chain
(`host`/`port`, port 0 = 443, `servername` for SNI, `insecure` to
skip verification in labs, `value` = minimum days-to-expiry,
`expect` substring-matches the `subject=/issuer=/dns=/notAfter=/
daysLeft=/verified=` summary).

`expect` is an output-substring match — it is only legal where the
compiler emits output. On POSIX/Windows the silent (rc-only) types
`service`, `file`, `port`, `http` (without depth fields), `binary`,
`mount`, `listener`,
`process` produce no stdout, so `expect` on them is a
guaranteed-failure footgun the loader rejects at validation —
UNLESS `platforms` gates the check to `["routeros"]` alone, whose
compilers emit `:put` verdicts for those same types.

`type = "derive"` is a parametrized marker, not a check: `derive`
selects an archetype and `name` is the target. The loader expands it
in-place into the archetype's atomic stack — `tool` gives
`<name>-installed` (binary; repair_packages = `package` or `name`)
and `<name>-runnable` (`<bin> --version`, needs installed);
`service` gives `<name>-running` (service active + start-daemon
repair), `<name>-enabled` and `<name>-no-restart-loop` (NRestarts == 0);
`daemon` emits both stacks; `web-service` emits the service stack
plus `<name>-listening` (listener on `port`, default 80) and
`<name>-responds` (http on `url`, default `http://127.0.0.1:<port>/`);
`mount` (requires `path`) emits `<name>-mounted` (mount atom) and
`<name>-writable` (touch/rm probe). `bin`/`package`/`service` fields
override the probed binary/package/unit (default: `name`), and the
marker's severity/platforms/timeout_sec/needs propagate to the atoms.
Generated names collide with declared ones exactly like presets.

`type = "chain"` groups steps with **sequential** semantics: each
`[[verify.steps]]` entry is a full check (any type — including
another marker, which the fixpoint expansion unfolds). The loader
expands a chain into `<name>-<step.name>` per step (unnamed steps get
`step-N`), needs-chained to the previous step so a failed setup step
blocks downstream steps instead of reporting phantom failures.
`type = "group"` groups steps with **unordered** semantics: members
become `<name>-<step>` sharing the marker's needs and may run
concurrently — use it for independent members of one logical set
(two binaries of a toolchain, readable+writable on a device). For
both markers the `needs` list seeds members and severity/platforms/
timeout_sec/capability propagate to steps that leave them unset. When
any marker (chain, group, derive, preset) splices into multiple
checks, dependents that named it in `needs`/`post_repair_checks` are
rewritten to wait on the whole generated set — `needs = ["docker"]`
on a `derive` marker means "the docker stack finished", not a
dangling reference.

Host-side checks execute **without an SSH channel** — they measure
exactly the layers SSH depends on, so they stay honest when the guest
is down: `proc` checks the QEMU pidfile plus `kill -0` (`vm-running`),
`tcp` dials the host forward (`port`, default: the run's SSH port —
`ssh-port-open`), and `qmp` negotiates capabilities on the VM's QMP
socket then issues `guest-ping` (`guest-agent-alive` — a failed ping
means QEMU is up but no agent channel is connected). `qmp-probe`
stops after `qmp_capabilities` (`qmp-responsive` — proves the monitor
answers even when the agent is down), `snapshot` runs
`qemu-img snapshot -l` on the conf's disk (`expect` names the
snapshot; empty means any listed snapshot counts), and `manifest`
requires a sealed `manifest.json` under `<vmdir>/.quickprovision/*/`
(`installation-manifest-valid` — the install really completed).
Transport
failure is a failed check (`rc 1`), never a runner error; timeouts,
retries, severity and dependency `blocked` apply identically.

### Repair policy

A failed check carrying a repair action (`repair` command,
`repair_packages`, or a `binary` self-repair) runs it and re-checks
once — `repaired: true` on the verdict proves the fix. `repair_level`
gates that auto-run: `safe-auto` (the default) always runs;
`safe-confirm` and `privileged-confirm` run only when the level is
approved — via `automation.repair_approve` in the profile
(`["safe-confirm", "privileged-confirm"]` or `["all"]`) or the
`--repair-approve` CLI flag on `run`/`resume`/`reconfigure` —
otherwise the event reports `pending-approval` and the verdict gets
`repairPending: true` + `repairLevel`; `manual-only` never auto-runs
(`manual-required`). `repair_id` names the action stably (defaults to
the check name); `repair_risk` (low|medium|high) and `repair_flags`
(requires-reboot, creates-snapshot, changes-network,
changes-permissions) declare the blast radius for the approval UI;
`repair_rollback` declares the undo command — emitted, never run.
`repair_flags = ["requires-reboot"]` on a repair whose re-check still
fails marks the verdict `rebootRequired`. `post_repair_checks` names
earlier checks re-verified once the repair succeeds — each emits a
fresh `verify.result` carrying `postRepairOf`, and dependents that
blocked on them re-evaluate (blocked finalization is deferred until
nothing else can run).

`type = "preset"` is a marker, not a check: `name` selects a set and
the loader splices the catalogue graph in-place before validation —
`basic` expands to `vm-running → ssh-port-open → ssh-alive →`
hostname, os-detected, architecture, network-interface-up,
default-route, network-dns, clock-synchronized, disk-space,
root-filesystem-writable, failed-services, machine-id, plus
`guest-agent-alive` (qmp); `full` adds fqdn, internet-reachable,
package-repository, inode-space, cpu-count, memory-total,
virtio-drivers, journal-errors, kernel-errors, updates-pending,
reboot-required, unexpected-listening-ports and firewall-enabled.
`production` layers the transversal depth set on top of `full`:
qmp-responsive, ssh-command, sudo-access, ssh-key-installed,
ssh-key-auth, ssh-service-active, ssh-host-keys-present,
kernel-version, locale, machine-id-unique (repair: regenerate),
ssh-host-keys-distinct, cloud-init-finished, network-ipv4/ipv6,
gateway-reachable, https-connectivity, dns-reverse, root-expanded,
memory-available, swap-present, no-oom-events, boot-complete,
uptime-sane, package-index-refresh (repair: refresh indexes),
security-updates-pending, sudoers-valid, root-ssh-locked,
installation-manifest-valid and post-reboot-verify (manual) — plus
profile-derived entries: os-version (system.release), timezone
(locale.timezone), expected-disk-size (machine.disk_size),
snapshot-present (finalize.snapshot), `<svc>-enabled` +
`<svc>-no-restart-loop` per provision.services entry,
requested-packages-installed (repair: install the declared set) and
`provisioned-<basename>` per provision.files destination.
`smoke` is the minimal usable set (vm-running, ssh-port-open,
ssh-alive — the "is the box even up" gate). `certify` expands
`production` and relabels its persistence-relevant checks
(ssh-alive, machine-id-unique, ssh-host-keys-*, hostname, fqdn,
network-ip, default-route, clock-synchronized, filesystem-writable)
as `phase = "post-reboot"` plus dedicated post-reboot entries —
a certify run therefore performs the real reboot-persistence loop
instead of leaving `post-reboot-verify` informational.
Generated names collide with declared ones on purpose — redeclaring
`disk-space` beside `preset = "basic"` is a validation error, not a
shadow. Generated checks carry `platforms`: host-side probes
(vm-running, ssh-port-open, guest-agent-alive) stay unrestricted;
POSIX-generic commands (uname, touch, df, test, echo, hostname,
locale, fetch/curl/wget/ftp fallback chains, sudo|doas|root
escalation, `pkg`/`pkgin`/`pkg_add`-aware manager probes) cover
`linux`+`macos`+`freebsd`+`openbsd`+`netbsd`+`dragonflybsd`+
`illumos`; sudo-only probes (visudo) cover `linux`+`macos`;
Linux-only machinery (/etc/os-release, getent, ip, systemctl,
timedatectl, journalctl, ss, apt, /sys, /proc) is `linux`-only. On a macOS or BSD
guest the mismatched entries resolve to `notApplicable` — and checks
depending on them to `blocked` — instead of guaranteed required
failures; on Windows the whole *preset* SSH graph goes
notApplicable/blocked and only the host probes execute — though
checks a profile declares itself compile per dialect below.

`platforms` accepts the fine-grained families `linux`, `windows`,
`macos`, `freebsd`, `openbsd`, `netbsd`, `dragonflybsd`, `routeros`,
`illumos`, `haiku`. `system.os` maps to a family positively — BSDs,
BSD-derived appliances (pf/OPNsense, TrueNAS CORE, bsdrp), illumos
(OmniOS, SmartOS, OpenIndiana, Tribblix, Solaris), mikrotik-chr and
haiku are never normalised to `linux`; exotic non-POSIX codes
(reactos, freedos, plan9-family, kolibrios, templeos, …) resolve to
`unknown`, which matches no `platforms` value — gated checks skip
honestly instead of running against a guest that can't speak the
dialect.

### Guest dialects

`provision`/`verify` classify the guest shell once per run, cached:
the SSH server banner first (`OpenSSH_for_Windows` → windows,
`ROSSSH` → routeros), then a `uname -s` probe (POSIX answer → posix),
then a `/system resource print` probe (RouterOS with an unusual
banner still lands correctly), else windows. A RouterOS guest can
therefore never receive `uname`/`sudo`/`winget` — the earlier
`uname`-failure heuristic misclassified CHR as Windows.

**RouterOS** (`dialect = routeros`) provisions through its own CLI:
`identity.hostname` → `/system identity set`, `locale.timezone` →
`/system clock set time-zone-name`, `[[provision.users]]` →
idempotent `/user add`/`set` (group `read`/`write`/`full` —
`sudo`/`wheel`-ish groups → `full`) with keys pushed via `/tool
fetch` into a `.pub` and `/user ssh-keys import` (RouterOS has no
sftp/tee path — slirp's `10.0.2.2` pull is the only channel);
`provision.services` → `/ip service set disabled=no`;
`provision.files` → the same fetch pull, landed under the
destination's basename (RouterOS cannot create directories — the run
says so); `[[provision.commands]]` run as raw RouterOS syntax with
`as` reported ignored. `packages`/`sysctl` report themselves skipped
— RouterOS features are toggles, not installable units.

RouterOS `verify` compiles every typed check in the same dialect:
`service`/`package` → `/ip service|/system package print count-only`,
`file` → `/file print`/`/file get contents` + `:find`, `http` →
`/tool fetch check-certificate=no` (no CA bundle ships — the check
answers "reachable"), `metric` → `/system resource get` (cpu-count,
total/free-memory, hdd-space, cpu-load), `command` → raw CLI.
`port`/`process`/`inode-free-pct`/`file.mode` emit a literal `:error`
naming the limitation — they fail as authored severity with the
reason in evidence rather than parsing garbage.

Checks run in dependency order with at most four
concurrent SSH sessions and exponential-backoff retries
(1s doubling to a 30s cap, ±25% jitter so parallel checks do not
retry in lockstep); `verify-results.json` in the artifacts dir
persists one evidence row per check for post-run review.
Three siblings export the same evidence in other shapes:
`verify-graph.dot` renders the check dependency graph for Graphviz
or GUIs (node fill = final status, edge = `needs`),
`verify-drift.json` diffs this run's statuses against the previous
completed run of the same VM (`unchanged`/`fixed`/`regressed`/
`added`/`removed` counts plus per-check detail — `null` on the
first run), and `verify-report.json` is the versioned
(`schemaVersion: 1`) rollup of run metadata + per-check evidence +
drift — the artefact certification pipelines sign and compare.
`provision-results.json` exports the same evidence for the provision
stage — a `skips` array holding every `provision.skip` row (section,
item, ignored detail, reason, dialect), so a VM that came up thinner
than the profile promised is provable, not anecdotal. `provision.file`, `provision.command`, `provision.user` and
`provision.sysctl` each emit
one `started` record followed by exactly one `completed` or `failed`
per entry, keyed by `destination`/`name` — consumers fold lifecycle
records onto the same row (AUT-CMD-004). Legacy producers that emit a
single rc-only `provision.command` record remain valid: absence of
`status` means a one-shot completion.

`[[provision.commands]]` accepts `platforms` with the same
vocabulary and semantics as `[[verify]]` — a command whose list
excludes the detected guest family resolves to `status:
notApplicable` and never executes, so a bash one-liner can never
reach a PowerShell/RouterOS shell by classification accident.
Purpose-generated commands default to `linux` when the role does
not say otherwise.

`[[provision.users]]` declares extra accounts (`name`, `shell`,
`groups`, `sudo`, `key` = one authorized_keys line). Creation is
idempotent (`id` probe first) and dispatches on whatever account
tooling the guest ships: `useradd` (shadow-utils/OpenBSD/NetBSD),
busybox `adduser` (Alpine), `pw` (FreeBSD/DragonFly), `dscl`
(macOS — allocates uid ≥501, real `/Users` home), or — when no
account tool exists at all (OpenWrt/cirros-class guests) — a direct
`/etc/passwd`+`/etc/group` append allocating past the max uid.
`sudo = true`
writes a `sudoers.d` entry where sudo exists and falls back to
`/etc/doas.d/<name>.conf` on doas-only guests; the authorized key
lands under `~name` (re)applied on every run so resumed runs still
converge. `[provision.sysctl]` maps dotted keys to values written
verbatim: `/etc/sysctl.d/99-quickprovision.conf` on Linux, or an
idempotent `# BEGIN/END quickprovision` block appended to
`/etc/sysctl.conf` on BSD/macOS, applied via `sysctl --system`,
`sysctl -p` or per-key `sysctl -w`. User names must be valid account
names, shells absolute paths, keys valid key lines and sysctl values
single-line — all rejected at validation time.

`provision.purposes` names VM-purpose roles — the VM is FOR. Each
role splices into the profile at load (before preset expansion and
validation): canonical package names into `provision.packages`,
services into `provision.services` (unit names translate per
package-manager family — `smbd`→`smb` on dnf/zypper/pacman,
`cron`→`crond`/`cronie`), env-var names into `provision.env`
(`needsEnv` — the role's commands consume secrets the runner
exports; values resolve from the process environment, never from
TOML), idempotent install-if-absent toolchain commands
(`command -v x || install…`, run as the login user) PREPENDED
before declared `provision.commands`, smoke-test checks suffixed
`<purpose>-` into `verify` (presence = `required`, build/network
smoke = `warning`), and resource floors that RAISE
`machine.cpus`/`machine.ram` to the role's minimum (never lower).
Unknown names fail the profile: `provision.purposes: unknown
purpose "x" (catalogue: …)`.

Generated commands and checks default to `platforms = ["linux"]`;
roles whose install path and probes are genuinely portable widen
it — `general`/`python`/`nodejs`/`golang`/`rust`/`cpp`/`ai-cli`
cover linux+macos+freebsd (brew and pkg alias tables translate the
canonical package names), `java`/`student-lab` cover linux+freebsd
(brew's keg-only openjdk and cask-only libreoffice don't land
binaries on PATH). Everything else stays linux-gated — a Windows
or OpenBSD guest sees `notApplicable`, never a bash failure.

The catalogue groups by domain. **Development:** `general`,
`python`, `node`, `go`, `rust`, `cpp`, `flutter`, `dotnet`,
`java`, `android`, `docker`, `podman`, `frontend`, `backend`,
`ci-runner`, `kubernetes`, `quickgui`. **Desktop & office:**
`office` (libreoffice + pdf-export smoke), `isolated-browser`
(isolation policy checks), `creative` (gimp/blender/ffmpeg render
smokes), `audio-production` (ardour/pipewire), `gaming` (steam/
wine/vulkan — `hardware-rendering` fails on llvmpipe),
`game-modding` (lua/luarocks), `legacy-app` (wine/dosbox/mono),
`private-comms`, `retroarch` (libretro frontend), `game-streaming`
(sunshine AppImage host — needs a desktop session and GPU for real
streaming; software-encoding fallback is info-level). **Servers:**
`web-server` (nginx), `db-server` (postgresql, `DB_ADMIN_PASSWORD`),
`db-mysql` (mariadb CRUD smoke, `DB_ADMIN_PASSWORD`),
`db-nosql` (mongodb insert/find), `cache-redis` (SET/GET/DEL
round-trip, valkey-aware), `storage-server` (zfs/btrfs/lvm probes),
`observability` (node_exporter + journald), `file-server`
(samba/nfs), `backup-server` (restic/borg — restore smoke needs
`RESTIC_PASSWORD`), `game-server` (steamcmd base), `home-server`
(docker compose), `vpn-network` (wireguard), `iot-home`
(mosquitto), `print-server` (cups), `cloud-ops` (aws cli + ansible
+ terraform/packer validate, `AWS_*`), `corporate` (kerberos/vpn,
`CORP_PROXY_URL`). **Game servers** (SteamCMD depots under $HOME,
operator-launched via the generated `start.sh`; port checks are
warnings because provisioning does not start the server):
`steamcmd` (anonymous-login provider), `minecraft-server`
(vanilla jar via Mojang manifest — EULA gated on
`MINECRAFT_EULA_ACCEPTED=true`, required check),
`minecraft-bedrock-server` (Mojang download API, stable channel),
`factorio-server` (headless tarball), `valheim-server` (app
896660), `rust-server` (app 258550), `terraria-server` (app
105600), `project-zomboid-server` (app 108600), `seven-days-server`
(app 251570), `palworld-server` (app 2394010), `ark-server` (ASE
app 376030), `satisfactory-server` (app 1690800),
`unturned-server` (app 304930), `teamspeak-server` (pinned 3.13.9
tarball — licence gated on `TEAMSPEAK_LICENSE_ACCEPTED=true`,
required check; UDP 9987), `mumble-server` (murmur voice),
`linuxgsm` (per-game server manager), `openttd`, `teeworlds-server`,
`crafty-controller` (Python panel — official installer, needs root
via the probed sudo/doas prefix, systemd `crafty` service, HTTPS
panel :8443, `default-creds.txt` flagged for rotation).

**Boot smoke (`QP_GAME_BOOT`):** every steamcmd game purpose plus
`minecraft-server`, `minecraft-bedrock-server` and `teamspeak-server`
declare `QP_GAME_BOOT` in `needsEnv`. When the host exports
`QP_GAME_BOOT=1`, a provision command launches the server detached
in tmux and drops `$HOME/.qp-boot-<purpose>`; the matching
`<purpose>-listening` verify check (warning severity, per-game
timeout/retries sized for world-gen) then requires a real listener
on the game ports. Unset/empty leaves the VM untouched and the
check reports "boot-smoke disabled". The server is LEFT RUNNING —
the probe proves boot+listen, and the operator gets a live server.
RAM-hungry titles (ark, palworld, satisfactory) get the longest
budgets; `factorio-server` has no boot probe because a headless
server needs a scenario archive the role cannot synthesise.
**Security & labs:** `security`, `network-lab`,
`security-monitoring` (auditd/fail2ban), `forensics`,
`malware-lab` (radare2/yara + isolation checks —
`shared-folders-disabled` is `required`, `internet-not-reachable`
warns when the lab can reach out). **Testing & rescue:**
`classroom` (jupyter install-if-absent), `package-testing`,
`browser-test` (headless screenshot), `rescue` (testdisk/
smartctl/ddrescue). **AI & data:** `local-ai` (ollama
install-if-absent), `ai-cli` (gemini/claude CLIs —
`GEMINI_API_KEY`/`ANTHROPIC_API_KEY`/`DEVIN_API_KEY`).

Provisioned package names are canonical (Debian-ish) and translate
per detected manager — `g++` → `gcc-c++` on dnf/zypper, `gcc` on
pacman/xbps, `build-essential` → `base-devel`/`build-base`/
`system.devel`, `python3-venv` drops where venv ships stdlib,
`docker`/`docker-compose`/`libgtk-3-dev`/`golang`/`libicu`/… map
through `pkgAliases`. The run logs `name → real (pm)` when a
translation fires and `name already in base` when it drops to
nothing.

`provision.packages` detects the guest's package manager once per
run — `apt`, `apk`, `dnf`, `zypper`, `pacman`, `xbps`, `pkg`
(FreeBSD/DragonFly), `pkgin`, `pkg_add` (OpenBSD/NetBSD), `opkg`,
`eopkg`, `emerge`, `slackpkg`, `urpmi`, `tdnf`, `swupd` (bundles),
and per-user `brew`/`nix-env`/`guix` (installed without privilege
prefix — brew refuses root outright). `provision.services` dispatches
on the detected init: `systemd`, `openrc`, `runit` (the `/var/service`
symlink IS the enable), BSD `rc.d` (`sysrc <name>_enable` — service
names translate `-`→`_`), OpenBSD `rcctl`, openwrt `procd`, macOS
`launchd` (`load -w` on the `/Library/LaunchDaemons` plist of the
same name), GNU `shepherd` (`herd enable`/`start`), or bare sysv
`service(8)`. Privilege escalation uses `sudo` where present, `doas`
otherwise — a guest with neither fails honestly (`sudo: not found`).
All three capabilities resolve in ONE guest-side probe emitting
`pm:X svc:Y esc:Z` (a single SSH exec, cached for the run — the
sequential `command -v` loop only survives as fallback for guests
whose shell can't parse it). Provisioning also enforces
`identity.hostname` (`hostnamectl`→`scutil`→`uci`→`hostname`+`/etc/
{myname,rc.conf,hostname}`) and `locale.timezone` (`timedatectl`→
`systemsetup`→`setup-timezone`→`/usr/share/zoneinfo` symlink→`uci`)
post-install, so `reconfigure` can change either on a live guest.
`type = "service"`/`"package"`/`"port"`/`"file"`/`"process"` verify
checks consult the detected manager first — a resolved init gets its
single probe (no ||-chain, no init.d-compat false positives) — and
only emit the multi-tool chain when detection found nothing:
`systemctl`/`rc-service`/`sv`/`rcctl`/`service`/`init.d`/`launchctl`/
`herd` for services, `dpkg-query`/`rpm`/`apk`/`pacman`/`xbps-query`/
`pkg info`/`pkg_info`/`brew`/`opkg`/`eopkg`/`/var/db/pkg`/`nix-env`/
`guix`/`/var/log/packages`/`swupd` for packages, `nc`→`bash
/dev/tcp` for ports, `stat -c %a`→`stat -f %Lp` for file modes,
`pgrep -f`→`ps|grep` for processes. Metrics degrade similarly
(`nproc`→`sysctl -n hw.ncpu`, `/proc/loadavg`→`vm.loadavg`,
`free -m`→`hw.memsize`/`hw.physmem`, `vm.stats.vm.v_free_count`/
`vm_stat` for available memory). Guests with a graphical stack —
an X server *or* a Wayland session (session dirs under
`/usr{,/local}/share/{wayland-,x}sessions`, or a compositor like
`kwin_wayland`/`gnome-shell`/`sway`/`weston`/`wayfire` on PATH) —
also get `spice-vdagent` installed and enabled automatically
(clipboard + display-resize over SPICE); headless guests skip it
silently.

`identity.autologin = true` turns the graphical login into a
direct desktop entry. The identity account itself is
materialised first when absent (useradd / busybox adduser /
BSD pw / dscl — home, profile password via chpasswd/pw/dscl/
encrypt/pwhash/passwd --stdin, authorized keys, sudo/doas and
the session-hardware groups the guest carries — video, input,
audio, render, seat, netdev, plugdev, admin — plus
`nopasswdlogin`, created when no package ships it, for the
greeter PAM stacks that gate passwordless entry on it). The
runner then detects the guest's display manager and writes
its autologin configuration — GDM/GDM3 (`custom.conf` merge),
SDDM and LightDM (`conf.d` drop-ins incl. `autologin-session`
picked from the real session files), LXDM, NODM, greetd,
SLiM, emptty (plus the `nopasswdlogin` group it requires),
ly (`auto_login_user`/`auto_login_session` + the
`ly-autologin` PAM service) and xenodm's
`DisplayManager.*.autoLogin` resource on Linux/BSD;
`autoLoginUser` + `/etc/kcpassword` on macOS when
`identity.password` is set (a FileVault warning is emitted —
autologin cannot bypass the pre-boot unlock);
`AutoAdminLogon`/`DefaultUserName` (and `DefaultPassword`
when a password exists) on Windows, with a warning on
Server Core where no interactive shell exists. Config roots
follow the OS's ports prefix (`/usr/local/etc` on
FreeBSD/DragonFly, `/usr/pkg/etc` on NetBSD) so the written
file is the one the DM actually reads. Config alone is not
the guarantee: each configured DM is then enabled+started
under the detected init (`systemctl enable --now` plus
`set-default graphical.target`, `rc-update`, runit runsvdir
links, `sysrc <dm>_enable=YES`, `rcctl`, `svcadm` on SMF,
`update-rc.d`/`chkconfig` on sysv) and restarted when already
running so the new config takes effect on the current boot —
a package-installed but boot-disabled DM would still land on
a console login. A guest with NO display manager is not
abandoned either: the runner installs the distro's lightdm
set via the guest's package manager (`dm_provided` in the
event), installs `icewm` as a minimal real session when a DM
exists but no session files do (`sess_provided`), and
converges the stack a DM needs to paint anything — display
server, seat manager (elogind/seatd), device manager
(eudev/udev incl. a post-start coldplug+settle so the seat
turns graphical), dbus, polkitd (probed by binary — rules
dirs ship with policy-only packages and prove nothing) —
each need reported `deps`/`deps_missing`. Guests with session
files but still no DM get a `getty@tty1` autologin drop-in +
profile hook that launches the detected session directly.
Honest refusals remain: declarative distros (NixOS/Guix bake
the DM config into the system definition — the runner skips
with the declarative knob to set), a DM install that failed
(reported, never claimed), and an identity user that could
not be created. The outcome lands as a `provision.desktop`
event (`autologin`, `user`, `dm`, `enabled`, `dm_provided`,
`sess_provided`, `deps`, `deps_missing`, `rc`); anything that
still can't autologin is reported through `provision.skip`
(`section: identity`, `item: autologin`) — never silently
"configured" (RouterOS gets the same skip). Pair it with the
`desktop` purpose for post-boot evidence: session files
present, a display manager enabled, an active graphical
session on a seat, the SPICE agent running. Autologin trades
the login gate for convenience — anyone with console/SPICE
access reaches the session, which is exactly the point for
kiosk/dev VMs and exactly wrong for anything exposed.

Windows provisioning installs packages via `winget`, falling back to
`choco` on images without App Installer (Server Core, LTSC);
`[[provision.users]]` maps to `New-LocalUser`/`Add-LocalGroupMember`
PowerShell fragments — `sudo` joins Administrators and the key lands
in `C:\ProgramData\ssh\administrators_authorized_keys`, standard
users get `~\.ssh\authorized_keys`, both icacls-tightened to what
sshd accepts. `provision.sysctl` reports itself ignored (registry
knobs are out of scope) instead of failing silently. Windows `verify`
compiles typed checks into PowerShell — `service` → `Get-Service`
(`Status`/`StartType`), `file` → `Test-Path`/`Select-String`, `port`
→ `Test-NetConnection`, `http` → `Invoke-WebRequest`, `package` →
`winget list` with a `Get-Package` fallback, `process` → CIM
`Win32_Process` LIKE, `metric` → `NUMBER_OF_PROCESSORS`/CIM
memory/disk/`LoadPercentage`. POSIX-only concepts (`file.mode`,
`inode-free-pct`) emit a named `Write-Error`; `command` runs raw.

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
  origin?, profileHash?, journalState?, sshPort, completedIndex,
  status, resumable, external, currentStep?, lastError?,
  createdAt?, updatedAt?}`.
  `currentStep`/`lastError` carry the in-flight step id and the error
  that failed the run (AUT-STA-003); `createdAt`/`updatedAt` are the
  RFC3339 lifecycle timestamps (AUT-RUN-003). `opId` is present once
  the runner registered its
  ops-journal entry (empty for pre-journal state files and for runs
  that died before `launch`). `journalState` is the ops journal's raw
  `state` for that `opId` — the same `ops/<id>.json` verdict
  `status --id` returns — emitted inline so a consumer can skip the
  per-run `status` subprocess when it is already terminal
  (`completed|failed|cancelled`); empty on missing/corrupt ops files
  and pre-journal runs. `origin` is the launcher's declared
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

### Run summary artifacts

Every terminal run — success or failure — leaves a four-view summary
set in the artifacts dir, all derived from the emitter's step log so
they agree with `events.jsonl` on durations:

| file           | audience | contents |
|----------------|----------|----------|
| `summary.txt`  | human    | at-a-glance fields (run, profile, provider, vm, duration, snapshot, ssh, artifacts pointer) |
| `summary.json` | machine  | `runSummaryDoc{runId, vm, vmDir, profile, os, release, provider, status, durationSeconds, errorCode?, error?, sshPort, sshUser, artifactsDir, snapshot?, snapshotError?, finishedAt, steps[]{id,index,total,durationMs,error?}}` |
| `summary.md`   | rendered | the same fields as a markdown table + per-step duration/result table |
| `junit.xml`    | CI       | JUnit `testsuite`: one `testcase` per executed step (`time` = `durationMs`), `<failure>` per failed step; a run that dies outside any step still emits one synthetic `run` testcase so the suite never reports zero tests on failure |

`status` is `completed` or `failed`; `errorCode`/`error` carry the
`run.failed` payload on the failure path. The summaries are written
after `SHA256SUMS` seals the payload files, so they are inventoried by
the `artifacts` event (`summary`, `test-report` types) but are not
themselves hashed — they describe the run, they are not run payload.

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

## `run --attach` — provision any existing VM

`quickprovision run --profile <file.toml> --attach <vm|dir|conf>
[--dir <workdir>]` binds a normal pipeline run to an
**already-installed** VM — visual installs, pre-imaged appliances and
VMs created outside quickprovision all become provisionable. Unlike
`reconfigure` (which targets a completed run's journal), attach needs
only the conf and guest credentials.

- Steps: `attach → wait-ssh → provision → verify`. No `resolve`,
  `acquire-image`, `shutdown` or `seal` — the VM is never powered
  off, not even on failure or cancel.
- `attach` resolves the target (`.conf` path, VM directory, or bare
  VM name under `--dir`), then guarantees an SSH forward: reuses a
  `port_forwards` `*:22` entry when present; writes one into the conf
  and launches the guest when stopped; or asks the monitor socket for
  a live `hostfwd_add` when the guest is already running. A running
  VM without user-mode networking refuses with an actionable error.
- Auth comes from the profile (`identity.ssh_key_file` and/or
  `password`/`password_env`) — same credential chain as
  `reconfigure`. Neither present ⇒ the `attach` step fails naming
  both fields.
- `run.started` carries `provider:"attach"`; `state.json` persists it
  so `resume`/`list` rebuild the same provider.
- `system.os`/`system.release` are **optional** under `--attach` —
  there is no install to describe. `system.os` still drives platform
  gating: when absent the conf's `guest_os` is used (its coarse
  vocabulary maps onto the `platforms[]` family set); when declared it
  acts as an expectation — a family mismatch against the conf emits a
  `warning` event with code `OS_MISMATCH`.
- An undeclared `identity.hostname` stays unset: attach never renames
  a guest it didn't install.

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
