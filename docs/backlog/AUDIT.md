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
| QE-03 Ciclo de vida | PARCIAL | launch/proc/qmp/qga cubren mucho; falta estado de salud unificado y autostart |
| QE-04 Suspensión | VERIFICAR | pausa QEMU trivial; guardado de estado RAM pendiente casi seguro |
| QE-05 Perfiles hardware | PARCIAL | quickprovision usa perfiles de provisión; perfiles de hardware reutilizables como tal: verificar |
| QE-06/07 CPU/RAM | PARCIAL | cores/ram en conf + pinning existe en launch; NUMA/hugepages ausentes |
| QE-08 Firmware/arranque | OK/PARCIAL | EFI/SecureBoot/TPM/boot_order/boot_esp existen; NVRAM backup: verificar |
| QE-09 Almacenamiento | PARCIAL | quickemu-ops cubre delete/export transaccionales; resize/convert/compact como comando unificado: verificar |
| QE-10 Snapshots | OK/PARCIAL | parity con upstream (create/apply/delete/info); falta árbol, retención, validaciones extra |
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
| QE-004 códigos de salida normalizados | VERIFICAR | error.code existe; exit codes uniformes por confirmar |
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
| QE-021 dry-run | OK/PARCIAL | flag global `--dry-run`/`--echo` en quickemu-cli (args_parse.go:125); cobertura por operación no-launch: verificar |
| QE-022 preview comando QEMU | OK/PARCIAL | `--echo` (alias de dry-run) imprime en vez de ejecutar — verificar que incluye argv QEMU completo |
| QE-023/024 compatibilidad clientes | PARCIAL | versionado v1 existe; negociación: pendiente |
| QE-025 OpenAPI/JSON Schema | VERIFICAR | docs/quickemu-api.md extenso; schema formal por confirmar |

## Huecos críticos transversales (bloquean todo lo demás)

1. **CI muerto** — los workflows heredados testean Bash inexistente; `go.yml`
   nunca ha corrido. Sin CI, cada merge arriesga regresiones como las 3
   corregidas el 2026-12-23 (boot_esp/boot_order, ubuntu-core, syscall.Kill).
   Es la tarea que más valor da por esfuerzo en todo el backlog.
2. **Health checks del catálogo sin automatizar** (QG-084..096) — el upstream
   tenía CI semanal de URLs; el fork no lo tiene activo y 299 familias nuevas
   dependen de scraping frágil.

## Siguiente paso

Completar auditoría item-level de QE-03, QE-09, QE-10 (resto de Fase 1) y
empezar implementación por los VERIFICAR/AUSENTE de mayor valor de QE-01
(dry-run QE-021, capabilities QE-010, paginación) una vez confirmados.
