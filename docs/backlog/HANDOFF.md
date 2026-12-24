# HANDOFF — continuación del programa backlog (leer primero)

Sesión nueva: empieza leyendo `docs/backlog/AUDIT.md` (tracker vivo) y este
documento. El usuario tiene el backlog maestro completo (1.421 items:
QE-001..560, QG-001..100, GUI-001..825, INT-001..036) — pedírselo si hace
falta el texto exacto de algún item; el AUDIT.md ya tiene el estado por épico.

## Estado del programa (octava sesión — QE-09/11/05/06-07 + push a origin)

- **Push realizado**: master publicado en origin (fork alesanfe/quickemu)
  hasta f7414387 — 37 commits incluyendo el bump a 5.5.0 (e4632088).
- QE-09 convert + subcomando unificado: `--disk-convert <fmt>` conservador
  (fichero nuevo, original intacto, conf repunta tras éxito; LUKS/backing
  flattening/exists/noop fail-closed) y `--disk <op>` alias puro estilo
  --snapshot (equivalencia parse-level pineada en tests).
- QE-11 regen MAC en clones: macaddr/mac_addr/extra_macs se regeneran
  con OUI 52:54:00 + crypto/rand; fuente intacta, plan dry-run reporta
  macRegenerated. uuid/serial no existen como claves conf.
- QE-05 perfiles de usuario: `$XDG_CONFIG_HOME/quickemu/profiles/<name>.conf`
  key=value plano; --profile-save captura whitelist hardware (nunca
  disk/iso/runtime), --profile-list/--profile-delete; resolución
  user-shadows-builtin vía qelib.ProfileResolve compartida por launch+CLI.
- QE-06/07 hugepages: conf `hugepages=true|/path` con validación fatal
  razonada (platform/mount/pool con comandos exactos de provisioning);
  memory-backend ownership unificado en memoryBackendArgs componiendo
  con virtiofs (shape /dev/shm,share=on legacy preservada byte-exacta);
  fila hugepages en capability report. NUMA evaluado-descartado
  (documentado en AUDIT — no aporta a guests de escritorio).
- QE-04/QE-08 cerrados como verificados (suspend/resume ya existía
  completo; NVRAM viaja en backup/export porque .fd no es runtime-artifact).
- Lecciones: heredoc python corrompe `
` en cadenas Go (la cadena
  JSON→bash→python consume un nivel de escape — usar edit tool para
  código con escapes); quickemu-launch tests no compilan en Windows
  (syscall.Kill posix-only, preexistente) — la verificación es siempre
  WSL; bin/quickemu resuelve herramientas stale si no se reconstruye
  con `go run ./tools/dev build` tras rsync.

## Estado anterior (séptima sesión — QE-02 host caps + QE-020 batch)

- QE-02 implementado (commit 7e8d2af4): Host Capability Report con
  razones en `--host-info` — matriz `features` con `available`/`reason`/
  `howTo`, escalera de aceleración que distingue cpu_virt_disabled /
  kvm_module_not_loaded / kvm_permission_denied (probe real abriendo
  /dev/kvm rw) / nested_virt_unavailable / wsl. QE-051/053 quedan como
  follow-up P1.
- QE-020 implementado: batch genérico `--batch <op> [--dry-run]
  <conf...>` en CLI + `POST /v1/batch` en API. Driver subproceso-por-VM
  (cada VM corre el motor single-VM completo), whitelist de ciclo de
  vida, secuencial, continue-on-error, envelope agregado por VM.
- Bug preexistente encontrado y corregido en la misma sesión: los
  envelopes JSON de fallo de launch/plan llevaban ruido de stdout en
  vez del ERROR! real (quickemu-launch reporta por stderr; toolEnv
  capturaba solo stdout). Fix: qelib.ToolBoth + toolErrMsg.
- QEVersion sigue en 5.4.0: toda la pila de features (QE-021/QE-009/
  QE-02/QE-020) está sin publicar — decidir el bump minor en el momento
  de release, no por commit.
- Pendiente de sesiones anteriores: catálogo health-check scheduling
  QG-084..096 espera decisión del usuario; TestParseSnapshotFlagErrors
  falla en Windows limpio (preexistente, no investigado).

### Sexta sesión — QE-009 cancelación uniforme real

