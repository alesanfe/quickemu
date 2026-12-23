# HANDOFF — continuación del programa backlog (leer primero)

Sesión nueva: empieza leyendo `docs/backlog/AUDIT.md` (tracker vivo) y este
documento. El usuario tiene el backlog maestro completo (1.421 items:
QE-001..560, QG-001..100, GUI-001..825, INT-001..036) — pedírselo si hace
falta el texto exacto de algún item; el AUDIT.md ya tiene el estado por épico.

## Estado del programa (2026-12-23)

- Master tiene 5 commits locales sin push: 3 fixes de bugs (boot_esp/boot_order
  schema+docs, ubuntu-core e2e test, syscall.Kill Windows) + 2 de auditoría.
- QE-01 auditado item-level: mayoría OK/PARCIAL. AUSENTE claros: paginación
  (QE-018) y filtros (QE-019), ambos P1. `--dry-run/--echo` existe como flag
  global en quickemu-cli (args_parse.go:125) — falta verificar cobertura por
  operación y si `--echo` imprime el argv QEMU completo (QE-022).
- NOTA: los IDs `qe<NNN>` en el código/tests son tickets internos del repo,
  NO los IDs QE- del backlog. No confundir.

## Cola ordenada

1. Auditar item-level QE-03 (ciclo vida), QE-09 (almacenamiento), QE-10
   (snapshots) — resto de Fase 1. Mismo formato que QE-01 en AUDIT.md.
2. Verificar cobertura `--dry-run` por operación (quickemu-cli).
3. **Reactivar CI — hueco crítico transversal**: workflows en
   `.github/workflows/` heredados del upstream testean Bash inexistente
   (`test-quickget.yml`, `ci.yml`, `test-build-quickemu.yml` fallan);
   `go.yml` (debería correr `qedev check`) nunca ha corrido — revisar triggers.
   Tabla de workflows pretendidos en AGENTS.md sección "CI workflows".
4. Health checks catálogo QG-084..096 (CI semanal de URLs tipo upstream).
5. Luego implementar huecos P0 confirmados y seguir fases del backlog.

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
