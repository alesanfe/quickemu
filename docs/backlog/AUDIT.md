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
| QE-01 API/CLI/contratos | **OK/PARCIAL** | Contrato JSON v1 versionado + códigos estables + API REST existen. Faltan dry-run global, cancelación uniforme, paginación |
| QE-02 Detección de host | PARCIAL | quickreport + detección en launch existen; falta Host Capability Report unificado JSON |
| QE-03 Ciclo de vida | OK/PARCIAL | Máquina de estados formal completa + autostart + migración en vivo existen (ver detalle abajo); salud unificada continua: parcial |
| QE-04 Suspensión | VERIFICAR | pausa QEMU trivial; guardado de estado RAM pendiente casi seguro |
| QE-05 Perfiles hardware | PARCIAL | quickprovision usa perfiles de provisión; perfiles de hardware reutilizables como tal: verificar |
| QE-06/07 CPU/RAM | PARCIAL | cores/ram en conf + pinning existe en launch; NUMA/hugepages ausentes |
| QE-08 Firmware/arranque | OK/PARCIAL | EFI/SecureBoot/TPM/boot_order/boot_esp existen; NVRAM backup: verificar |
| QE-09 Almacenamiento | OK/PARCIAL | resize/resize-commit/compact/disk-check/delete-disk/LUKS rekey existen; convert de formato standalone ausente; subcomando unificado: verificar texto maestro |
| QE-10 Snapshots | OK | árbol, verify, retención (policy+timer), fork, export, consolidate, memstate, aliases — todo existe; confirmar solo items exactos del maestro |
| QE-11 Clonación/migración | OK/PARCIAL | clone existe en quickemu-vm junto a delete/export/snapshots/create-disk + archive con hashes; regen MAC/identidad: verificar cobertura |
| QE-12 Red | OK/PARCIAL | quickemu-net (netns sin root) + registro central de puertos (quickemu-ports); bridge/VLAN/stats: parcial |
| QE-13/14/15 Display/audio/USB | PARCIAL | launch cubre selectores; enumeración USB y reglas persistentes pendientes |
| QE-16 Compartición/QGA | PARCIAL | virtiofs/9p/webdav/samba en launch + quickemu-qga existe; gestión multi-carpeta pendiente |
| QE-17 Quickget/catálogo | OK/PARCIAL | 393 familias, quickget-catalog con metadatos, cache, verificación; separación metadatos/lógica parcial; health checks de URLs sin CI |
| QE-18 Importación | PARCIAL | import existe (error codes IMPORT_*); detección de SO desde imagen: verificar |
| QE-19 Diagnóstico/logs | PARCIAL | journal de operaciones + quickreport; rotación/retención/métricas: parcial |
| QE-20 Seguridad | OK | threat model STRIDE + 14 mitigaciones implementadas y testeadas (tar-slip, PID reuse, etc.) |
| QE-21 Automatización | PARCIAL | TOML declarativo + quickemu-env (orquestación multi-VM con DAG); hooks/programación ausentes |
| QE-22 Plataformas | OK/PARCIAL | platform-matrix.md existe; linux amd64/arm64 + macOS + WSL documentados |
| QE-23 Pruebas | OK | 2482 tests + 21 fuzz + e2e provisioning real con QEMU; CI roto es el hueco crítico |
| QE-24 Distribución | PARCIAL | release.yml existe; nfpm/nix/tarballs heredados: verificar contra Go |
| QE-25 Herramientas aux. | OK/PARCIAL | 24 módulos con contratos propios; registro central de capacidades pendiente |

## QE-01 item-level (primer épico de Fase 1, verificado 2026-12-23)