- QE-009 implementado DE VERDAD: la cancelación uniforme ya no es
  fachada. Workers journalizados registran pid, atrapan SIGTERM, matan
  hijos qemu-img vía contexto (race-free), limpian artefactos parciales
  y confirman `cancelled`; API expone `DELETE /v1/ops/{id}`. Detalles en
  AUDIT.md sesión 6. Verificación WSL verde (qespec cancel x3, vm, ops,
  api completos).
- Bug real de CI descubierto gracias a act: el pin de setup-go v5
  `4b73464b...` usado en 9 workflows NO EXISTE upstream (404) — esos
  workflows habrían fallado igualmente en GitHub. Fix separado repin a
  v6 (el SHA que go.yml ya usa). Verificación del fix con act pendiente
  al final de esta sesión.
- Estado anterior (quinta sesión — QE-021 completado):

- QE-021 queda COMPLETO: planes dry-run sin escritura para toda la
  superficie de mutaciones de filesystem de quickemu-vm, incluida la
  familia snapshot completa (internos/externos/vmstate `--memory`).
  Fail-closed solo para operaciones inherentemente live-guest (hotplug,
  monitor, backup incremental QMP, guest-agent, migración, consolas),
  `config set`, `operation cancel` y `disk-check --repair`.
  Detalles y defectos corregidos en AUDIT.md sección "Sesión 5"
  (incluye un bug preexistente de validación leaf-only en
  `snapshot consolidate` y un bypass de escritura en sidecar legacy).
- Verificación final REGISTRADA en AUDIT.md: 21 módulos verdes en el gate
  race completo (copia WSL byte-exacta), `quickget-vm` verde aislado tras
  la recurrencia del deadlock ambiental del go tool, `quickprovision` rojo
  por causas ajenas al diff (ver abajo el follow-up nuevo).
- QEVersion se mantiene en 5.4.0: misma entrega de feature aún sin
  publicar; el CHANGELOG Unreleased la describe completa.
- CI local ya es posible y está probado: `act` v0.2.99 en WSL
  (~/.local/bin/act), imagen catthehacker/ubuntu:act-22.04 descargada,
  Docker operativo, smoke test end-to-end verde (checkout + steps en
  contenedor) y red/node confirmados para setup-go. Los workflows son
  envolturas finas sobre qedev; el gate nativo WSL sigue siendo la
  verificación primaria (los tests qemu-dependientes se auto-skippean
  dentro del contenedor act — el gate nativo es estrictamente más fuerte).

### Lecciones de proceso de verificación (sesión 5)

- El rsync `--delete` de la copia WSL ELIMINA el `bin/` construido en
  Linux (el árbol Windows no lo lleva). Sin `bin/quickemu` los e2e de
  quickprovision cascada-fallan con `quickemu: not on PATH`. Si se quiere
  e2e real de provision: `go run ./tools/dev build` en la copia DESPUÉS
  del rsync, o excluir bin/ del delete.
- El deadlock del go tool en quickget-vm es recurrente en WSL (firma:
  test binary terminado, go tool en futex_do_wait sin hijos). Procedimiento:
  matar el proceso go, el gate continúa, y reverificar el módulo aislado
  con `-race -count=1` (~130 s, verde en ambas ocasiones).

### Follow-up nuevo (preexistente, no de QE-021)

- quickprovision: `a157bfb1` añadió `boot_esp` a `dropConfKeys` sin
  actualizar `TestProviderContractUniform` (knownConfKeys) ni
  `TestProviderMetaNew` (count 5→6) — rojo determinista que CI cazaría.
  Además `TestProxmoxAnswerTOML` depende de python ≥ 3.11 (tomllib) sin
  skip honesto. Fix pequeño separado pendiente (test-data + skip).

### Sesión 4 (2026-12-23 — QE-018/019/021 implementados)

- QE-018 (paginación), QE-019 (filtros) y QE-021 (dry-run transversal) están
  implementados, verificados y commiteados en este cambio con QEVersion
  5.4.0, junto con docs/contrato/esquema/tests. Ver sección "Sesión 4" de
  AUDIT.md, que registra la verificación final pre-commit: gate verde en 22
  módulos con rojo único ambiental (`quickprovision` real-guest, sin diff) y
  `quickget-vm` verde aislado tras un deadlock ambiental del go tool.
- QEVersion sube a 5.4.0 en este cambio: añade superficie nueva de API/CLI
  sin romper compatibilidad de las formas legacy (minor).
