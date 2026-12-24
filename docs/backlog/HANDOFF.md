# HANDOFF — estado al cierre de la sesión 11 (2026-12-24)

## Publicado en origin/master — sesiones 10 y 11

| Commit | Contenido |
|---|---|
| 400bf390 | QE-051/053 `--check-host`, QE-012 qemuVersions, QE-011 quickget `--version` JSON, QE-108 validación de perfiles, QE-105 export/import |
| b4ffe6b9 | QE-110/111/112 perfil en conf generado + `--profile-diff`/`--profile-restore`; QE-172/173/189/191 `--disk-audit` |
| 952d422e | Protocolo de recuperación de snapshots end-to-end (repoint atómico, verify pre/post, auto-registro de overlays ghost); QE-361/362 vocabulario agentState (off/absent/active/no-channel/unknown) |
| 81e6a7de | QE-264/258/256/265 — gramática `/tcp|/udp`, `--port-forward-*`, rangos de puertos persistentes, `--check-ports` |
| 4c59ace3 | QE-174/188 — ciclo de vida de discos secundarios: `--create-disk`/`--attach-disk`/`--detach-disk`; QE-166 verificado ya existente |
| 74349a18 | QE-438 hooks de ciclo de vida: pre_start fail-closed pre-configure, post_start, pre_stop warn-only, post_stop universal en reaper + QE_NO_HOOKS — QE-21 Automatización cerrado |

### Lo que queda (actualizado)

1. **QE-438 hooks — IMPLEMENTADO** (sesión 11). Diseño aplicado: pre_start en el
   launcher fail-closed (abort antes del spawn, error nombra el escape hatch),
   post_start warn-only tras la liveness probe, pre_stop warn-only en las acciones
   de stop iniciadas por el usuario (--stop/--kill/--shutdown/--powerdown),
   post_stop EN EL REAPER — punto universal que cubre quit/kill/ACPI/poweroff/crash,
   exactamente una vez por muerte real gracias al ownership guard. hook_timeout
   (default 30s) configurable; QE_NO_HOOKS desactiva todo (necesario porque un
   pre_start fail-closed roto bloquea todos los arranques). Verificado end-to-end
   con QEMU real: 5/5 asserts + pre_stop warn-only. Decisión de diseño clave:
   pre_stop NO es fail-closed porque un hook roto no debe jamás impedir parar la VM.
2. **QE-24 packaging verify**, **QE-25 registro de capacidades** (vago — interpretar),
   **QG-084..096 CI scheduling** y **reactivación de CI** — todos necesitan decisión
   o entorno del usuario, sin cambios desde la sesión 9. **El backlog implementable
   sin input del usuario está AGOTADO** salvo re-priorización del texto maestro.
3. El texto maestro exacto se perdió del historial — los items se implementaron
   verificando el hueco real contra el código (interpretaciones documentadas en
   AUDIT.md). Si quedan items por priorizar, pedir al usuario que re-pegue el maestro.

## Lecciones de proceso nuevas (sesiones 10-11)

- Verificar SIEMPRE el estado real del código antes de implementar: el AUDIT
  declaraba QE-166 ausente existiendo, y snapshots mucho más completos de lo
  resumido — auditar primero evitó reimplementar.
- La resolución de rutas de VM ya tiene fuente canónica: `vmdir()` en paths.go
  (deriva de disk_img). NO duplicarla — un duplicado naive (vmdirOf) creó discos
  en el directorio equivocado en el primer smoke.
- El launcher parsea extra_disks locales con split INCONDICIONAL en el último
  ':' — remotas solo si el tail es formato conocido. splitExtraDisk en el CLI
  refleja esa realidad exacta; no "mejorarla" o dedup/detach mienten.
- Tras cambiar comportamiento intencionalmente, buscar tests que pinean el
  contrato VIEJO en otros ficheros del módulo (los guest tests pineaban
  "no guest-agent channel" pre-QE-361 en dos sitios distintos).
- Forzar identidad solo cuando falte: b4ffe6b9 quedó con email equivocado por
  un -c user.email innecesario. El correcto: alex.0002002@gmail.com. La config git
  YA la tiene — nunca hace falta -c.
- pgrep -f en smokes casa contra el propio wrapper bash -c que contiene el patrón —
  falso positivo clásico. Verificar con pgrep -af antes de creer un ASSERT-FAIL.
