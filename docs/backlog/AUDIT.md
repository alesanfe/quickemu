# Auditoría del backlog maestro — estado real del repo

Documento vivo. Primera pasada: 2026-12-23. Método: verificación contra el
código y la documentación del repo, no suposiciones. Estados:

- **OK** — implementado y verificado (con evidencia)
- **PARCIAL** — existe base, falta cobertura o exposición
- **VERIFICAR** — hay indicios pero no se ha confirmado aún
- **AUSENTE** — no existe, trabajo real pendiente

El backlog maestro (fuente) lo tiene el autor del repo; este documento es el
tracker de ejecución. Prioridades y orden: las fases del propio backlog.

## Resumen por épico (Quickemu)

| Épico | Estado global | Notas |
|---|---|---|
| QE-01 API/CLI/contratos | **OK/PARCIAL** | Contrato JSON v1 versionado + códigos estables + API REST existen. QE-018/019 implementados en API v1, QE-021 cubre toda la superficie de mutaciones de filesystem (incl. familia snapshot completa) con rechazo fail-closed solo para operaciones live-guest/runtime, QE-009 cancelación uniforme real y QE-020 batch genérico CLI+API implementados, QE-011/012 versiones JSON unificadas (sesión 9), QE-013..017 salida JSON por dominio verificada completa (sesión 9). QE-025 OpenAPI implementado (sesión 9: spec validada con openapi-spec-validator, servida embebida en /v1/openapi.json, drift-tests bidireccionales). QE-023/024 negociación cliente-compat implementada (sesión 9: schemaVersion en capabilities + contrato documentado). QE-01 completo salvo follow-ups menores |
| QE-02 Detección de host | **OK** (sesión 7) | Host Capability Report con razones implementado en `--host-info` (features matrix + accel + detecciones nuevas); QE-051/053 (P1) quedan como follow-up |
| QE-03 Ciclo de vida | **OK** (sesión 9) | Máquina de estados formal completa + autostart + migración en vivo + salud unificada implementada (QE-084: rollup health en vm.status/API/agregado — ver detalle abajo) |
| QE-04 Suspensión | **OK** (verificado sesión 8) | guardado de estado RAM implementado: doSuspend vía QMP stop+migrate a fichero .state.gz con fallback monitor HMP humano, doResume relanza con -incoming; pidfile limpio; tests TestSuspendHappyPath/TestResumeSuspendedLaunchesIncoming verdes |
| QE-05 Perfiles hardware | **OK** (sesión 8) | perfiles hardware reutilizables implementados: 5 built-in en qelib + user-defined en $XDG_CONFIG_HOME/quickemu/profiles/<name>.conf (key=value plano), --profile-save captura whitelist hardware del conf actual (nunca disk/iso/runtime), --profile-list inventaría ambos orígenes, --profile-delete protege built-ins con escape hatch de shadowing; resolución user-first en launch vía qelib.ProfileResolve; quickprovision sigue teniendo sus propios perfiles de provisión (dominio distinto) |
| QE-06/07 CPU/RAM | OK/PARCIAL | cores/ram en conf + pinning + hugepages implementado (sesión 8: conf hugepages=true|/path, validación fatal razonada platform/mount/pool con comandos de provisioning, memory-backend ownership unificado componiendo con virtiofs, fila hugepages en capability report); NUMA evaluado-descartado documentado — exposición de topología no aporta a guests de escritorio nada que el hipervisor no haga ya al planificar |
| QE-08 Firmware/arranque | **OK** (verificado sesión 8) | EFI/SecureBoot/TPM/boot_order/boot_esp existen + NVRAM backup cubierto: export/backup archiva el dir completo de la VM y .fd no es runtime-artifact, así OVMF_VARS*.fd viaja con hashes en el quickvm.tar.gz (matiz documentado: snapshots de disco son chain-only — el nvram no revierte con apply, igual que upstream Bash) |
| QE-09 Almacenamiento | OK/PARCIAL | resize/resize-commit/compact/disk-check/delete-disk/LUKS rekey existen + convert de formato standalone implementado (sesión 8, `--disk-convert` con plan dry-run y rechazo LUKS/exists/noop fail-closed); subcomando unificado implementado (sesión 8: `--disk <op>` alias puro estilo --snapshot, equivalencia parse-level pineada) |
| QE-10 Snapshots | OK | árbol, verify, retención (policy+timer), fork, export, consolidate, memstate, aliases — todo existe; confirmar solo items exactos del maestro |
| QE-11 Clonación/migración | OK/PARCIAL | clone existe en quickemu-vm + regen MAC/identidad implementado (sesión 8: macaddr/mac_addr/extra_macs se regeneran en el clone con OUI 52:54:00, fuente intacta, plan dry-run lo reporta); uuid/serial no existen como claves conf — la identidad a nivel conf es solo MAC |
| QE-12 Red | **OK** (verificado sesión 9) | quickemu-net (netns sin root) + registro central de puertos + bridge/VLAN implementados en launch (network=bridge con helper, conf vlan= 1-4094 — hw.go:vlanVid/bridge branching, tests en args_display/args_storage_ports/launch_test) + net stats por VM vía QMP rx-bytes/tx-bytes/rx-packets/tx-packets en api stats.go |
| QE-13/14/15 Display/audio/USB | **OK** (sesión 9) | launch cubre selectores + enumeración USB implementada: `--usb-list` lee sysfs sin dependencia lsusb, vid:pid listos para usb_devices=(), JSON vm.usb.list, fail-closed razonado USB_ENUM_UNAVAILABLE en hosts sin visibilidad (WSL sin usbipd/macOS) — verificado en el host real. Reglas persistentes udev: evaluado-descartado — administración del sistema operativo, fuera del dominio de quickemu (upstream tampoco las gestiona) |
| QE-16 Compartición/QGA | **OK** (verificado sesión 9) | virtiofs/9p/webdav/samba en launch + quickemu-qga + gestión multi-carpeta implementada (QE-060/061): share_dirs/share_tags/share_in_dirs + tablas TOML [[share]] path/tag/direction, dirección guest→host dedicada (inbox qe-inbox), validación de existencia/tags/duplicados, fsdev ids sin colisión — shares.go + shares_test.go |
| QE-17 Quickget/catálogo | OK/PARCIAL | 393 familias, quickget-catalog con metadatos, cache, verificación; separación metadatos/lógica parcial; health checks de URLs sin CI |
| QE-18 Importación | **OK** (verificado sesión 9) | import existe + detección de SO implementada y verificada: OVA lee OVF OperatingSystemSection (ovaGuessOS → windows/macos/linux con fallback Info; test tabla 9 casos en ova_osdetect_test.go); archivos .quickvm.tar.gz portan su conf original (detección innecesaria); detección desde imagen de disco desnuda: evaluado-descartado — territorio libguestfs, dependencia masiva fuera de scope |
| QE-19 Diagnóstico/logs | **OK** (verificado sesión 9) | journal de operaciones + quickreport + rotación de logs implementada (QE-104: <vm>.log.jsonl rota a 8 MiB con una generación .1 — decisión deliberada de retención acotada, no ausencia) + métricas Prometheus en /metrics (QE-101) |
| QE-20 Seguridad | OK | threat model STRIDE + 14 mitigaciones implementadas y testeadas (tar-slip, PID reuse, etc.) |
| QE-21 Automatización | OK | TOML declarativo + quickemu-env (orquestación multi-VM con DAG); **QE-438 hooks implementados**: hook_pre_start (fail-closed) / hook_post_start / hook_pre_stop / hook_post_stop (reaper universal — muerte por cualquier causa) + hook_timeout + QE_NO_HOOKS. Programación temporal (cron-style) no forma parte del diseño — queda fuera de scope documentado |
| QE-22 Plataformas | OK/PARCIAL | platform-matrix.md existe; linux amd64/arm64 + macOS + WSL documentados |
| QE-23 Pruebas | OK | 2482 tests + 21 fuzz + e2e provisioning real con QEMU; CI roto es el hueco crítico |
| QE-24 Distribución | PARCIAL | release.yml existe; nfpm/nix/tarballs heredados: verificar contra Go |
| QE-25 Herramientas aux. | OK/PARCIAL | 24 módulos con contratos propios; registro central de capacidades pendiente |

## QE-01 item-level (primer épico de Fase 1, verificado 2026-12-23)