| ID | Estado | Evidencia |
|---|---|---|
| QE-001 contrato JSON estable | OK | `docs/error-codes.md` — "JSON contract v1", códigos estables con retryable |
| QE-002 versión de esquema | OK | contract v1 explícito; API REST versionada `/v1/*` |
| QE-003 documentar comandos | PARCIAL | docs/cli + man pages; cobertura por revisar tool a tool |
| QE-004 códigos de salida normalizados | OK/PARCIAL | patrón uniforme: 2=uso/args inválidos, 1=fallo operativo, 0=ok (main.go de cli/vm); errores estructurados con code+retryable en envelope |
| QE-005 separar clases de error | OK | error-codes.md clasifica lock/plan/port/import/archive |
| QE-006 IDs únicos de operación | OK | journal de operaciones (`OPERATION_NOT_FOUND`, `op-* status`) |
| QE-007 eventos de progreso | PARCIAL | progreso en ops transaccionales; eventos streaming: verificar |
| QE-008 consultar estado de operación | OK | `op-* status` documentado en error-codes |
| QE-009 cancelar operaciones | OK | quickemu-ops journal incluye `cancel` (AGENTS.md: new/set/done/fail/status/watch/cancel) |
| QE-010 consulta de capacidades | OK | `GET /v1/capabilities` en quickemu-api/endpoints.go (verificado 2026-12-23) |
| QE-011/012 versiones | PARCIAL | --version en tools; exposición JSON unificada pendiente |
| QE-013..017 salida JSON por dominio | PARCIAL | API REST cubre VM/cmds; storage/red/catálogo JSON: parcial |
| QE-018 paginación | AUSENTE | — |
| QE-019 filtros | AUSENTE/VERIFICAR | — |
| QE-020 batch CLI | PARCIAL | quickemu-env orquesta multi-VM; batch genérico: verificar |
| QE-021 dry-run | PARCIAL (confirmado) | `--dry-run`/`--echo` es global como flag pero solo actúa en el path de launch (actDryRun → plan QEMU), `config migrate` y `snapshot-policy` (vía `--dry`). Operaciones mutantes (delete/resize/export/clone/backup/snapshot) NO tienen dry-run — hueco real si el item exige cobertura transversal |
| QE-022 preview comando QEMU | OK (confirmado) | `actDryRun` (lifecycle.go:394) ejecuta quickemu-launch y vuelca el argv QEMU completo sin arrancar; en `--format json` emite envelope `vm.plan` (execution-plan schema). Documentado en quickemu.1.md:193 |
| QE-023/024 compatibilidad clientes | PARCIAL | versionado v1 existe; negociación: pendiente |
| QE-025 OpenAPI/JSON Schema | PARCIAL | JSON Schema formal SÍ para el contrato CLI: schemas/v1/ tiene 11 schemas (capabilities, catalog, error, execution-plan, vm-status…). Sin spec OpenAPI para la API REST (solo docs/quickemu-api.md en prosa) |

## QE-03 ciclo de vida — auditoría por capacidades (2026-12-23, pendiente mapeo a IDs maestros)

Sin el texto del backlog maestro no se pueden fijar los QE-NNN exactos; las
filas son las capacidades del dominio con evidencia verificada en código.
**El resumen por épico estaba desactualizado: autostart y buena parte de la
máquina de estados YA existen.**

| Capacidad | Estado | Evidencia |
|---|---|---|
| start/stop/kill/shutdown(ACPI)/powerdown/reset/pause/resume | OK | `dispatchLifecycle` en quickemu-cli/dispatch.go:34 |
| Máquina de estados formal | OK | state_machine.go — 15 estados, tabla de transiciones, registro persistido `<vm>.state.json`, evento `vm.transition` por salto, reconcile en boot contra pidfile/runtime.json/sockets |
| Distinción crash vs stop solicitado | OK | reconcileStale (state_machine.go:225) — pidfile stale con estado grabado "stopping" es stop completado; con estado live es crash (SIGKILL/OOM/reboot) |
| status con ops permitidas + invitado | OK | status.go — state + allowedOps (qelib.AllowedOps, fuente única compartida con la API) + direcciones QGA best-effort |
| list_vms | OK | status.go actListVMs — dedupe por basename, texto y JSON |
| autostart | OK — **corrige resumen épico** | quickemu-vm/autostart.go — unidad systemd user con hardening (validVMName, rechazo de chars de control, quoting systemd/desktop). Solo Linux (systemd user) |
| Wake-on-LAN | OK | quickemu-vm/wol.go, acción `wol` |
| Migración en vivo | OK | `--migrate <uri>`/`--migrate-blk`/`--migrate-status` (migrate_live.go) |
| Eventos de ciclo de vida | OK | events.go — `vm.transition` estructurado + acción `events_read` |
| doctor / verificación de invariantes | OK | doctor.go — vmVerifyInvariants: running/paused exigen pidfile+runtime.json; stopped no debe tener pidfile stale |
| Healthcheck multi-VM | OK (en orquestación) | quickemu-env `[[healthcheck]]` tcp/ssh/qga-ping con timeout/retries |
| Estado de salud UNIFICADO por VM | PARCIAL | doctor es bajo demanda y por VM; no hay campo health continuo en `vm.status` ni agregado en API — confirmar alcance exacto contra el item maestro |