- Las VMs de smoke necesitan medio booteable: un disk blank sin iso= hace que el
  launcher aborte ("You haven't specified a .iso...") antes de cualquier test.

---

# HANDOFF — estado al cierre de la sesión 9 (2026-12-24) (histórico)

## Publicado en origin/master (fca10a38) — sesión 9 completa

| Commit | Contenido |
|---|---|
| a2740b21 | QE-011/012 `--version` format-aware (envelope cli.version bajo `--format json`) |
| (net) | QE-013..017 barrido empírico completo + quickemu-net `status`/`ls` JSON — último hueco cerrado |
| (api) | **QE-025 OpenAPI 3.0.3**: spec canónica en tools/quickemu-api/openapi.json, validada con openapi-spec-validator, embebida y servida en `/v1/openapi.json` byte-idéntica, drift-tests bidireccionales (paths↔mux, capabilities↔spec, enums↔safeCmds, $refs) |
| 433a207c | QE-13/14/15 `--usb-list` — sysfs directo sin dependencia lsusb, USB_ENUM_UNAVAILABLE razonado en hosts sin visibilidad |
| 66c72ea8 | Cierres verificación QE-12/16/19 con evidencia |
| 99e5a6a8 | **QE-023/024 negociación**: schemaVersion en /v1/capabilities (pineado a response.schema.json) + contrato documentado en quickemu-api.md + QE-18 verificado (test tabla ovaGuessOS 9 casos) |
| fca10a38 | **QE-084 salud unificada**: qelib.HealthForState fuente única CLI+API, vocabulario cerrado ok/broken/transitional/unknown, campo health en vm.status + /v1/vm/{name}/state, agregado vms_health en /v1/stats |

## Estado del backlog tras sesión 9

**QE-01 COMPLETO** (todos los sub-items 011..025 cerrados). Epílogos cerrados este
sesión además: QE-03 (completo con QE-084), QE-12, QE-13/14/15, QE-16, QE-18, QE-19,
QE-003, QE-007.

### Lo que queda — necesita al usuario

1. **QE-21 hooks/scheduling** — única feature grande implementable restante.
   Ambigüedad de diseño real sin texto maestro: qué eventos (pre/post start/stop),
   dónde ejecutan (launch vs cli — distintas coberturas), semántica de fallo
   (abort vs warn), interacción con dry-run/suspend/restart. Propuesta de diseño
   conservadora lista para validar: conf keys hook_pre_start/hook_post_start/
   hook_pre_stop/hook_post_stop, fail-closed en pre_start, warn-only en post.
2. **QE-051/053** (P1 follow-ups de QE-02) — el AUDIT no conserva su texto; pedir al usuario.
3. **QE-24 packaging verify** — nfpm/nix/tarballs contra Go: requiere entornos nix/deb.
4. **QE-25 registro central de capacidades** — vago; las tres superficies (CLI --capabilities,
   API /v1/capabilities, host-info features) ya existen y HealthForState/AllowedOps siguen
   el patrón fuente-única. Interpretar antes de implementar.
5. **QG-084..096 catalog health-check CI scheduling** — SIGUE bloqueado esperando decisión
   del usuario (dispatch manual / runner propio / cron externo / desvincular fork).
6. **Reactivación de CI** — kill-switch de GitHub Actions en el fork: requiere click del
   usuario en la pestaña Actions.

## Notas de proceso (acumuladas, siguen vigentes)

- Verificación siempre en WSL (`~/qe-verify`, rsync primero; Go en ~/go/bin).
  Fallos Windows-only preexistentes en qelib (uname/xdg/file-locking) no son regresiones.
- Pandoc en WSL vive en `/tmp/pandoc-3.8.3/bin/pandoc` — regenerar man con
  `-f markdown-smart` o el diff se dispara.
- NO usar heredoc-python para editar Go con escapes `
` — corrompe literales por las
  capas de shell. Usar la herramienta edit directamente (mordido 4+ veces ya).
- El drift guard exige: usage.go + 3 completions + (si aplica) subcommandAliases +
  dispatch + args_parse. Nuevas conf keys van en docs/quickemu_conf.5.md.
- qelib es la única dependencia interna sancionada; fuentes únicas viven ahí
  (AllowedOps, HealthForState — precedente para futuros rollups compartidos).
- `go:embed` no cruza módulos: specs/docs servidos por un daemon viven junto a su código
  (tools/quickemu-api/openapi.json), no en schemas/.