| ID | Estado | Evidencia |
|---|---|---|
| QE-001 contrato JSON estable | OK | `docs/error-codes.md` — "JSON contract v1", códigos estables con retryable |
| QE-002 versión de esquema | OK | contract v1 explícito; API REST versionada `/v1/*` |
| QE-003 documentar comandos | **OK** (verificado sesión 9) | cobertura garantizada evergreen por diseño: TestFlagSurfacesCoverKnownFlags pinea cada flag conocido contra usage.go + las tres completions (drift imposible sin test rojo); docs/quickemu.1.md es curated-no-exhaustivo por decisión documentada en el propio guard; contract.md + quickemu-api.md cubren la superficie máquina |
| QE-004 códigos de salida normalizados | OK/PARCIAL | patrón uniforme: 2=uso/args inválidos, 1=fallo operativo, 0=ok (main.go de cli/vm); errores estructurados con code+retryable en envelope |
| QE-005 separar clases de error | OK | error-codes.md clasifica lock/plan/port/import/archive |
| QE-006 IDs únicos de operación | OK | journal de operaciones (`OPERATION_NOT_FOUND`, `op-* status`) |
| QE-007 eventos de progreso | **OK** (verificado sesión 9) | progreso en ops transaccionales + eventos con cursor-resume end-to-end (CLI `--events [n]` + API `/v1/vm/{name}/events?since=`). Streaming: verificado-ausente por diseño — la decisión polling-no-streaming está documentada en quickemu-api.md ("polling, not streaming — the unix-socket stream is a later transport"); polling a 1s cubre CI/dashboards y ningún consumidor actual requiere reacción sub-segundo. Si aparece un consumidor, `--follow` es aditivo sin romper contrato |
| QE-008 consultar estado de operación | OK | `op-* status` documentado en error-codes |
| QE-009 cancelar operaciones | OK (sesión 6) | implementación real en sesión 6: la fila antigua era fachada — existía el verbo pero los workers journalizados no registraban pid ni atrapaban SIGTERM |
| QE-010 consulta de capacidades | OK | `GET /v1/capabilities` en quickemu-api/endpoints.go (verificado 2026-12-23) |
| QE-011/012 versiones | **OK** (sesión 9) | `--version` format-aware en cualquier orden de args: humano bare-string (compat scripts), `--format json` envelope v1 `cli.version` con version/schemaVersion/tool; quickget queda fuera por contrato UX distinto (banner interactivo) |
| QE-013..017 salida JSON por dominio | **OK** (verificado+completado sesión 9) | Barrido empírico sesión 9: TODOS los verbos query de quickemu-cli ya emiten envelope v1 (status/events/stats/doctor/snapshot-list/info/backup-list/trash-list/op-list/inspect-conf/list-vms/inventory/capabilities/host-info/profile-list/vfio-scan); quickemu-ports ya emitía envelopes incluso en errores; quickget-catalog variants emite JSON. Único hueco real: quickemu-net `status`/`ls` — cerrado: honran `--format json`/`OUTPUT_FORMAT=json` con envelopes `net.status`/`net.list` (humano byte-idéntico). Tests: quickemu-net/json_output_test.go |
| QE-018 paginación | OK (API v1) | `limit`/`offset` en `/v1/vms`, `/v1/ops` y `/v1/vm/{name}/ops`; máximo 1000, metadata `total/returned/hasMore`, compatibilidad legacy sin query. Tests: quickemu-api/query_test.go |
| QE-019 filtros | OK (API v1) | `/v1/vms` filtra por `state` (valores repetidos/coma, OR), `os`/`guest_os` y `location`; dimensiones combinadas AND. Inventario degradado en memoria para filas stale. Tests: quickemu-api/query_test.go |
| QE-020 batch CLI | **OK** (sesión 7) | `--batch <op> [--dry-run] <conf...>` en quickemu-cli + `POST /v1/batch` en la API: driver subproceso-por-VM (cada VM corre por el motor single-VM con sus locks/diario/transiciones), whitelist de ciclo de vida (start/shutdown/stop/kill/pause/resume/reset/restart/status), secuencial y continue-on-error con envelope agregado por VM; dry-run se reenvía a cada hijo. Tests: quickemu-cli/batch_test.go, qespec/batch_test.go, quickemu-api/opcancel_test.go |
| QE-021 dry-run | **OK** | Cobertura completa de la superficie de mutaciones de filesystem (sesión 5): los planes sin escritura de sesión 4 (delete/trash/delete-disk/disk-resize/export/clone/snapshot-policy/migrate-conf) más rename/move/linked-clone/compact/resize-commit/rekey, backup/restore/prune, import/OVA, autostart/shortcut/trash/wol y la familia snapshot completa (internos, externos y vmstate `--memory`: create/apply/delete/rename/fork/export/desc/consolidate/register/unregister). Fail-closed queda solo para operaciones inherentemente live-guest/runtime (hotplug, monitor, send-keys, backup incremental QMP, guest-agent, migración, consolas), `config set`, `operation cancel` y `disk-check --repair` (fixture permanente). Invariantes transversales reforzados en CLI: ni transiciones de máquina ni eventos se escriben en dry-run. Tests: quickemu-vm/dryrun_test.go, quickemu-cli/dryrun_test.go, qespec/dryrun_test.go |
| QE-022 preview comando QEMU | OK (confirmado) | `actDryRun` (lifecycle.go:394) ejecuta quickemu-launch y vuelca el argv QEMU completo sin arrancar; en `--format json` emite envelope `vm.plan` (execution-plan schema). Documentado en quickemu.1.md:193 |
| QE-023/024 compatibilidad clientes | **OK** (sesión 9) | contrato de negociación implementado y documentado: /v1/capabilities expone schemaVersion (antes ausente — el cliente no podía negociar shape de envelope), pineado al const de response.schema.json por drift-test; reglas de negociación documentadas en quickemu-api.md (equality en schemaVersion, endpoints/commands como inventario autoritativo, queries declaradas, backend semver solo informational, pin de hash openapi.json en CI); tests en negotiation_test.go |
| QE-025 OpenAPI/JSON Schema | **OK** (sesión 9) | JSON Schema formal para el contrato CLI (11 schemas en schemas/v1/) + spec OpenAPI 3.0.3 completa para la API REST: canonical en tools/quickemu-api/openapi.json, validada con openapi-spec-validator, embebida en el daemon y servida en GET /v1/openapi.json byte-idéntica; drift-tests bidireccionales en openapi_test.go (paths documentados deben rutar, endpoints anunciados en capabilities deben estar documentados, enums de mutación == safeCmds, $refs internos resuelven) |

## QE-03 ciclo de vida — auditoría por capacidades (mapeada a IDs maestros)

Las filas son las capacidades auditadas en código, ahora casadas con los
QE-NNN exactos del backlog maestro. Cuando una capacidad del repo no tiene
un item homólogo directo se indica explícitamente en vez de forzar el mapeo.
**El resumen por épico estaba desactualizado: autostart y buena parte de la
máquina de estados YA existen.**

| Capacidad | IDs maestros | Estado | Evidencia |
|---|---|---|---|
| start/stop/kill/shutdown(ACPI)/powerdown/reset | QE-055, QE-056, QE-057, QE-058 | OK | `dispatchLifecycle` en quickemu-cli/dispatch.go:34. pause/resume existen en la misma dispatch, pero son pausa QEMU y se contabilizan mejor en QE-085/086, no como suspensión completa del invitado |
| Máquina de estados formal | QE-060, QE-061, QE-076 | OK/PARCIAL | state_machine.go — 15 estados, tabla de transiciones, registro persistido `<vm>.state.json`, evento `vm.transition` por salto, reconcile en boot contra pidfile/runtime.json/sockets. No hay estado literal `blocked`; error/stale/recovering cubren parte de esa semántica |
| Distinción crash vs stop solicitado | QE-061, QE-064, QE-076 | OK | reconcileStale (state_machine.go:225) — pidfile stale con estado grabado "stopping" es stop completado; con estado live es crash (SIGKILL/OOM/reboot) |
| status con ops permitidas + invitado | QE-059, QE-062, QE-069, QE-084 | PARCIAL | status.go — state + allowedOps (qelib.AllowedOps, fuente única compartida con la API) + direcciones QGA best-effort. Proceso vivo y huésped operativo siguen siendo señales separadas; no hay salud unificada continua |
| list_vms | sin ID QE-03 directo; apoya QE-069 y QE-019 | OK | status.go actListVMs — dedupe por basename, texto y JSON |
| autostart | QE-080 | OK — **corrige resumen épico** | quickemu-vm/autostart.go — unidad systemd user con hardening (validVMName, rechazo de chars de control, quoting systemd/desktop). Solo Linux (systemd user) |
| Wake-on-LAN | sin ID directo en QE-03 | OK | quickemu-vm/wol.go, acción `wol` |
| Migración en vivo | QE-234 (QE-11, no QE-03) | OK | `--migrate <uri>`/`--migrate-blk`/`--migrate-status` (migrate_live.go) |
| Eventos de ciclo de vida | QE-007 (QE-01); apoya QE-060/061 | OK | events.go — `vm.transition` estructurado + acción `events_read` |
| doctor / verificación de invariantes | QE-063, QE-064, QE-065, QE-074, QE-084 | PARCIAL | doctor.go — vmVerifyInvariants: running/paused exigen pidfile+runtime.json; stopped no debe tener pidfile stale. Detecta parte de huérfanos/locks, no un diagnóstico completo de arranque |
| Healthcheck multi-VM | QE-084 | PARCIAL | quickemu-env `[[healthcheck]]` tcp/ssh/qga-ping con timeout/retries; alcance de orquestación, no salud nativa persistente por VM |
| Estado de salud UNIFICADO por VM | QE-084 | **OK** (sesión 9) | `qelib.HealthForState` — fuente única compartida CLI+API (precedente AllowedOps): vocabulario cerrado ok/broken/transitional/unknown con default forward-compatible; campo `health` en vm.status JSON del CLI y en GET /v1/vm/{name}/state; agregado de flota `vms_health` en /v1/stats. Rollup puro de estado reconciliado — cero probing nuevo, cero riesgo de staleness. Tests: qelib/health_test.go (tabla exhaustiva), quickemu-cli/status_health_test.go, quickemu-api/health_test.go |

