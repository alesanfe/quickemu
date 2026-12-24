# HANDOFF — estado al cierre de la sesión 9 (2026-12-24)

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