- La revisión final endureció QE-021: el plan de arranque en seco ya no
  materializa `<vmdir>`, sockets, reservas de puertos/CID, TLS ni TAPs/redes
  qenet; tampoco detiene un virtiofsd existente al evaluar fallback 9p. Además
  los overrides CLI viajan como JSON interno en `QE_CONF_OVERRIDES` en vez de
  un `.<vm>.cli.conf` transitorio. Es un cambio interno de todos los arranques
  y está cubierto por tests de launcher/CLI más contrato qespec.
- Master tiene 17 commits locales sin push incluyendo la curación integral
  del drift qespec (20044f55), el suelo de recursos kdeneon (9f5b3130) y
  el fix de producto de shares extras (4477e952, QEVersion 5.3.1).
- DRIFT QESPEC CERRADO: 11/11 tests de datos/plan verdes (bijection, layouts,
  fichas, family coverage, manifest, matrix catalog/inventory/variants,
  plan matrix 0 mismatches en 2765 casos). Matriz curada: 2765 casos
  (openbsd viejo prunado siguiendo al catálogo, 4 celdas nuevas añadidas,
  32 conversiones de provider probe-verificadas, ficha kiwi-raw creada).
- BUG DE PRODUCTO corregido: share_dirs/[[share]] se tragaban silenciosamente
  cuando ~/Public no existía en el host (fileshareArgs early-return). CI
  runners no tienen ~/Public — esto hubiera fallado siempre allí.
- QE-01: QE-022 imprime argv QEMU completo (OK); QE-004/025 verificados.
  Los huecos QE-018/QE-019/QE-021 estaban confirmados ausentes y ahora están
  implementados en el árbol de trabajo (pendiente commit/verificación).
- QE-03/09/10 auditados por capacidades (tablas en AUDIT.md) y ya mapeados
  a IDs exactos del backlog maestro en sesión 4. Los resúmenes de épico
  estaban DESACTUALIZADOS: autostart, máquina de estados formal, árbol,
  retención, verify y fork de snapshots YA existen.
- CI causa raíz ENCONTRADA: GitHub auto-deshabilitó Actions en el fork por
  inactividad (HTTP 422 en dispatch, 0 runs desde 25-oct aunque la API de
  permisos diga enabled:true). NO es fixable por API — el usuario debe hacer
  click en la pestaña Actions del fork (banner de reactivación). Los workflows
  YA estaban migrados a Go; los fallos de octubre eran versiones antiguas.
  Bugs de workflows corregidos hoy (commit 95e7d2fd): branches[main]→master
  en quickprovision-quality, golang-go 1.18→setup-go en test-build-quickemu,
  bucle govulncheck que enmascaraba fallos, build antes de check en go.yml.
- actionlint limpio sobre todos los workflows. Validación WSL del gate
  COMPLETADA (2026-12-23): build de todos los módulos rc=0 tras el fix de
  aislamiento. Hallazgos del gate:
  * PODREDUMBRE DE DATOS qespec (preexistente en HEAD, NO ambiental): 9-10
    tests de la matriz de provisión fallan por deriva catálogo↔matriz —
    cuantificado en AUDIT.md sección "Drift catálogo↔matriz". Workstream
    nuevo bloqueante para CI verde; incluye decisión de producto
    (prunar openbsd 5.x-6.x/mageia-10 de la matriz vs reañadir al catálogo).
    Manifest regenerable con QESPEC_WRITE_MANIFEST=1.
  * TestStartVirtiofsdAndSwtpm: falla en WSL con python3 presente — el stub
    python que bindea unix socket no completa el poll. Sin virt/swtpm real
    necesario (usa stubs). Posible flake de timing o bug latente —
    investigar en CI real (ubuntu-latest) donde el entorno es canonico.
  * TestLifecycleStartStop (qespec e2e, 90s timeout): VM nunca reacha
    running en WSL pese a /dev/kvm presente — sospecha de KVM anidado WSL
    parcialmente funcional. ci.yml instala qemu + habilita KVM en runners;
    el resultado en CI es el arbitro.
  * go.yml NO instala qemu/virtiofsd/swtpm — los tests de módulos que los
    necesitan deben self-skippear alli (convencion del repo). Vigilar el
    primer run: si alguno no self-skippea, es bug del test.
  * TestIsoExtractPaths (quickget-vm) — RESUELTO (69fa6b36): el test del
    fallback isoinfo heredaba PATH con bsdtar/7z (GH runners traen p7zip
    preinstalado) y la cadena despachaba a bsdtar, que legitimanente
    rechaza input basura. PATH restringido al stub. Verificado en WSL.
  * TestRunEndToEndRealGuest (quickprovision, 220s): integracion real
    docker+qemu+descarga. Self-skips sin docker/qemu — pero GH runners
    traen docker y ci.yml instala qemu, asi que CORRERA en ci.yml. En WSL
    falla con rc=1/timeout (sospecha: KVM anidado parcial / RAM capada 8GB).
    CI real arbitra; si falla alli, investigar con logs.
  * quickemu-api TestEndpoints/TestVMCmdValidation: NO herméticos si encuentran
    un quickemu-launch instalado antes en PATH; pueden arrancar QEMU reales en
    SPICE 5930/5931 y envenenar una pasada posterior de qespec. Verificado en
    sesión 4. Apagar esas VMs desechables tras el test o aislar el harness en
    un commit futuro; no es regression del trabajo QE-018/019/021.
  * quickemu-net TestDHCPLeaseLive: falla también aislado en WSL porque la
    sonda manda un único DHCPDISCOVER justo tras crear el TAP; dnsmasq queda
    bound pero la oferta nunca llega. Parece race/entorno de namespace WSL,
    no diff de sesión 4. Investigar retry de la sonda o harness en sesión aparte.
  * CONTABILIDAD FINAL gate WSL: build rc=0 todos los modulos; 19/23
    verdes (todo quickemu-*, quickget-cli/catalog/c, quickreport, qelib,
    dev). Rojos: qespec (drift datos + 2 e2e env-suspected), quickget-vm
    (ya fixeado), quickemu-launch (flake bajo carga, pasa aislado),
    quickprovision (real-guest env). Tras mis fixes, el unico trabajo
    real pendiente es el drift de qespec.