IDs QE-03 no representados como filas independientes: QE-054 queda cubierto
por el flujo quickget/conf más que por un verbo `create` del CLI de runtime;
QE-066/067/068 tienen base en viewers/QMP/QGA (PARCIAL); QE-070/071/072/074
están en status/runtime/ports/inspect-conf (OK/PARCIAL); QE-073 y QE-075 son
PARCIAL por falta de introspección completa del hardware vivo y de recuperación
específica de VMs bloqueadas; QE-077/078 están cubiertos por locks y journal de
operaciones (OK); QE-079 y QE-081 son AUSENTES; QE-082/083 existen como modos
headless/sin visor (OK). La diferencia QE-062 proceso-vivo vs invitado-operativo
sigue siendo PARCIAL hasta que la salud QGA sea contractual y continua.

## QE-09 almacenamiento — auditoría por capacidades (mapeada a IDs maestros)

| Capacidad | IDs maestros | Estado | Evidencia |
|---|---|---|---|
| resize | QE-165 | OK | opResize (quickemu-vm/main.go) — qemu-img resize, VM parada obligatoria, LUKS-aware; dry-run QE-021 valida tamaño/crecimiento sin modificar la imagen |
| resize-commit (merge a backing) | QE-170/QE-171; no hay verbo `commit` literal en el maestro | OK | opResizeCommit — rechaza discos sin backing file (NO_BACKING) |
| compact | QE-168 | OK | opCompact — qemu-img convert + swap atómico, evento `vm.disk-compacted` |
| disk-check / repair | QE-169 | OK | opDiskCheck — `--output=json` parseado, `--repair` → `-r all`; errores de check son finding (healthy=false), no fallo de transporte |
| delete-disk / create-disk / attach/detach secundarios | QE-174/QE-188 | OK | `--create-disk name:size[:format]` crea en el vmdir canónico (nunca cwd); `--attach-disk path[:format]` valida parseable con qemu-img info (URIs remotas pasan), rechaza duplicados y el disk_img principal; `--detach-disk` casa por parte de path y conserva el fichero. Reescritura de conf atómica style-preserving, dry-run soportado. Interpretación verificada contra el hueco real: `--create-disk` estaba registrado en args_norm pero nunca implementado ("not a supported parameter"); no existía attach/detach de secundarios |
| LUKS rekey | QE-194 | OK | luks_rekey.go — rotación de master key con copia de recuperación hasta verificar |
| convert de formato standalone (qcow2↔raw↔vmdk) | QE-166 | OK | `--disk-convert` existe (verificado en código esta sesión — la fila previa AUSENTE estaba desactualizada): convierte qcow2↔raw↔vmdk con flatten de backing y actualización de conf |
| Comando unificado de disco | sin ID directo en el maestro | N/A | las ops existen como flags individuales del CLI (`--disk-resize` etc.); el maestro exige capacidades, no un subcomando `disk` con verbos |

## QE-10 snapshots — auditoría por capacidades (mapeada a IDs maestros)

**El resumen por épico estaba desactualizado: árbol, retención y validaciones
YA existen.** El dominio es de los más completos del repo. Las capacidades sin
item homólogo directo se marcan como extensiones del repo en vez de forzar un
mapeo incorrecto.

| Capacidad | IDs maestros | Estado | Evidencia |
|---|---|---|---|
| create/apply/delete/list/info (paridad upstream) | QE-196 | OK | dispatchSnapshotDisk + ops de quickemu-vm |
| Árbol de snapshots | QE-205; apoya QE-204 | OK — **corrige resumen épico** | snapshotTree (snapshot.go:450) — cadena backing activa, texto y JSON |
| verify de cadena | QE-206, QE-198 | OK — **corrige resumen épico** | snapshotVerify (snapshot.go:474) — overlay existe + backing real==padre registrado, detección de ciclos, overlays compartidos, prune de aliases huérfanos |
| Retención / política | QE-209 | OK — **corrige resumen épico** | snapshot-policy (ops_snapshot_mem.go:162) — spec `snapshot_auto` en conf, períodos con keep, verbos run/status/units, genera timer systemd user, `--dry` |
| fork/branch | sin ID directo; extensión sobre QE-204/QE-205 | OK | snapshotFork — branch desde snapshot externo y switch; internos rechazados con instrucción |
| rename/desc/aliases | QE-200/QE-201 | OK | snapshot-rename, snapshot-desc, snapAliasRead/Write |
| export (materializar VM standalone) | QE-215 | OK | snapshot-export — disk.qcow2 fresco + conf repunteada; `--linked` conserva overlay; internos rechazados |
| consolidate | sin ID literal; apoya QE-204/QE-218 | OK | snapshotConsolidate — commit de overlay hoja en su padre |
| snapshots de memoria (vmstate vivo) | QE-087/QE-088 (QE-04) | OK/PARCIAL | snapmem.go — savevm/loadvm/delvm vía monitor, snapshotIsMem enruta apply/delete. Compatibilidad/validación de estados guardados pertenece a QE-04, no a QE-10 |
| register/unregister de snapshots de monitor | apoya QE-200 | OK | opSnapshotRegister — sidecar para snapshots creados por savevm |
| Validaciones extra | QE-197, QE-198, QE-199, QE-206, QE-207, QE-212, QE-213, QE-214, QE-218 | OK/PARCIAL | ciclo de grafo, overlay duplicado, aliases huérfanos, rechazo de padres internos en fork. La recuperación de restauraciones interrumpidas y la verificación post-restore no forman todavía un protocolo único end-to-end |

## Huecos críticos transversales (bloquean todo lo demás)

1. **CI muerto — CAUSA RAÍZ ENCONTRADA (2026-12-23)**: no son los workflows.
   GitHub deshabilita Actions automáticamente en forks públicos inactivos:
   208 runs históricos, **0 desde el 25-oct**, el push de hoy no disparó nada
   y un dispatch manual responde HTTP 422 *"Actions has been disabled for
   this repository"*. La API de permisos reporta `enabled:true` pero NO
   controla este kill-switch — solo se reactiva con el botón de la pestaña
   **Actions del fork en la web** (click del usuario, 10 segundos).
   Los workflows actos al pushear YA están migrados a Go — las roturas de
   octubre corrían versiones antiguas (shellspec/Bash) que ya no existen
   en master. Bugs reales encontrados y corregidos hoy en los workflows:
   - `quickprovision-quality.yml`: push filtraba `branches: [main]` — la
     rama es **master**; el gate de quickprovision nunca hubiera corrido en push
   - `test-build-quickemu.yml`: instalaba `golang-go` de apt (Go 1.18 en
     ubuntu-22.04) muy por debajo del suelo 1.25 — ahora usa setup-go 1.25
   - `hardening.yml`: el bucle govulncheck perdía los fallos de módulos
     intermedios (rc del último mandado) — ahora acumula y sale con fail
   - actionlint limpio sobre todo `.github/workflows/` (solo notas de estilo)
   Validación local del gate en WSL (2026-12-23, go1.27 x86_64, 14 cores):
   - **Build de aislamiento roto en origen** — la mitad de los módulos no
     compilaban con `GOWORK=off` (el modo del gate): free-riding sobre los
     requires de hermanos vía el grafo unificado del workspace (xz ausente
     en quickgetc, sums de qelib ausentes casi everywhere, x/sys pineado
     por debajo de lo que el propio grafo selecciona). `go mod tidy` por
     módulo + `go work vendor` — commit `fcda1061`, 42 ficheros, higiene
     aditiva a las versiones ya vendoreadas; el contenido de `vendor/`
     quedó byte-idéntico salvo la limpieza de markers x/sys duplicados.
   - Tras el fix: **build de todos los módulos rc=0**, `tools/dev` verde.
   - **Podredumbre de datos en qespec descubierta** (preexistente en HEAD,
     intrínseca al árbol — no ambiental): 11 tests de provisión fallan por
     deriva entre catálogo vivo y datos estáticos del spec suite. Detalle
     en la sección nueva "Drift catálogo↔matriz de provisión" abajo.
   - TestCounters de quickget-cli: dependía de `bin/quickget` preconstruido
     sin self-skip — ahora self-skips si falta el binario (convención del
     repo), y los workflows construyen antes de testear.
   Pendiente: tras el click de reactivación + push, confirmar la primera
   corrida de `go`/`ci`/`test-build-quickemu` — que FALLARÁ en qespec hasta
   cerrar el drift de abajo (eso es señal, no ruido: el CI hará su trabajo).