## QE-09 almacenamiento — auditoría por capacidades (2026-12-23)

| Capacidad | Estado | Evidencia |
|---|---|---|
| resize | OK | opResize (quickemu-vm/main.go:328) — qemu-img resize, VM parada obligatoria, LUKS-aware |
| resize-commit (merge a backing) | OK | opResizeCommit — rechaza discos sin backing file (NO_BACKING) |
| compact | OK | opCompact — qemu-img convert + swap atómico, evento `vm.disk-compacted` |
| disk-check / repair | OK | opDiskCheck — `--output=json` parseado, `--repair` → `-r all`; errores de check son finding (healthy=false), no fallo de transporte |
| delete-disk / create-disk | OK | opDeleteDisk con pid guard; `create-disk` flag registrado en args_norm.go:83 |
| LUKS rekey | OK | luks_rekey.go — rotación de master key con copia de recuperación hasta verificar |
| convert de formato standalone (qcow2↔raw↔vmdk) | AUSENTE probable | no hay comando dedicado; compact convierte al MISMO formato internamente — confirmar si el item maestro lo exige |
| Comando unificado de disco | VERIFICAR | las ops existen como flags individuales del CLI (`--disk-resize` etc.), no como subcomando `disk` con verbos — depende del texto exacto del item |

## QE-10 snapshots — auditoría por capacidades (2026-12-23)

**El resumen por épico estaba desactualizado: árbol, retención y validaciones
YA existen.** El dominio es de los más completos del repo.

| Capacidad | Estado | Evidencia |
|---|---|---|
| create/apply/delete/list/info (paridad upstream) | OK | dispatchSnapshotDisk + ops de quickemu-vm |
| Árbol de snapshots | OK — **corrige resumen épico** | snapshotTree (snapshot.go:450) — cadena backing activa, texto y JSON |
| verify de cadena | OK — **corrige resumen épico** | snapshotVerify (snapshot.go:474) — overlay existe + backing real==padre registrado, detección de ciclos, overlays compartidos, prune de aliases huérfanos |
| Retención / política | OK — **corrige resumen épico** | snapshot-policy (ops_snapshot_mem.go:162) — spec `snapshot_auto` en conf, períodos con keep, verbos run/status/units, genera timer systemd user, `--dry` |
| fork/branch | OK | snapshotFork — branch desde snapshot externo y switch; internos rechazados con instrucción |
| rename/desc/aliases | OK | snapshot-rename, snapshot-desc, snapAliasRead/Write |
| export (materializar VM standalone) | OK | snapshot-export — disk.qcow2 fresco + conf repunteada; `--linked` conserva overlay; internos rechazados |
| consolidate | OK | snapshotConsolidate — commit de overlay hoja en su padre |
| snapshots de memoria (vmstate vivo) | OK | snapmem.go — savevm/loadvm/delvm vía monitor, snapshotIsMem enruta apply/delete |
| register/unregister de snapshots de monitor | OK | opSnapshotRegister (QE-021 interno) — sidecar para snapshots creados por savevm |
| Validaciones extra | OK | ciclo de grafo, overlay duplicado, aliases huérfanos, rechazo de padres internos en fork |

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
4. Implementación de huecos P0 confirmados de QE-01: dry-run transversal
   (QE-021), paginación (QE-018), filtros (QE-019).
5. Mapeo exacto de IDs QE-03/09/10 cuando se disponga del texto maestro —
   las tablas de capacidades de arriba ya fijan la evidencia.
6. Decidir estrategia de health checks de catálogo ante la limitación de
   schedules en forks (QG-084..096).