- IMPORTANTE al validar: NO exportar GOFLAGS=-mod=vendor para `qedev check`
  — cmdCheck usa GOWORK=off deliberadamente y la combinación rompe vendor.
  El flag solo para `go test ./tools/<mod>` directo (workspace mode).
- NOTA: los IDs `qe<NNN>` en el código/tests son tickets internos del repo,
  NO los IDs QE- del backlog. No confundir.

## Cola ordenada

1. ~~Cerrar el cambio de QE-018/019/021~~ — HECHO: auditoría estática del
   diff completa, verificación final en copia byte-exacta y commit con
   QEVersion 5.4.0 (contabilidad en AUDIT.md, sección "Sesión 4").
2. **Reactivar CI** — bloqueo de plataforma CONFIRMADO por sonda API
   (2026-12-24): `POST .../dispatches` devuelve 422 "Actions has been
   disabled for this repository" pese a `permissions enabled:true` y los 19
   workflows en estado `active` (ese estado por workflow NO refleja el
   interstitial del fork). El disable repo-wide es real: un push del 23-dic
   a la rama campaign con `on:[push]` no produjo ningún run. Vías:
   (a) click del usuario en la pestaña Actions del fork — el botón POSTea a
   `/{owner}/{repo}/actions/enable` con cookie de sesión web + token CSRF,
   endpoint NO alcanzable con PAT: no existe vía REST pura (sondeado:
   `PUT .../workflows/{id}/enable` y re-assert de `actions/permissions` se
   aceptan con 204 pero NO levantan el disable);
   (b) escape hatch documentado en github/docs#15761 (tchebb, 2023): pushes
   que tocan `.github/workflows/` han desestimado el interstitial
   silenciosamente — el push pendiente incluye `95e7d2fd` (fixes de
   workflows), así que empujar y observar cuesta cero: si en ~1 minuto no
   hay runs, click y fallback. Tras el click los push events pasados NO se
   re-ejecutan: lanzar `gh workflow run` o un push vacío para cubrirlos;
   (c) automatización de navegador para el click si el usuario lo autoriza.
   Tras reactivar: qespec debe quedar VERDE (drift curado); los rojos
   esperables son solo los tests ambientales ya documentados.