2. **Health checks del catálogo** (QG-084..096) — la automatización YA EXISTE:
   `catalog-health.yml` corre `qedev check-catalog` semanal + probe sweep SLO
   + magic-byte sweep. El bloqueo es el mismo kill-switch del fork, más una
   limitación de plataforma: **GitHub no ejecuta workflows `schedule` en
   forks** (y los auto-deshabilita a los 60 días de inactividad aunque se
   reactiven). Opciones: `workflow_dispatch` manual periódico, runner propio,
   cron externo que dispare dispatches vía API, o desvincular el fork.

## Drift catálogo↔matriz de provisión — RESUELTO (2026-12-23, sesión 3)

Cinco estructuras de datos interdependientes habían derivado durante los meses
sin CI. Curación completa en commit `20044f55` (13 ficheros, +317/−816) con la
decisión aplicada de que **el catálogo manda y la matriz le sigue**:

1. **Biyección restaurada** (`TestCatalogMatrixBijection` verde):
   - Prunados openbsd 5.2–6.8 ×2 arches (el catálogo solo conserva 7.7/8.0;
     quedan 4 casos en su fichero) y vaciado el slice de vyos.
   - Añadidos casos para beos-5pe, q4os-6-11-kde/trinity, steamos-alchemist.
   - Matriz final: **2765 casos** (era 2836).
2. **Conversiones de provider verificadas contra `quickprovision plan` real**
   (las reglas de inferencia en `profile_infer.go` son deliberadas y
   probe-verificadas; la matriz era la que estaba vieja):
   - canaima-9-0-kde: debian-preseed→live-clone
   - astralinux-latest: debian-preseed→visual
   - abora ×15: live-clone→nixos-serial; kdeneon ×9: ubiquity-preseed→
     ubuntu-desktop-autoinstall; grommunio ×2: live-clone→kiwi-raw
   - kdeneon requirió además subir el suelo de recursos (commit `9f5b3130`):
     el instalador flutter exige minRAM 6G/minDisk 30G (gating coherence).
3. **Fichas actualizadas** en `provider-inventory.json` (nixos-serial 14→29,
   ubiquity-preseed 119→110, ubuntu-desktop-autoinstall 91→100, live-clone
   641→625, visual 562→563, debian-preseed 55→53) y **ficha nueva kiwi-raw**
   creada (2 casos, lane install, finalAccess ssh).
4. **Manifest regenerado** (2765 casos, 4 batches) y **live-clone-layouts.json**
   re-sincronizado (−17 filas abora/grommunio, +canaima → 625 filas).
5. **Duplicado `amogos-x64-1-5-0` eliminado.**

Batería final de 11 tests de datos/plan verde: bijection, layouts, fichas
(complete/lanes/levels), family coverage, manifest, matrix catalog/inventory/
variants y **`TestProvisionPlanMatrix` — 0 mismatches en los 2765 casos**.

### Bug de producto descubierto por la curación — fix `4477e952`

`TestAdversarialConfInjection` fallaba porque las shares configuradas
(`share_dirs`/`[[share]]`) no llegaban al argv QEMU en entornos sin `~/Public`:
`fileshareArgs` retornaba temprano con la share primaria no resuelta y se
tragaba las extras — pese a que el diseño las declara independientes. Bug real
de producto (silencioso, sin warning), invisible en máquinas de desarrollo con
~/Public presente. Fix en `tools/quickemu-launch/storage.go` + QEVersion 5.3.1;
suite completo de quickemu-launch verde tras el cambio.

**Causa raíz sistémica** (sigue vigente): el catálogo es data viva mantenida
activamente; los datos del spec suite son estáticos y nadie los arrastró —
invisible sin CI. Con CI reactivado, este drift no puede acumularse de nuevo:
los 11 tests de coherencia fallarán en cuanto catálogo y matriz diverjan.

## Sesión 4 — QE-018/QE-019/QE-021 implementados en árbol de trabajo

Estado: verificación cerrada sobre copia byte-exacta del árbol final; el
commit de este cambio cierra la entrega con QEVersion 5.4.0. Cambios
principales:

- **QE-018 (paginación P1)** — `/v1/vms` y `/v1/ops` aceptan `limit`
  (1..1000) y `offset`; las páginas añaden `data.pagination` con total
  previo a la ventana, offset/limit efectivos, filas devueltas y `hasMore`.
  La forma legacy de `/v1/vms` sin parámetros se conserva exactamente para
  no romper consumidores existentes (QE-023).
- **QE-019 (filtros P1)** — `/v1/vms` acepta filtros combinables y
  case-insensitive por `state`, `os`/`guest_os` y `location` (listas
  separadas por comas; `location` es coincidencia parcial de ruta). Las
  consultas filtradas/paginadas devuelven una lista homogénea.
- **QE-021 (dry-run P0)** — validación transversal `--dry-run` con política
  fail-closed. Hay planes explícitos sin escritura para `delete-vm`/`trash`,
  `delete-disk`, `disk-resize`, `export` y `clone`; las mutaciones aún no
  cubiertas terminan en `DRY_RUN_UNSUPPORTED` antes de ejecutarse. La CLI no
  ejecuta transiciones de estado, locks, journal ni cleanup cuando valida, y
  `quickemu-vm` reporta los artefactos que crearía/modificaría. El contrato
  declara la cobertura y `--capabilities` la anuncia como metadata
  consumible (`dryRunOperations`, validada por esquema).
- **QE-03/QE-09/QE-10** — mapeo exacto de IDs del backlog maestro aplicado
  arriba, sustituyendo los rangos provisionales de la sesión anterior.

Notas de corrección incorporadas durante la revisión propia:

- `resize --dry-run` reproduce la gramática de tamaños del `qemu-img`
  presente en el host, con versionado explícito de los cambios de QEMU:
  hex con sufijo escalar aceptado antes de 8.0 y rechazado desde 8.0,
  fracciones sin cabeza entera (`.5K`) y redondeo/underflow modernos desde
  8.1. Conserva las reglas comunes (sufijos binarios, fracciones de byte
  solo con escala, crecimiento relativo y desbordamiento int64); cualquier
  reducción se rechaza porque quickemu no pasa `--shrink`. Dos entradas
  patológicas de QEMU <8.1 (underflow de fracción o cola decimal que redondea
  exactamente a 1.0) se rechazan deliberadamente en vez de copiar bugs
  reconocidos upstream que podían reinterpretar el tamaño final.
- `/v1/vms` filtra mediante el mismo inventario degradado que ya usaba el
  camino legacy, evitando inconsistencias ante registros parciales. La vista
  estructurada conserva instancias homónimas en locations distintas (la
  deduplicación por nombre habría roto el filtro `location`), ordena por
  `name/location/key` para paginación estable y alimenta también el descubrimiento
  de journals globales de `/v1/ops`. Los errores de validación nuevos de
  paginación usan el envelope canónico de la API (`ok:false` + `error`,
  manteniendo `errors[]` heredado).
- `snapshot-verify --dry-run` sigue reportando corrupción, pero no aplica la
  poda de aliases ni crea la copia de preservación `.corrupt` (esa copia es
  una reparación; en seco queda como acción potencial).
- Las consultas de invitado/conexión realmente read-only (`guest-ping`,
  `guest-info`, `guest-ip` y `ssh-config`) se permiten en dry-run; la caché
  de `guest-ip` se suprime y acciones como `ssh-forget` o `guest-exec`
  siguen fallando cerrado por mutar estado. La verificación de procesos
  tampoco rellena fingerprints en `runtime.json` durante dry-run.
- La auditoría final de pureza detectó que el plan histórico de arranque
  aún materializaba estado persistente. En dry-run ya no crea `<vmdir>` ni
  `<vmdir>/.s` ni su sidecar, no escribe reservas de puertos/vsock-CID
  y no genera material TLS de SPICE; reservas, daemons auxiliares y sembrado
  EFI quedan confinados a `--run`. Las sondas de puertos mantienen en memoria
  las asignaciones ya mostradas para que el plano no duplique un puerto, y
  `network="qenet"` imprime el fd lógico que QEMU recibiría sin crear la red
  gestionada ni pedir TAPs reales al agente. `tools/quickemu-launch` tiene
  tests directos de esas invariantes.
- El canal de overrides de la CLI dejó de materializar `.<vm>.cli.conf`:
  `quickemu-cli` serializa `cli.confOpts` como JSON en `QE_CONF_OVERRIDES`
  y `quickemu-launch` lo fusiona en memoria con la misma validación de
  claves/valores. La variable heredada se limpia explícitamente cuando no
  hay overrides para que una variable externa no altere arranques sin
  flags. Esto cambia el transporte interno de todos los arranques, no solo
  dry-run, y elimina la ventana de crash que dejaba el conf derivado.
- La política transversal valida la cola completa de acciones antes del
  dispatch compuesto, de modo que un `DRY_RUN_UNSUPPORTED` conserva su
  envelope tipado en vez de degradarse a `action_failed`. `--plugin`
  rechaza conservadoramente cualquier `--dry-run`/`--echo` que aparezca en
  su cola (el plugin se ejecutaba durante el propio parseo y de otro modo
  podía eludir la salvaguarda por orden de argumentos), `config set` falla
  cerrado, y los valores posicionales opcionales ya no tragan un flag
  posterior como filename/cuenta/verbo.
- La cobertura de contrato público qespec (`tools/qespec/dryrun_test.go`)
  verifica end-to-end que delete/export no crean locks, journals, logs ni
  artefactos de estado, que `--export --dry-run` no traga el flag como
  filename opcional, que rename falla antes de dispatch y que el plan de
  arranque aplica el override `--ssh-port` sin dejar `<vmdir>`, registro de
  puertos/CID ni `.<vm>.cli.conf`, incluido un arranque EFI/SecureBoot que
  no siembra `*-vars.fd`.
- `virtiofs` en modo plano ya no detiene un daemon existente al hacer fallback
  a 9p: parar el daemon pertenece al arranque real que lo acaba de lanzar, no
  a una validación sin escritura. El parseo de `.conf` usado por los filtros
  acepta el mismo espaciado alrededor de `=` que `confMap`, y `/v1/ops` tiene
  un desempate total (`startedAt` → `operationId` → ruta de journal) para que
  `offset` sea reproducible incluso con journals copiados o escritos a mano.

Verificación de la sesión 4 en WSL (sobre copia limpia sincronizada):

- Verdes focalizados: `quickemu-cli`, `quickemu-vm`, `quickemu-launch`,
  `quickemu-api` y los cinco contratos públicos qespec de dry-run. La suite
  completa de `quickemu-launch` también está verde tras el test nuevo de
  virtiofs/9p.
- En el gate completo `qedev check` quedaron verdes todos los módulos
  quickemu/qespec relevantes: `quickemu-api`, `quickemu-cli`, `quickemu-launch`,
  `quickemu-vm` y `qespec` completo (125,6 s, incluido el lifecycle real).
- El gate global no quedó verde por dos fallos no introducidos por este cambio:
  `quickemu-net` `TestDHCPLeaseLive` nunca recibió DHCPOFFER (la sonda emite un
  único DHCPDISCOVER inmediatamente tras crear el TAP; la carrera también se
  reproduce aislado) y `quickprovision` agotó sus 10 minutos esperando SSH del
  invitado real en WSL, fallo ambiental ya documentado para real-guest
  docker+qemu. Estos módulos no tienen diff en este cambio.
- Higiene de tests pendiente fuera de alcance: `TestEndpoints` y
  `TestVMCmdValidation` de `quickemu-api` no stubbean `quickemu-launch` y
  pueden arrancar QEMU reales contra 127.0.0.1:5930/5931 usando un launcher
  instalado en `~/.local`. Hay que aislarlos en una sesión separada; mientras
  tanto, cualquier QEMU desechable creado por esos tests debe apagarse antes
  de reejecutar qespec.

Verificación final pre-commit (copia WSL `~/qe-verify-final`, rsync
byte-exacto del árbol Windows: sha256 de archivos clave coincidente y
`rsync --dry-run` vacío):

- Build de todos los módulos rc=0 y suites focalizadas verdes:
  `quickemu-api` (2,1 s), `quickemu-cli` (19,7 s), `quickemu-vm` (11,7 s),
  `quickemu-launch` (50,9 s) y los cinco contratos públicos qespec de
  dry-run.
- Gate completo `qedev check` sobre esa copia exacta: 22 módulos verdes,
  incluidos `qespec` completo (100,3 s), `quickemu-cli` (77,0 s),
  `quickemu-vm` (187,7 s), `quickemu-launch` (81,2 s), `quickemu-api` y —en
  esta pasada— `quickemu-net` (la carrera DHCP de `TestDHCPLeaseLive` es
  intermitente). Rojo único: `quickprovision` `TestRunEndToEnd`, que agotó
  los 600 s esperando SSH del invitado real — el fallo ambiental documentado
  en un módulo sin diff.
- Incidencia ambiental adicional fuera del diff: la invocación del gate de
  `quickget-vm` quedó deadlockeada dentro del propio go tool (el binario de
  test había terminado; proceso sin hijos, sin sockets y sin actividad de
  syscalls durante >10 min, hubo que matarlo). El módulo pasó aislado en
  129,4 s con `-count=1`; tampoco tiene diff en este cambio.
- Auditoría estática del diff completo cerrada archivo a archivo sin
  defectos pendientes: política fail-closed, propagación `--dry-run` a
  quickemu-vm sin crear locks, supresión de escrituras incidentales,
  transporte `QE_CONF_OVERRIDES` consumido una sola vez y desinfectado del
  entorno, gramática qemu-img version-aware, ordenación total de
  paginación y envelope canónico 400/`INVALID_ARGUMENT` coherentes con
  `docs/quickemu-api.md` y `docs/cli/contract.md`.

## Sesión 5 — QE-021 completado: cobertura dry-run de toda la superficie de mutaciones

Estado: la expansión se implementa por familias con verificación WSL por
familia; este apartado se cierra con la verificación final pre-commit
registrada al final. QEVersion se mantiene en 5.4.0: completa la misma
entrega de feature aún sin publicar (master no pusheado).

Familias implementadas (todas con el mismo contrato: validación de
precondiciones visible sin ejecutar + enumeración del plan + cero
escrituras — sin locks, journals, eventos ni artefactos):

- **rename/move/linked-clone** (ops_lifecycle.go, main.go): validan
  colisiones de destino y VM parada antes de reportar targetDir/targetConf
  y la reescritura del conf; linked-clone reporta la cadena de backing sin
  crear overlay.
- **compact/resize-commit/rekey** (main.go, luks_rekey.go): resize-commit
  sondea la backing file con qemu-img; rekey reporta la rotación sin
  escribir la clave `.new`.
- **backup/restore/prune, import/OVA, autostart/shortcut/trash/wol**
  (backup.go, export.go, ova.go, ova_import.go, autostart.go, trash.go,
  wol.go): el import escanea el archivo en memoria (scanImportArchive
  refactorizado para devolver stats) sin extraer; OVA parsea el descriptor
  en memoria; wol reporta el objetivo del magic packet sin enviarlo.
- **Familia snapshot completa** (ops_snapshot.go, snapshot.go,
  ops_snapshot_mem.go): internos qemu-img (create/apply/delete), externos
  overlay (create/apply/fork/rename/consolidate/export/desc), alias para
  rename interno, register/unregister y los paths vmstate `--memory` en la
  CLI (snapmem.go): savevm/loadvm/delvm se validan (VM corriendo, qcow2,
  espacio) y se reportan sin tráfico de monitor; el arranque en frío
  `-loadvm` de una VM parada se planifica sin arrancar.

Invariantes transversales reforzados en la CLI (defensa en profundidad,
no solo por caller): `machineTransitionF` es no-op exitoso en dry-run y
`qeEvent` no escribe — ningún path presente o futuro puede filtrar estado
de máquina ni eventos al validar. Los follow-ups humanos de
`snapshot info/tree` tras create/apply/delete/consolidate se suprimen en
dry-run (ruido sobre el estado sin cambios).

Defectos reales encontrados por la auditoría estática de esta sesión y
corregidos en el mismo cambio:

- **`snapshot consolidate` no validaba leaves-only** (preexistente,
  200c127d2): el registro guarda el backing FILE en `Parent` pero la
  comprobación de hijos comparaba contra el TAG — nunca mordía, y
  consolidar un nodo intermedio hubiera huérfano las backing references
  de sus hijos. Regresión fijada en ambos modos (real y dry).
- **`snapshot-desc` sobre sidecar legacy `.snapshots/*.json` escribía en
  dry-run** — el plan solo cubría el path del registry; regresión fijada.
- Headline `Snapshotting/apply/removal` de los ops internos pasaba por
  `fmt.Println` directo rompiendo la pureza del envelope JSON (afectaba
  también al modo no-dry); ahora usa `info()` como el resto.