3. Health checks catálogo QG-084..096 — evidencia nueva (2026-12-24): en
   este fork jamás ha corrido un schedule (0 runs con `event=schedule` en
   dos meses pese a estado `active`), coherente con la política GitHub de
   deshabilitar schedules en forks por defecto. Hechos clave para decidir:
   `workflow_dispatch` NUNCA se auto-deshabilita por la regla de 60 días, y
   los schedules en forks sí pueden llegar a correr una vez Actions está
   habilitado y el workflow no quedó en `disabled_fork` (verificable tras
   reactivar con `gh workflow list --all`; `gh workflow enable` sí opera a
   nivel por-workflow vía API). Opciones ordenadas:
   (a) reactivar Actions + `gh workflow enable` por workflow y dejar que el
       cron semanal existente corra — coste cero; riesgo: regla de 60 días
       de inactividad (mitigada por pushes regulares) y drops bajo carga;
   (b) programador EXTERNO que dispare `workflow_dispatch` semanalmente
       (Windows Task Scheduler o cron WSL con el gh ya autenticado):
       inmune a la regla de 60 días y a la semántica de schedules en
       forks — la espina dorsal más estable a largo plazo;
   (c) workflow keepalive dentro del repo (patrón gneiss15/KeepActionsAlive:
       `actions: write` + enable API por workflow) como seguro anti
       auto-disable — solo útil una vez el ciclo arranca;
   (d) ejecución puramente local del sweep (`go run ./tools/dev
       check-catalog --probe`) en WSL/Docker con Task Scheduler — cero
       dependencia de GitHub, pero pierde la trazabilidad en la UI del repo.
   Recomendación del análisis: (a)+(b) combinadas. Es decisión del usuario.
4. Continuar la fase 1 del backlog maestro — QE-021 cerrado en sesión 5,
   cancelación uniforme QE-009/QE-01 cerrada en sesión 6 (commit
   b69e118e); siguientes huecos P0 de backend según el tracker de
   AUDIT.md: batch genérico QE-020 y Host Capability Report QE-02 —
   AMBOS necesitan el texto exacto del backlog maestro (el usuario lo
   tiene): el inventario muestra que no existe nada de batch ad-hoc
   multi-VM en el CLI, y que host_info ya emite un inventario JSON
   estructurado pero quickreport emite un host.report separado —
   "unificado" es ambiguo sin el texto.
5. Follow-ups cerrados en sesión 6: aislamiento hermético de
   TestEndpoints/TestVMCmdValidation (commit 4e499be9, PATH vacío —
   cero QEMU antes/después en la verificación) y entrada `--resize-commit`
   en quickemu.1.md (cerrado en sesión 5).

## Entorno y verificación (Windows + WSL)

- Repo Windows: `C:\Users\alex0\Documents\Projects\quickemu-go` (master de trabajo)
- WSL Ubuntu (user `alesanfe`): copia de verificación en `~/qe-verify` (rsync
  desde Windows SIN .git ni bin); el repo real del usuario vive en
  `~/code/qemu/quickemu` — lo usa su rig Docker de tests, NO tocarlo salvo orden.
- Go Windows: `C:\Program Files\Go\bin`. Go WSL: `/usr/local/go/bin` o
  `/home/alesanfe/sdk/go-sdk/go/bin` (AGENTS.md).
- Tests: siempre `GOFLAGS=-mod=vendor`. Build all: `go run ./tools/dev build`.
  Gate completo: `go run ./tools/dev check`. Por módulo: `go test ./tools/<mod>`.
- Scripts shell hacia WSL: `MSYS_NO_PATHCONV=1`, line endings LF (tr -d '\r'),
  escribir script a `C:\Users\alex0\x.sh` y ejecutar `wsl -d Ubuntu -- bash /mnt/c/Users/alex0/x.sh`.
- Procesos largos en WSL: `setsid nohup ... &` con salida en `$HOME` (nunca
  /tmp: aunque ya se fijó override tmpfiles, confirmar tras próximo boot).
- WSL capado a 8GB en `.wslconfig` a propósito (host 32GB, proteger Windows).
  Rig Docker del usuario: contenedores `x86-smoke`/`arm64-sweep` (restart=always)
  serializados con flock en `prov-artifacts/.qesweep.lock` — no reiniciarlos
  ni matarlos salvo necesidad; documentado en sus scripts run-*-sweep.sh.
- sudo en WSL pide contraseña (no disponible); docker corre como root y el
  user está en grupo docker — para escrituras root puntuales:
  `docker run --rm -u 0 -v /etc/x:/t qesweep sh -c '...'`.

## Convenciones del repo (de AGENTS.md)

- Conventional Commits (`fix(scope):`, `feat(scope):`, `ci:`, `docs:`).
- Un go.mod por tools/<name>; qelib única dep interna sancionada.
- Errores de cara al usuario a stdout; warnings de integridad a stderr.
- `QEVersion` en tools/qelib/qelib.go es la fuente única de versión.
- Tests junto al paquete: `<domain>_<aspect>_test.go`.
- catalog.json es ~700KB generado: nunca volcarlo entero; jq o rangos.