- Noop de apply-external (`disk_img` ya apuntaba al overlay) no llevaba
  marcador `dry` pese a ser una respuesta a `--dry-run`.
- Fixture de tests fail-closed migrado a `--hotplug-usb` (qespec,
  quickemu-cli): `rename` dejó de ser un ejemplo válido al ganar plan.
  Hotplug es estructuralmente permanente — la mutación ES el comando de
  monitor en vivo — junto a `disk-check --repair`.

Documentación sincronizada: `docs/cli/contract.md` (tabla de planes por
operación, superficie fail-closed restante, lista `dryRunOperations`
completa), `docs/quickemu.1.md` + `docs/quickemu.1` regenerado con pandoc
3.8.3 (`-s -f markdown-smart -t man` — la invocación se confirmó por
reproducción de cabeceras; el `.1` commiteado arrastraba deriva
preexistente que la regeneración sincroniza), CHANGELOG (cobertura + fix
de consolidate), `--capabilities` anuncia `snapshot` en dryRunOperations.

CI local: `act` v0.2.99 instalado en WSL con la imagen runner
catthehacker/ubuntu:act-22.04 descargada y Docker operativo; smoke test
end-to-end verde (workflow trivial con `actions/checkout@v4` + step shell
ejecutados dentro del contenedor) y red/node confirmados en la imagen —
`setup-go` podrá descargar toolchain en el run real. Los workflows son
envolturas finas sobre `qedev check`/`specs`, que ya corren nativos en
WSL — la verificación del gate sigue siendo la vía primaria (además los
tests qemu-dependientes se auto-skippean dentro del contenedor sin
qemu-img, así que el gate nativo WSL es estrictamente más fuerte) y act
queda como harness de fidelidad YAML disponible.

Verificación final pre-commit (copia WSL `~/qe-verify-final`, rsync
byte-exacto del árbol Windows; gate `qedev check` = vet+test+race+cover
por módulo):

- **21 módulos verdes**, incluidos los núcleos del cambio en modo race:
  `quickemu-vm` 345,3 s (77,3 % cobertura), `quickemu-cli` 212,1 s (77,8 %),
  `qespec` 101,5 s completo (81,1 % — incluye los contratos públicos de
  dry-run por familia), `quickemu-launch` 107,4 s, `quickemu-api` y el
  resto verdes/cacheados.
- `quickget-vm`: recurrencia del deadlock ambiental ya documentado del
  go tool en WSL (test binary terminado, proceso padre en `futex_do_wait`
  con 28 threads, sin hijos ni sockets — idéntica firma que la sesión
  anterior; se mató y el gate continuó). **Verde aislado con
  `-race -count=1` en 132,5 s** — no hay regresión de producto.
- `quickprovision` rojo con tres causas independientes, ninguna
  atribuible al diff (cero archivos del módulo o sus dependencias
  tocados):
  1. e2e (`TestLaunch`/`TestRunEndToEnd`/`TestRunEndToEndRealGuest`…) en
     cascada por `quickemu: not on PATH` — el rsync `--delete` de la
     copia elimina el `bin/` construido en Linux al no existir en el
     árbol Windows; lección de proceso registrada en HANDOFF (rebuild de
     `bin/` tras cada rsync si se quiere e2e real).
  2. **rotura determinista preexistente** del backlog no pusheado:
     `a157bfb1` añadió `boot_esp` a `dropConfKeys` de anaconda sin
     actualizar los tests — `TestProviderContractUniform` (clave
     desconocida en `knownConfKeys`) y `TestProviderMetaNew` (espera 5
     claves, hay 6). Fallaría igual en CI; queda fix separado pendiente.
  3. `TestProxmoxAnswerTOML` requiere python ≥ 3.11 (`tomllib`) y el WSL
     lleva 3.10 — dependencia ambiental sin skip honesto.
- Host limpio al terminar: sin QEMU residuales ni puertos 5930-5939
  ocupados (los e2e de provision nunca llegaron a bootar).

## Siguiente paso

1. Usuario: reactivar Actions en la pestaña Actions del fork (un click) y
   pushear — la cola local incluye los fixes de workflows, el fix de
   aislamiento de módulos (`fcda1061`) y los docs de auditoría.
2. ~~Workstream drift qespec~~ — RESUELTO en sesión 3 (ver sección arriba):
   curación completa commiteada, 11/11 tests de datos/plan verdes, más el
   fix de producto de shares extras (`4477e952`) que la investigación destapó.
3. Confirmar corridas de `go`/`ci`/`test-build-quickemu` — qespec debe quedar
   VERDE ya; los únicos rojos esperables son los tests ambientales de
   integración documentados (real-guest docker+qemu, flakes bajo carga).
4. ~~Implementación de huecos P0 confirmados de QE-01: dry-run transversal
   (QE-021), paginación (QE-018), filtros (QE-019)~~ — IMPLEMENTADO en sesión
   4 y CERRADO con la verificación final pre-commit registrada arriba (gate
   verde salvo `quickprovision` real-guest ambiental; commit con QEVersion
   5.4.0).
5. ~~Mapeo exacto de IDs QE-03/09/10 cuando se disponga del texto maestro~~
   — RESUELTO en sesión 4 con el backlog maestro proporcionado por el usuario.
6. Decidir estrategia de health checks de catálogo ante la limitación de
   schedules en forks (QG-084..096) — sigue siendo una decisión del usuario.


## Sesión 6 — QE-009/QE-01: cancelación uniforme real + CI local con act + fix de pins rotos

### Cancelación uniforme (QE-009 implementado de verdad)

La auditoría de la sesión reveló que la fila "OK" era una **fachada**:
existía el verbo `cancel` en quickemu-ops (con prueba de ownership y
SIGTERM) pero los workers journalizados de quickemu-vm:

1. **nunca registraban `workerPid`** — `opCancel` encontraba "no live
   worker", marcaba el journal `cancelled` y la operación seguía
   corriendo hasta completarse a espaldas del usuario;
2. no atrapaban SIGTERM — una señal real los mataba a mitad de escritura
   dejando artefactos corruptos y el journal en `cancelRequested` eterno;
3. nada mataba a los hijos qemu-img — conversores huérfanos escribiendo
   minutos tras la cancelación.

Implementación:

- `tools/quickemu-vm/cancel.go` — primitiva compartida: `armOpCancel`
  (registro + trap SIGTERM + contexto cancelable), `opCommand`
  (constructor de subprocesos ligado al contexto — race-free por
  construcción: un hijo lanzado tras el disparo muere en Start),
  `cancelWriter`/`cancelReader` (streams que abortan en un buffer),
  `opCancelCleanup`/`opCancelFinalize` (rollback de artefactos parciales
  con guardia de terminalidad: la finalización desarma la limpieza),
  `opCheckCancel` (puntos de chequeo cooperativos entre fases).
- `opSet` registra `workerPid` al crear el journal — sin esto nada
  señalaba jamás.
- Cableado en los 4 ops journalizados (export/import/ova-export/
  ova-import): streaming de archivo y extracción, conversiones qemu-img,
  verificación de checksums (que además pasa de `os.ReadFile` de imagen
  entera a streaming sha256 — mejora de memoria incluida).
- quickemu-ops endurecido: estados terminales unidireccionales también
  para done/fail (antes un worker tardío podía reescribir un `cancelled`
  confirmado); la confirmación del worker lee el journal tras el primer
  set y solo repite si quedó en `cancelRequested` (el caso SIGTERM
  externo) — sin ruido OP_FINISHED en stderr.
- Semántica completion-wins documentada: cancelación best-effort antes
  del commit point; si la operación terminó primero, reporta completion
  y el artefacto es completo o ausente, nunca a medias.
- API: `DELETE /v1/ops/{id}` delegando en el verbo real (409 en
  terminal, 405 en métodos no soportados); la postura de auth se
  revisó y no cambia (tokenless solo loopback/unix).

Verificación WSL (copia byte-exacta):

- `TestExportCancelCleansUpAndConfirms` — end-to-end real: workerPid
  registrado → `quickemu-ops cancel` señala → worker aborta en <1 s →
  archivo parcial eliminado → journal `cancelled`.
- `TestExportCompleteWinsLateCancel` — la carrera la gana completion.
- `TestOvaImportCancelKillsChildAndRollsBack` — doble qemu-img durmiente:
  el hijo muere con la cancelación (sin huérfanos) y el directorio de VM
  a medio importar desaparece.
- Suites completas verdes: quickemu-vm 11,4 s, quickemu-ops 1,2 s,
  quickemu-api (incl. `TestOpCancelEndpoint`, conflicto terminal,
  method-not-allowed) 1,1 s. vet+gofmt limpios.
- La revisión estática del diff encontró y corrigió antes del commit una
  carrera real del diseño inicial de tracking manual (cmd.Process nil
  entre registro y arranque → huérfano); el mecanismo final basado en
  `exec.CommandContext` la elimina por construcción.

### CI local con act — resultados y un bug real encontrado

- `act` v0.2.99 + imagen `catthehacker/ubuntu:act-22.04` ejecutan los
  workflows en contenedor Docker-in-WSL con checkout real.
- Run de `go.yml` sobre `f3c85b0e`: la mecánica funciona end-to-end
  (setup-go, build, qedev); 19 módulos OK; qespec/quickemu-launch/
  quickprovision rojos **por fidelidad de imagen** (sin qemu-img y demás
  dependencias de sistema — los runners GH tampoco las llevan: la
  verificación WSL nativa es estrictamente más fuerte para esos tests).
- Run de `ci.yml`: **descubrió un bug real preexistente** — el pin
  `actions/setup-go@4b73464bb391e405a14327b7d613ca9d90898b08` (v5) usado
  en 9 workflows (14 sitios) devuelve 404 upstream: ese SHA no existe en
  actions/setup-go y esos workflows fallarían igualmente en GitHub real.
  Fix separado: repin a `924ae3a1cded613372ab5595356fb5720e22ba16` (v6,
  el que go.yml ya usaba y act ejecutó con éxito).
- Re-run de `ci.yml` con el repin (commit 5b6f162c): **el fallo original
  desaparece** — setup-go resuelve, build corre, 12 steps verdes hasta
  muy avanzado el job. Dos fallos residuales ambientales de contenedor:
  (1) el paso "Enable KVM" ejecuta `udevadm` donde no hay demonio udev
  y cascada-skipea toda la suite de specs — contradecía su propio
  comentario de no-op; endurecido con guardia `[ -e /dev/kvm ]` en
  ci.yml y provision-deep.yml (commit b720dd40), lo que además habilita
  la fidelidad de act; (2) "Record spec stats" falló en cascada por la
  ausencia del report — se resuelve con (1). El step "Assert no residual
  processes" pasó dentro del contenedor.
- Follow-up de higiene cerrado (commit 4e499be9): TestEndpoints/
  TestVMCmdValidation de quickemu-api ya no pueden arrancar QEMU reales
  — PATH vacío vía isolateTools, contrato 200-con-error-envelope
  inalterado, suite verde con cero procesos QEMU antes/después.

## Sesión 7 — QE-02 host capability report + QE-020 batch operations

### QE-02 — Host Capability Report con razones (commit 7e8d2af4)

El mandato central del maestro para QE-02: el reporte debe explicar
POR QUÉ una característica no está disponible en vez de limitarse a
listar dependencias ausentes. Implementado en `--host-info` de forma
aditiva (no existe schema estricto de host-info, la extensión es
segura):

- `hostFacts` (hostcaps.go) sondea CPU (vendor/model/cores/threads/
  flags de virtualización, parseo de cpuinfo x86+ARM), memoria
  total/disponible, hipervisor y nesting WSL, toolchain qemu, firmware
  OVMF/AAVMF, display/audio/red.
- `evalFeatures` produce la matriz `features`: cada fila lleva
  `available` y, cuando no, `reason` machine-stable + `howTo`
  accionable. La escalera de aceleración distingue
  `cpu_virt_disabled` de `kvm_module_not_loaded` de
  `kvm_permission_denied` (sondeado abriendo /dev/kvm rw de verdad —
  los bits de stat mienten sobre ACLs) de `nested_virt_unavailable`
  cuando el propio host es un guest qemu/virtualbox, con el caso WSL
  nested-virt explícito.
- Invariante testado: toda fila no-disponible explica por qué.
  Verificación real en la WSL del usuario (nested virt activo):
  accel=kvm correctamente detectado.
- Fallo preexistente ajeno descubierto de paso:
  TestParseSnapshotFlagErrors falla en Windows limpio — no causado por
  este trabajo, pendiente de investigación propia.

### QE-020 — batch genérico CLI + API

Diseño: driver subproceso-por-VM. El meta-modo `--batch` intercepta
antes de parseArgs y reinvoca el mismo binario una vez por VM con la
ortografía single-VM — deliberado, no pereza: cada invariante por VM
(locks, transiciones de máquina, diario, planes dry-run, validación
fail-closed) es exactamente el comportamiento single-VM que los
contratos ya definen; una re-dispersión paralela en-proceso habría
tenido que re-probarlo todo contra los globals compartidos del CLI.
Batch es orquestación, no un segundo motor. quickemu-env sigue siendo
la orquestación declarativa (env.toml/DAG) — el batch es la superficie
ad-hoc.

- CLI: `--batch <op> [--dry-run] <conf...>` con whitelist de ciclo de
  vida (start/shutdown/stop/kill/pause/resume/reset/restart/status).
  Secuencial (orden de diario determinista, sin thundering herd) y
  siempre continue-on-error: un batch significa "aplicar a todos" y el
  envelope enumera cada VM pedida. rc 0 si todas OK, 1 si alguna
  falla, 2 en errores de uso. `--dry-run` se reenvía a cada hijo, así
  que el batch entero valida sin escribir.
- API: `POST /v1/batch` iterando el mismo motor por-VM que vm-cmd
  proxifica — mismas reglas de auth de escritura (403 sin token), 400
  en operación desconocida/lista vacía/>100 VMs/nombres inseguros,
  siempre 200 con el agregado: los fallos por VM son datos, nunca un
  abort.
- Tests: parseBatch unit (9 casos, quickemu-cli), e2e qespec con
  binarios reales (agregación, continue-on-error con conf fantasma,
  validación rc 2, salida humana, paso de dry-run con invariante
  no-write), endpoint API (auth, validación, agregación).

### Bug real encontrado por los tests de batch: propagación de errores

El primer run del test dry-run de batch descubrió un defecto
preexistente que afecta a TODO consumidor JSON, no solo a batch:
`actStart`/`actDryRun` construían el mensaje de error del envelope
desde stdout únicamente, pero quickemu-launch reporta las razones de
fallo por stderr (paridad Bash: los ERROR! deben quedar en stderr para
los contract callers). Resultado: una VM sin medios de arranque
reportaba el ruido truncado "Looks unused, booting from" (eco de
progreso con etiqueta vacía) en vez del real "You haven't specified a
.iso, .img or floppy image to boot from".

Fix (commit pendiente con este trabajo): `qelib.ToolBoth` — variante
que captura stderr manteniendo el tee en vivo hacia el terminal
(paridad intocada); `toolErrMsg` en el CLI prefiere las líneas ERROR!
del stderr capturado para `vm.started`/`vm.plan` con fallback a
stdout y al error de exec. Pin de regresión:
TestPlanFailureEnvelopeCarriesTheReason en qespec/dryrun_test.go.

## Sesión 8 — QE-09 convert de formato standalone (`--disk-convert`)

El hueco era explícito en el tracker: convert de formato ausente (compact
solo cubre qcow2→qcow2 internamente). Implementado como verbo `convert`
de quickemu-vm + flag `--disk-convert <fmt>` del CLI:

- Contrato conservador anti-destrucción: la imagen convertida es un
  fichero NUEVO junto al original (que queda intacto como rollback del
  usuario) y el conf repunta disk_img/disk_format solo tras éxito —
  nunca in-place como el swap de compact.
- Bordes fail-closed: fuentes LUKS rechazadas de plano (la conversión
  cross-format escribiría plaintext — LUKS-en-qcow2 es feature de
  qcow2; el camino explícito decrypt/rekey ya existe), misma-formato
  rechazado apuntando a compact, target existente nunca se machaca,
  cadena de backing se reporta como flattening en el plan (los targets
  quedan autocontenidos — la semántica de rollback cambia y el usuario
  debe verlo).
- Repunteo de conf conservador de estilo: disk_img explícito mantiene
  su spelling (relativo/absoluto) con la extensión intercambiada;
  implícito solo escribe disk_format. Claves presentes se reescriben
  in-place, ausentes se añaden; el resto del conf byte-idéntico.
- Integración transversal completa: plan dry-run no-write (registrado
  en dryRunCapableOps/mutatingVMOps + lista capabilities + contrato),
  lock exclusivo VM, guardia VM-parada antes de tocar qemu-img (test
  de guardia como resize/compact), envelope `vm.disk-convert`, códigos
  CONVERT_LUKS/CONVERT_EXISTS documentados, completions bash/fish/zsh,
  drift-guard de usage.go satisfecho.
- Tests: 7 unit quickemu-vm (escalera de validación con códigos de
  contrato vía envelope JSON — la lección de que die() escribe a
  stderr en modo humano y runTool solo captura stdout —, dry-run
  no-write incl. conf intacta y sin eventos, conversión real
  qcow2→raw con qemu-img verificando magic de formato, flattening de
  backing) + guardia running-VM + 3 e2e qespec a través del binario
  real con invariante QE-021 reforzado (state/lock/log/events).
  Verificación WSL: quickemu-vm 11.7s y quickemu-cli 13.8s verdes.

## Session 10 (2026-12-24) — master-text unlock: QE-051/053, QE-105/108, QE-011/012 cierre

El usuario entregó el texto maestro completo del backlog (560 QE + 825 GUI +
36 INT). Correcciones de prioridad importantes respecto a suposiciones
anteriores: hooks son **P2** (QE-438), no P1; QE-051="comparar capacidades
del host con requisitos de una VM", QE-053="pruebas de capacidad sin iniciar
una VM" — ambos cubiertos por `--check-host` esta sesión.

### Implementado y verificado end-to-end en WSL

- **QE-051/053 `--check-host`** (P1): matriz pura evalHostFit(conf, hostFacts)
  en quickemu-cli — ram fit vs total/available + mínimos guest-OS, vCPU
  overcommit (excede hilos / consume todos), cross-arch (binario ausente=fail,
  presente=warn TCG), EFI/SecureBoot/TPM presencia firmware, aceleración,
  virtiofsd para shares, display gráfico en host headless, bridge ip+tun,
  hugepages pool sizing exacto para la RAM pedida, visibilidad USB. Filas
  razonadas detail+howto (estilo Host Capability Report), rc 0/1 por
  runnability, envelope vm.host-check. 12 tests unitarios de matriz + smoke
  real positivo y negativo verificados (Windows 1G+tpm+hugepages detecta
  correctamente el pool vacío con el remedio exacto).
- **QE-012** (P0): qemuVersions {system-x86_64, system-aarch64, img} en
  --host-info, parseado de cada binario (smoke real: 6.2.0 en las tres).
- **QE-011** cierre: quickget `--version --format json` → envelope v1
  quickget.version; bare string preservado para scripts.
- **QE-108** (P0): qelib.ProfileValidate — whitelist canónica
  ProfileHardwareKeys (fuente única cli+qelib), validación por tipo real
  (MemMB, cpu_cores 1-512, bool estricto, charset pinning, sin chars de
  control); enforcement fail-closed en SaveProfile y ProfileImport.
- **QE-105** (P1): --profile-export (stdout, built-ins como plantillas) y
  --profile-import (nombre del filename, validación antes de tocar disco).
  Roundtrip verificado end-to-end: save→export→import→resuelve idéntico;
  import inválido rechazado sin escribir nada.

### Items del texto maestro ya cerrados en sesiones previas (mapeo de IDs)

QE-021 dry-run ✓, QE-009 cancelación ✓, QE-020 batch ✓, QE-02 host caps ✓
(QE-026..050 en la matriz de features), QE-084 health ✓ (QE-03 completo),
QE-09 disco ✓ (159-172,188,190,193 + convert/compact/resize), QE-10 snapshots
✓, QE-11 clonación+MAC ✓ (QE-225/226), QE-05 perfiles ✓ (094-105 salvo
herencia/comparación P2), QE-06/07 hugepages ✓ (QE-135), QE-01 contratos ✓
(001-025 salvo paginación/filtros P1 018/019).

### Follow-up identificado (no bloqueante)

- **Exposición API de host-check**: `/v1/vm/<n>/host-check` requeriría
  mover la sonda hostcaps de quickemu-cli a qelib (refactor grande) o
  introducir el patrón api→cli-binary inédito. Evaluar cuando QuickGUI
  lo necesite; la CLI cubre QE-051/053 completamente.
- **QE-018/019** (paginación/filtros P1): ya implementados en la API
  según código existente (pageParams/filterValues en query.go) —
  verificar cobertura CLI la próxima sesión.

### Verificación

qespec suite + módulos quickemu-cli/qelib/quickget-cli verdes en WSL.

## Session 10b — QE-110/111/112 perfiles + QE-172/173/189/191 discos

- **QE-110**: quickget --profile escribe profile="x" en el conf generado
  (rutas download y --create-config), validado contra inyección.
  Descubrimiento clave: el mecanismo de registro YA existía como clave
  conf consumida por applyPresets (conf-wins) — lo que faltaba era la
  escritura automática en creación.
- **QE-111 --profile-diff**: matriz pura evalProfileDrift, 4 tipos de fila
  (override=drift, match, conf-only, profile-default). rc 0 siempre —
  drift es customización legítima, no error.
- **QE-112 --profile-restore**: borra exactamente las claves drifted
  (la semántica conf-wins hace que borrar == restaurar), style-preserving
  (comentarios/orden sobreviven), idempotente, dry-run vía registro
  QE-021 (encontrado el gate central dryRunSupportedActions).
- **QE-172/173/189/191 --disk-audit**: backing rotos con VM dueño
  (rc 1), huérfanos excluyendo miembros de cadena, compartidos detectados
  también vía backing chains cruzadas (linked clones), candidatos de
  compactación documentados como estimación honesta (qcow2 no expone
  clusters liberados por el guest). Arrays JSON nunca null (QE-001).
  Smokes reales: cadena rota rc=1, intacta rc=0, shared/orphan correctos.

Verificación: módulos cli/qelib/quickget-cli/quickget-vm verdes en WSL,
qespec gate pendiente de incluir en esta tanda.

## Session 10c — protocolo de restauración snapshots + QE-361/362 agente

- **Cierre del hueco documentado QE-10** ("recuperación de restauraciones
  interrumpidas y verificación post-restore no forman protocolo end-to-end"):
  - Prevención: repointDiskImg ahora atómico (tmp+fsync+rename) — el modo
    de corrupción conf-rota-por-kill eliminado; create-external reordenado
    (registro ANTES del repoint) para que toda interrupción caiga en
    estado recuperable.
  - Verificación: apply pre-verifica la cadena destino (rechaza cambiar
    a backing roto — smoke: base eliminada → rc 1, conf intacta) y
    post-verifica la mutación releyendo el conf (verified en envelope);
    apply interno re-parsea la imagen tras qemu-img.
  - Recuperación: snapshot-verify detecta tip missing/unreadable/broken
    con guía exacta de recuperación nombrando ramas intactas (smoke real),
    auto-recupera overlays activos no registrados reconstruyendo el
    padre del header qcow2 (smoke: ghost registrado correctamente),
    reporta imágenes huérfanas informativamente.
- **QE-361/362**: qelib.AgentStateForProbe — vocabulario cerrado
  off|active|absent|no-channel|unknown en qelib (fuente única patrón
  HealthForState). vm.status JSON siempre lleva guest.agentState; el
  probe se salta en estados indecidibles (paused ya no cuelga --status
  4.5s); errores de verbos guest-* distinguen off de canal ausente.
  Matriz pura pineada en tests (17 filas). Schema vm-status documentado.

## Session 10d — QE-256/258/264/265 red y forwarding

Interpretación documentada (texto maestro no conservado en el historial;
glosas verificadas contra el código real antes de implementar):

- **QE-264 protocolo por regla**: el hueco real era que TODO forward
  emitía tcp+udp indiscriminadamente — un servicio udp-only secuestraba
  el puerto tcp (fuente de colisiones). Gramática host:guest[/proto] en
  qelib (fuente única launcher+CLI), retrocompatible byte-exacta;
  tokens malformados ahora avisan en launch en vez de desaparecer.
- **QE-258 persistencia de forwarding**: el hueco real era la ausencia
  de superficie de gestión — port_forwards solo se tocaba editando el
  conf a mano, sin validación. Verbos list/add/remove con validación
  compartida, rechazo de colisión de protocolos solapados (tcp+udp en
  mismo puerto sigue legal — verificado en smoke), escritura atómica
  que preserva comillas y comentarios trailing. Sin hotplug runtime:
  forwards son estado de user-netdev en arranque; mutación runtime
  semi-persistente sería la confusión que el item existe para evitar.
- **QE-256 reserva de rangos**: el hueco real — reservas por puerto
  mueren con el proceso dueño (pid fingerprint); imposible reservar
  persistentemente un intervalo para servicios del usuario. Ranges
  pidless con nombre en <registry>/ranges (formato en qelib), overlap
  rechazado, release exacto, honrado por launch en modo run Y plan
  (test pineado) y por find del propio registry.
- **QE-265 diagnóstico de reglas rotas**: --check-ports con 5 kinds —
  inert-network (footgun silencioso: port_forwards en modo bridge/
  none/passt/qenet jamás se renderiza), malformed, self-collision,
  cross-vm-collision (warn), host-occupied. rc 1 con errores.
  Smokes reales: ocupación extranjera detectada con bind real rc=1,
  baseline limpio rc=0, los 4 kinds activados en vivo.

Hallazgo de proceso: los heredocs python con 
 dentro de strings Go
corrompen literales (newline in string) — portranges.go necesitó
reparación; preferir write/edit tooling para ficheros con escapes.
