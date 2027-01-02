# Backlog — escritorio sin configuración (desktop zero-config)

Documento vivo. Creado: 2027-01-01. Método: verificado contra el código
del repo, no suposiciones.

## Visión

```
quickget ubuntu-desktop   # o un click en quickgui
→ la VM arranca sola en un escritorio usable y verificado
→ el usuario no configura NADA: ni instalador, ni usuario,
  ni login, ni red, ni resolución, ni agentes
```

**Definición testeable de "llegar al escritorio"** (el criterio que
verifica la máquina, no el marketing):

1. Sesión gráfica activa con la identidad provisionada (no greeter)
2. Píxeles reales en el framebuffer, no negro ni plano
3. Input funcional — la inyección de tecla/ratón produce efecto
   observable en el guest
4. Resolución y agentes de integración operativos (spice/clipboard)
5. Todo verificado automáticamente — el pipeline *demuestra* el
   escritorio, no lo presume

## Estado actual verificado (2027-01-01)

| Pieza | Estado | Evidencia |
|---|---|---|
| Autologin en perfil (`identity.autologin`) | PARCIAL | implementado para gdm/sddm/lightdm/lxdm/nodm/greetd (runner_guest.go:832), Winlogon (runner_win_ros.go:215), solus (provider_serial_solus.go:519) — cobertura por familia sin auditar |
| Verificación visual framebuffer | PARCIAL | opt-in `provision.visual_check` — screendump HMP + análisis de frame (envchecks_visual.go): detecta negro/plano, guarda screen-final.ppm. No detecta greeter-vs-sesión ni input |
| envchecks gráficos | PARCIAL | session-up (loginctl), display-out (xrandr), graphical-target (envchecks_tables.go:1173-1181) — claims del guest, no pruebas |
| Matriz plan-level | OK | 172 filas, ~100 familias — incluye sabores desktop ubuntu |
| Matriz real-boot nightly | PARCIAL | smoke de 6 (cirros/alpine/debian-netinst/ubuntu-server/openbsd/mikrotik-chr) + piernas rotativas — ninguna desktop |
| Flujo zero-config | AUSENTE | quickprovision es herramienta explícita separada; quickget no encadena a provision; autologin/visual_check off por defecto |

---

## DP-01 — Consolidación del pipeline (PREREQUISITO)

Nada de lo demás importa si la base no es fiable. En curso ahora mismo.

- [x] ubuntu-server crash subiquity + disco sucio en resume (301adacf/2b38a1a0)
- [x] rocky-cloud mirrorlist roto → repin metalink (2bbb339b)
- [x] settle gate pre-envchecks (b91931ac)
- [x] match_exact en checks de identidad (b79c5e18)
- [ ] **DP-01.1** Nightly smoke verde 5 corridas consecutivas
  Criterio: cirros/alpine/debian/ubuntu-server/openbsd/mikrotik sin
  fallo ni flake durante una semana de nightly
- [ ] **DP-01.2** Misterio void-live hostname cerrado con evidencia del
  readback — el fix sea cual sea queda verificado en nightly
- [ ] **DP-01.3** Sistema de cuarentena de flakes: un fallo intermitente
  documentado no bloquea el pipeline pero tampoco se olvida
  (registro de flakes conocidos con contador de ocurrencias)

## DP-02 — Verificación profunda de escritorio

De "hay píxeles" a "el escritorio es usable". Hoy visual_check detecta
pantalla negra; no distingue greeter de sesión ni prueba input.

- [x] **DP-02.1** Discriminación greeter-vs-sesión (HECHO: session-user
  check — DE procesos como identity user, gated en autologin): combinar loginctl
  (session type/state) + lectura de frame (un greeter y un desktop
  tienen firmas de paleta/layout distintas) — el veredicto "en
  escritorio" exige ambos
  Criterio: una VM que arranca en gdm sin autologin FALLA la
  verificación; una con sesión activa la pasa
- [x] **DP-02.2** Input round-trip (HECHO sesión 2027-01-01: burst
  mouse_move+sendkey + segundo screendump, evidencia inputProbe —
  veredicto calibrado, no hard-fail): inyectar tecla vía HMP sendkey y
  verificar efecto observable (frame cambia, o mejor: abrir
  xev/notificación instrumentada) — hoy se inyecta shift solo para
  despertar DPMS, nunca se verifica que el input llega
  Criterio: sendkey produce cambio de frame medible en un escritorio
  sano; ausencia de cambio = fallo input-dead
- [x] **DP-02.3** Detección de escritorio congelado (HECHO: comparación
  byte-exacta screen-final vs screen-probe — screen-static evidence
  tier pendiente de calibración nightly antes de promoción a fallo): dos screendumps
  separados N segundos + input — frame idéntico byte a byte tras input
  = DE congelado (negro-con-cursor incluido)
- [x] **DP-02.4** Resolución/DRM sana (HECHO: screen-res fail en
  frames desktop <1024px — el modo fallback del firmware sobreviviendo): xrandr reporta modo ≥1024x768 en
  el conector activo — un 640x480 heredado del POST es defecto
- [x] **DP-02.5** visual_check auto-enabled para ediciones desktop
  (sesión 2027-01-01: visualEvidence + loader defaults)

## DP-03 — Cobertura autologin/zero-interacción por familia

Autologin existe pero nadie ha auditado familia por familia qué falta
para que el primer boot abra escritorio sin tocar nada.

- [x] **DP-03.1** Auditoría de la matriz: tabla familia × {instalador
  desatendido ok, usuario creado sin interacción, DM instalado, DM
  habilitado, autologin configurado, primer boot en sesión}
  — estado inicial esperado: la mayoría de filas en rojo/amarillo
- [x] **DP-03.2** (YA EXISTÍA: ensureDesktopDM/ensureDesktopSession/convergeDesktopDeps) Display manager ausente: provisioning detecta DE sin
  DM e instala+habilita uno ligero (nodm/lightdm) — hoy si la ISO no
  trae DM configurado, el boot cae en TTY aunque la sesión X exista
- [ ] **DP-03.3** (REFORMULADO 2027-01-02: la premisa era anterior a la
  auditoría — provisionDesktop corre en TODA la fase provision de
  guests no-windows/routeros, runner_phases.go:153, así que el gap
  post-install de DM autologin está cerrado en código) Validación
  por evidencia: la lane desktop nightly debe confirmar familia por
  familia que la sesión abre sola — cualquier fallo reabre esto como
  bug concreto, no como épico
- [ ] **DP-03.4** Password policy zero-config (PARCIAL: el generador
  DP-06.1 ya crea password aleatoria por perfil; falta documentar al
  usuario dónde está y que NO la necesita para el escritorio):
  autologin on + password efímero documentado + ssh key
- [ ] **DP-03.5** (REFORMULADO: es item de evidencia, no de código —
  provisionWinAutologin existe; validar por edición en runs reales)
  Windows autologon: cobertura de ediciones desktop en answerfiles
- [ ] **DP-03.6** openbsd/freebsd desktop: xenodm está en la tabla de
  DMs pero NO soporta autologin nativamente — el mecanismo real sería
  otro (xdm-config o session por defecto). Agua profunda, pospuesto
  tras evidencia de la lane desktop Linux

#### Auditoría DP-03.1 — mapa de cobertura real (2027-01-01)

Verificación estática contra código, no suposición. El motor es
mucho más profundo de lo que el backlog asumió al escribirse:

| capa | cobertura real | ubicación |
|---|---|---|
| Detección desktop | token-based en editions + ~40 familias desktop-only | `desktopExpected` envchecks_family.go |
| Config autologin por DM | gdm, sddm, lightdm, lxdm, nodm, greetd, xenodm, slim, emptty, ly (10) + fallback getty tty1 + winlogon + autoLoginUser macOS | `provisionDesktop` runner_guest.go |
| DM ausente → instalar | lightdm sets en apt/dnf/zypper/pacman/apk/xbps/pkg/pkgin/emerge/eopkg + bootstrap EPEL en RHEL-family | `ensureDesktopDM` |
| Sesión ausente → instalar | icewm (xsession entry en todas las familias pm) | `ensureDesktopSession` |
| Convergencia de stack | X server, seat manager, udev tagging, bus | `convergeDesktopDeps` |
| Init systems | systemd (+set-default graphical.target), openrc (incl. wrapper display-manager de Gentoo), runit, freebsd rc.conf, openbsd rcctl, split-init artix | svcEnableCmd + ensureSplitInitScript |
| Creación de usuario | provisionDesktopUser materializa la cuenta si el installer la nombró distinto | runner_guest.go |

**Gaps honestos que quedan:**

1. **swupd (clearlinux) y nix sin instalación de DM** — nixos lo cubre
   su provider declarativo; clearlinux queda sin fallback.
2. **greetd parcial** — la config de autologin depende del greeter
   concreto (tuigreet/gtkgreet/…) sin matriz de cobertura.
3. **Calibración pendiente** — los veredictos nuevos de DP-02
   (screen-static, input probe) aterrizan como evidencia hasta que el
   nightly acumule frames para promoverlos a fallo duro.
   **Análisis 2027-01-02 (evidencia xubuntu real-boot): el input probe
   es estructuralmente incapaz de detectar un desktop idle sano** —
   mouse_move no altera el framebuffer (qemu renderiza el cursor como
   sprite hardware fuera del screendump) y shift/ctrl solos no cambian
   píxeles en ningún DE. `inputProbe.identical=true` es lo ESPERADO en
   un escritorio sano sin foco de entrada — screen-static debe quedar
   evidence-tier permanentemente, nunca promoverse a hard fail. La
   liveness autoritativa es guest-side (session-user/de-proc, ambos
   verdes en el mismo run); la capa visual cubre lo suyo: dark/content/
   res/render. No invertir en mejores keystrokes — cualquier combo es
   DE-dependiente y igual de ruidoso.
4. **La verificación gráfica se ejerció por primera vez el 2027-01-02
   en el preflight local xubuntu** (run 20270102-090046): 231/233
   envchecks verdes, session-user/de-proc/de-apps/session-up verifican
   sesión de usuario real activa, frame capturado no-negro 1280x800 —
   primer boot real a escritorio verificado de la historia del proyecto.
   Los dos rojos (fw-active/power-s3) calibrados como hechos de
   plataforma en envFailByOS. En CI la lane desktop de DP-05.1 aún no
   ha corrido — esperar sorpresas las primeras noches igualmente.


## DP-04 — Integración de agentes para usabilidad

Llegar al escritorio no basta si el ratón no se integra o la ventana
no redimensiona.

- [x] **DP-04.1** spice-vdagent instalado+habilitado en provisioning de
  cualquier OS desktop — YA EXISTÍA: installDesktopAgent (runner_guest.go:651)
  con detección de stack gráfico X11+Wayland, enable systemd/openrc y
  manejo del paquete split de Artix. También precreateXdgDirs
- [ ] **DP-04.2** Verificación de resize: cambiar geometría del display
  host-side y comprobar que xrandr en el guest sigue — el check existe
  como claim, falta la prueba bidireccional
- [ ] **DP-04.3** Clipboard round-trip verificado vía QGA/spice donde
  el canal lo permita
- [ ] **DP-04.4** virtio-win drivers en guests Windows: instalación
  desatendida desde el virtio-win.iso adjunto durante provisioning
- [ ] **DP-04.5** xrandr auto-resolución al arrancar spice — sin
  vdagent el usuario redimensiona y nada pasa: defecto detectado, no
  sorpresa

## DP-05 — Matriz desktop real-boot

Hoy ninguna variante desktop arranca de verdad en CI — toda la
validación desktop es plan-level.

- [x] **DP-05.1** Lane desktop en nightly (HECHO: provision-nightly-rotation.txt
  con 14 líneas — 7 server/deep + 7 desktop gráficas; el workflow empareja
  DOW y DOW+7 en scheduled): rotación diaria de al menos
  {ubuntu-desktop, xubuntu|void-xfce, fedora workstation, una KDE} —
  instalación ISO real + verificación DP-02 completa
- [ ] **DP-05.2** Automatización de shards: la matriz ~100 casos corre
  completa repartida en noches sin intervención manual (hoy shard es
  input manual del workflow).
  **Dimensionado 2027-01-02:** ~100 casos × 20-40min/fila ≈ 33-66h de
  cómputo por sweep completo; a 360min/noche de presupuesto son 6-11
  noches por sweep (cobertura total semanal-bisemanal). Diseño natural:
  extender la rotación a shards generados (night-of-year mod N) en vez
  del fichero manual — requiere primero datos reales de coste por fila
  de la lane desktop (los installs desktop KVM observados: ~25-35min
  local, TCG en runner GH probablemente 1.5-2x)
- [ ] **DP-05.3** Presupuesto de tiempo: TCG hace una fila desktop de
  ~30-60min — decidir KVM-only para lane desktop y requisitos de
  runner self-hosted
- [ ] **DP-05.4** Métricas de tasa de éxito por familia publicadas
  (badge o informe semanal) — la cobertura real es un número visible,
  no una creencia

## DP-06 — Flujo zero-config (la pieza que el usuario ve)

La visión no se cumple aunque todo lo demás funcione si el usuario
tiene que saber que quickprovision existe.

- [x] **DP-06.1** `quickget` encadena (HECHO: conf_gen escribe
  `<confbase>.provision.toml` vía `quickprovision profile` para casos
  unattended-capable no-visuales + hint del camino desatendido tras la
  descarga): tras descargar una ISO con
  soporte de provisioning, ofrece/ejecuta el pipeline
  automáticamente — o al menos imprime el siguiente comando exacto
- [x] **DP-06.2** Defaults inteligentes del perfil generado (HECHO:
  loader — autologin+visual_check default-on en ediciones desktop,
  IsDefined distingue ausente de false explícito):
  autologin=true para OSes desktop, visual_check on, usuario
  razonable, hostname derivado — el perfil correcto sin que nadie
  edite TOML
- [x] **DP-06.3** First-boot integration: quickemu detecta conf creado
  por quickget sin provisionar y arranca el pipeline en el primer
  boot automáticamente (flag conf `provision=auto`)
- [ ] **DP-06.4** quickgui one-click (FUERA DE ESTE REPO — quickgui es
  proyecto separado; lo que este repo ya expone: journal v1 consumible,
  eventos JSONL, per-file progress): descargar → barra de progreso
  del pipeline (consume el journal v1) → la VM se abre en el
  escritorio al terminar
- [x] **DP-06.5** (CERRADO como redundante 2027-01-02: el flujo
  zero-config YA existe sin flag — `quickget xubuntu 24.04` escribe
  el perfil para cualquier caso unattended-capable y quickemu
  auto-conduce; para OSes desktop-default (ubuntu, xubuntu, mint…)
  no hay edición que seleccionar, y para los que la tienen la edición
  es input explícito del usuario de todos modos. Un flag `--desktop`
  sería azúcar sobre azúcar)
  ~~Modo `--desktop` sugar~~

> **Nota de estado 2027-01-01 noche:** DP-06.3 IMPLEMENTADO en la misma
> sesión — quickget escribe `<confbase>.provision.toml` vía el sibling
> `quickprovision profile`; `quickemu --vm x.conf` detecta el perfil en
> primer boot (sin state completed) y conduce el pipeline con stdio
> passthrough, cayendo al boot normal al completar. Escape hatch:
> `QE_PROVISION=off`. Gate exhaustivamente testeado (6 escenarios).
>
> **Nota de estado 2027-01-02 mañana — bug de recursión (commit
> 1d30948d):** el preflight local xubuntu destapó la interacción fatal
> de DP-06.1+DP-06.3 en su primer arranque real: quickget escribe el
> provision.toml en acquire → launch-install spawnea quickemu → quickemu
> ve el perfil adyacente y auto-conduce un NUEVO quickprovision →
> recursión infinita con ciclo de ~8min, cada nivel re-adquiriendo la
> ISO un directorio más profundo (14GB antes de matarla). El misterioso
> SIGTERM a los 5min del run rocky-cloud 53271082235 y los runs CI
> eternos eran este bug — afecta a TODOS los casos unattended-capable,
> no solo desktop. Fixes: (1) quickprovision inocula su árbol con
> QE_PROVISION=off desde main; (2) `run --conf` pinea el target exacto
> en vez del scan newest-conf de findVMConf (que en un dir multi-VM
> provisiona la VM equivocada); el pin sobrevive al resume vía
> state.json. Lección ya aplicada: el flujo zero-config exige preflight
> local real-boot antes de evidencia CI — los unit tests del gate no
> ejercitaban la composición quickget→quickprovision→quickemu.
>
> **Nota de estado 2027-01-02 mediodía — LA VISIÓN ES REAL:** validación
> del flujo de usuario literal en `/tmp/zeroflow` — exactamente dos
> comandos: `quickget xubuntu 24.04` (descarga + verifica sha256 +
> escribe conf y provision.toml) y `quickemu --vm xubuntu-24.04.conf`
> (drive auto-enganchado con pin --conf → install desatendido →
> autologin → verificación → seal → boot de la VM sellada). Frame final
> capturado: escritorio xfce completamente renderizado — panel con hora
> correcta, iconos Trash/File System/Home, sesión del usuario del perfil
> y update-notifier corriendo (servicios de sesión vivos). 12/12 pasos,
> run.completed, artefactos sellados con sha256. Los envchecks fw-active/
> power-s3/power-freeze rojos son hechos de plataforma calibrados — el
> pipeline los tolera correctamente como evidencia. La campaña DP-01…06
> queda demostrada end-to-end en la familia ubuntu-desktop-autoinstall;
> la generalización a otras familias es el trabajo de evidencia nightly
> que queda (DP-05).


## DP-07 — Windows desktop

- [ ] **DP-07.1** Answerfile coverage ediciones desktop (10/11 Home/
  Pro) — hoy la cobertura real por edición no está auditada
- [ ] **DP-07.2** Autologon + primera sesión sin OOBE interactivo —
  verificado con DP-02 (screendump + input)
- [ ] **DP-07.3** Windows Update/Defender interference: el primer boot
  desktop no debe quedar bloqueado 20min en "getting things ready" —
  answerfile lo desactiva o la verificación lo tolera con timeout
  extendido documentado

## DP-08 — macOS

- [ ] **DP-08.1** El watcher de staging existe (macos_direct.go) —
  evaluar hasta dónde llega la automatización del instalador visual y
  documentar el límite real
- [ ] **DP-08.2** autoLoginUser vía perfil existe en diseño — verificar
  implementación real y cobertura

---

## Orden de ejecución propuesto

```
DP-01 (ya en curso) — sin base fiable todo lo demás miente
DP-02 + DP-03 en paralelo — verificación y cobertura se informan
DP-04 — usabilidad tras demostrar llegada
DP-05 — la matriz crece cuando hay algo que medir
DP-06 — el UX zero-config cuando el motor lo sostiene
DP-07/08 — continuous, por edición
```

## Lo que NO es este backlog

- No es "todas las VMs del catálogo" — ~370 familias incluyen routers,
  appliances y OSes server-only donde "escritorio" no aplica. El
  objetivo son las familias con edición desktop real (~40-60)
- No es performance de escritorio — TCG vs KVM es problema del host,
  no de provisioning
- No es personalización del escritorio — zero-config significa defaults
  opinioned correctos, no opciones

## Campaña de validación por familias (2027-01-02) — resultados reales

Tras la validación zeroflow de xubuntu, campaña local secuencial de
los 6 casos restantes de la lane desktop nightly (void-xfce,
lubuntu-2404, linuxmint, zorin, ubuntu-mate-current, ubuntu-desktop)
con evidencia visual por familia.

### void-xfce (void-xbps) — RESUELTO el misterio: la medición mentía

Pipeline completo en 27min, `fail: 0` en 233 envchecks incluyendo
dm-running/session-up/de-proc/de-apps/**session-user rc=0** — pero el
frame final es **el greeter de lightdm pidiendo password** (blackPct
90.6), no un escritorio. La contradicción se resolvió al revés de lo
esperado: **los checks nunca midieron nada**.

**Causa raíz (verificación-integridad, commit `4c3f1770`)**: la batería
transportaba cada check embebido en el cmdline de un proceso wrapper —
el texto del script, regex incluida, visible en /proc — así que
`pgrep -f` matcheaba SIEMPRE a su propio portador: verde vacuo en
cualquier guest, cualquier familia. Reproducido en local (rc=0 sin
ningún proceso xfce existiendo). de-proc y session-user eran ciegos
desde su concepción; dm-running/audio/vdagent/ga-running/net-client/
getty igual. Las validaciones de las demás familias se sostienen por
los píxeles (evidencia independiente), pero void nunca tuvo evidencia
de sesión — el greeter es simplemente la verdad: en el boot de
verificación no había sesión de usuario.

**Fix en dos capas**: (1) el transporte ahora pasa el script por
variable de entorno y lo evalúa — ningún cmdline porta el texto del
probe (cubre patrones arbitrarios del usuario en ssh/serial;
heredocs/multilínea/rc validados en bash/dash/ash); (2) los patrones
embebidos se reescriben `[x]foo` — mismo lenguaje para objetivos
reales, sin self-match — cubriendo el carrier residual de script-
entero del canal qga. Tests de regresión: lenguaje preservado +
carrier rechazado + honestidad end-to-end (proceso inexistente debe
dar rc=1 por el transporte real).

**Lo que queda por responder de void** — ahora con batería honesta:
¿entra el autologin en boots posteriores (el que ve el usuario) o el
greeter es el estado real? El rerun con checks honestos + experimento
boot-del-sellado están en cola tras la lane. Hipótesis técnicas
pendientes: race de primer boot (lightdm arranca antes de la config),
sesión xfce frágil (dbus/elogind/turnstile en void-linux/void-mklive#371),
o que el lightdm de void no lea lightdm.conf.d como se asume.

Acciones derivadas:
- [x] El discriminador greeter-vs-sesión debe ser honesto — HECHO
  (`4c3f1770`, transporte eval + pgrepSelfSafe)
- [ ] El restart del DM no puede ser silencioso: registrar rc/output
  en el evento provision.desktop (hoy es invisible)
- [ ] void-xfce: rerun con batería honesta + experimento
  boot-del-sellado — decide si void entrega la visión o hay fallo real
- [ ] Validación formal del fix: lubuntu-reval en la lane corriente ya
  ejercita los checks honestos (compila el árbol actual)

### ubuntu-mate-current (ubuntu-desktop-autoinstall) — ✅ VERIFICADO (rc=0)

73min end-to-end. 233/233 envchecks complete, fail=2 — los dos son
exactamente fw-active+power-s3, las verdades de plataforma ubuntu ya
calibradas (el harness las tolera: rc=0 formal). Batería desktop toda
verde: dm-running/session-up/de-proc/de-apps/autologin-conf/session-user.
Frame final: escritorio MATE completamente vivo — panel con hora
correcta, icono "dev's Home" (la sesión del usuario provisionado),
update-notifier ofreciendo upgrade en sesión — evidencia visual
completa en /tmp/frames/ubuntu-mate-current.png.

### ubuntu-desktop (ubuntu-desktop-autoinstall) — ⚠️ crash FLAKY del instalador

Boot 1: el ubuntu-desktop-bootstrap (flutter) crasheó a los [533s] de
kernel — estado ERROR en subiquity durante apply_autoinstall_config
(Mirror/Filesystem), pantalla modal "Something went wrong" + apport
"System program problem detected" — la instalación nunca arrancó
(disco vacío). El pipeline esperó en await-install ~40min hasta que se
mató el qemu manualmente. Análisis del seed: el autoinstall YAML es
idéntico al de xubuntu (que completó end-to-end) salvo identidad —
el crash NO es de configuración. Al matar qemu la lógica de resilencia
respawneó el install — y el boot 2 pasó el punto del crash sin
problema ([164s] ya en curtin/install, [695s] en unattended-upgrades):
**fallo flaky del instalador flutter bajo autoinstall, no determinista**.
Lección de observabilidad: await-install no tenía visibilidad del
crash — un pipeline esperando 90min ante una pantalla de error modal
es tiempo quemado; el screendump periódico o la detección de estado
ERROR en serial debería cortar antes.

### Estado de la lane al cierre del tramo

| familia | mecanismo | veredicto |
|---|---|---|
| xubuntu 24.04 | ubuntu-desktop-autoinstall | ✅ escritorio xfce verificado (sesión anterior) |
| void-xfce | void-xbps | 🔧 **ROOT-CAUSED + FIX** — xfce-wayland pin roto (ls alpha-sort); fix 6e7cd1fb; revalidación encadenada |
| lubuntu-2404 | casper-clone | ✅ VERIFICADO FORMAL+HONESTO rc=0 (20270102-162527): batería honesta verde (session-user/de-proc/de-apps/autologin-conf rc=0 — fix sddm confirmado en producción), frame LXQt vivo con sesión del usuario dev |
| linuxmint 22.1 | ubiquity-preseed | ✅ Cinnamon verificado |
| zorin 17 | ubiquity-preseed | ✅ GNOME verificado |
| ubuntu-mate | autoinstall | ✅ MATE verificado (rc=0 formal) |
| ubuntu-desktop | autoinstall | ✅ GNOME verificado en retry — falsonegativo del shape-validator corregido (ca707cba) |

### void-xfce — veredicto final: FALLO REAL del autologin (2027-01-02 tramo 3)

El rerun con batería honesta (post-4c3f1770) dio rc=1 con evidencia
coherente: `session-user rc=1` (fallo honesto), dm-running/session-up/
de-proc/de-apps/autologin-conf rc=0 — la config de autologin SE ESCRIBE
correctamente y lightdm corre, pero la sesión del usuario nunca se
establece. El frame del run: 90.7% negro — greeter.

El experimento decisivo descartó el artefacto de primer boot: el disco
sellado bootado dos veces EXACTAMENTE como lo haría el usuario
(`QE_PROVISION=off quickemu --vm <conf>` — los intentos qemu hand-rolled
fallaron por firmware: SeaBIOS no arranca un disco UEFI, y OVMF
mismatch crasheaba cargando el bootloader — lección: los experimentos
de boot deben usar el propio quickemu). Resultado: boot1 Y boot2
muestran el mismo greeter lightdm pidiendo password (frame 1280x800,
90.7% negro, usuario "dev" preseleccionado). **El greeter es el estado
permanente — void-xfce NO cumple la visión zero-config hoy.**

Hipótesis de raíz ordenadas (sin evidencia in-guest directa — el
diagnóstico serial/qga quedó fuera de alcance del tramo):
1. **void's lightdm no lee lightdm.conf.d** — la receta void-específica
   documentada escribe autologin-user en lightdm.conf DIRECTO; si el
   paquete void no incluye el dropin dir, nuestra config es correcta
   pero nunca se lee (autologin-conf rc=0 mide existencia del archivo,
   no que lightdm la haya cargado — gap de medición real)
2. autologin-session no pineado a xfce en el dropin de void
3. PAM/elogind ordering en runit — improbable: el greeter SALE, así que
   dbus/elogind/lightdm arrancan bien

El fix probable: escribir también/directamente en
/etc/lightdm/lightdm.conf en void (o ambos) + verificación post-write
de que lightdm parsea la config. Necesita evidencia in-guest
(lightdm --show-config o logs) — item de follow-up.

### void-xfce — ROOT CAUSE ENCONTRADO Y CORREGIDO (2027-01-02 tramo 4)

El diagnóstico in-guest definitivo vía qemu-guest-agent sobre el boot
fiel-quickemu (canal .s/agent — guest-ping vivo en el boot real)
demuele las hipótesis y revela la cadena causal completa:

1. void's lightdm **SÍ lee** lightdm.conf.d — el log muestra
   `Loading configuration from .../99-quickprovision-autologin.conf`
   (hipótesis 1 muerta)
2. el autologin **DISPARA**: `Started with service 'lightdm-autologin',
   username 'dev'` — no es fallo de config ni de usuario
3. la sesión pineada es **xfce-wayland** — experimental en void —
   muere instantáneamente y lightdm vuelve al greeter, en cada boot
4. el mecanismo del bug: el template resolvía la sesión con UN ls
   multi-path — y ls ordena la salida combinada alfabéticamente,
   así que wayland-sessions (w) ganaba siempre a xsessions (x),
   derrotando la prioridad xsessions-first que los argumentos
   expresaban. Bug latente en TODO sistema con ambos dirs — void
   solo fue el primero en evidenciarlo

Dato adicional: el usuario provisionado real es `dev` (uid 1000) —
el quickemu del perfil no existe en el guest; el provider void-xbps
materializa la identidad como dev. Coherente con el greeter.

**Fix 6e7cd1fb**: qp_firstsess resuelve dirs estrictamente en orden
de argumentos — lightdm mantiene X11-first (el pin fiable en su
familia de DEs), sddm mantiene wayland-first. Validado contra el
layout real de void. Revalidación end-to-end encadenada en la lane.

### kubuntu-24.04.5 — instalación casper-clone no arranca: grub sin /boot (2027-01-02 tramo 4)

El clone completa (grub.cfg existe y contiene vmlinuz — los checks
del install pasan), grub-install reporta `Installation finished.
No error reported` con flags x86_64-efi + --removable --no-nvram,
pero el boot UEFI cae al prompt mínimo de GRUB 2.12 con
`error: file '/boot/' not found` — el core de grub carga desde el
ESP pero no puede leer la partición rootfs. Frame en vivo capturado:
pantalla de texto GNU GRUB minimal BASH-like. wait-ssh timeoutea
porque el sistema nunca boota — evidencia concluyente, no flaky-ssh.

Puzle: lubuntu-24.04 usa EL MISMO mecanismo casper-clone con los
mismos flags y bootó perfectamente.

**ROOT CAUSE capturado en vivo vía sendkey al grub prompt** (la VM
quedó idle en wait-ssh — interrogar grub directamente era gratis):
- `ls` muestra (hd0) (hd0,gpt2) (hd0,gpt1) (cd0) — devices visibles
- `ls (hd0,gpt2)/` lista el rootfs PERFECTAMENTE (boot/ etc/ home/…)
  — el filesystem es legible, no hay corrupción
- `echo $prefix` → **(hd0,gpt1)/boot/grub** — el prefix embebido
  apunta a gpt1 = LA ESP (fat32), donde no hay /boot/grub — de ahí
  el `error: file '/boot/' not found`

grub-install --removable embedió un prefix device-based al dispositivo
INCORRECTO (la ESP en vez del rootfs) — el patrón clásico de grub-probe
resolviendo mal el device dentro del chroot bind-mounted del instalador.
No es flake de contenido: el estado es determinista una vez escrito.
Si el retry reproduce el mismo prefix roto → bug determinista del
mecanismo casper-clone en kubuntu (¿por qué lubuntu escapó? — pendiente
comparar: ¿mismo prefix roto pero la numeración de particiones difiere?).

**RESUELTO 17:55 — fix implementado+validado (commit 5de7ab24)**:
stubs chainload uuid-search escritos en EFI/ubuntu/grub.cfg,
EFI/BOOT/grub.cfg y boot/grub/grub.cfg de la ESP — cada uno re-enraíza
al rootfs real por UUID y configfilea el grub.cfg genuino, haciendo el
boot determinista con prefix correcto O roto. Validación offline
end-to-end: inyección de los stubs en la ESP del disco fallido +
reboot → el guest bootó COMPLETO hasta login prompt systemd (serial:
"Ubuntu 24.04.5 LTS kubuntu-24-04-5 ttyS0 login:") donde antes moría
en el grub prompt. El retry encadenado al final de la lane validará
el camino pipeline-completo. Evidencia adicional ESP (mtools offline):
BOOTX64.EFI=shim(966K)+GRUBX64.EFI(2.3M)+mmx64 — cadena shim firmada,
sin grub.cfg en ningún sitio ni dir EFI/ubuntu — la búsqueda embebida
no hallaba nada y caía al prefix compilado roto.

Nota sobre el presunto mismatch de usuario void (quickemu vs dev):
RESUELTO como no-bug — el harness qespec escribe su propio perfil con
user="dev" (e2e_provision_test.go:2093-2095) sobreescribiendo el
provision.toml default de quickget que lleva quickemu. dev es la
identidad intencional de TODOS los tests e2e.

Fix probable del mecanismo: escribir en la ESP el stub estándar ubuntu
/boot/efi/EFI/ubuntu/grub.cfg (o EFI/BOOT/grub.cfg) que haga
search --fs-uuid + configfile al grub.cfg real — inmune al device
prefix. Item de follow-up con el retry encadenado en la lane.

### ubuntu-desktop — cierre del episodio retry (2027-01-02 tramo 2)

El retry completó end-to-end VERDE: escritorio GNOME vivo validado
visualmente (welcome app en sesión de usuario, dock, hora correcta —
frame en artifacts/TestProvisionRunE2E-ubuntu-desktop-20270102-160600).
El caso reportó rc=1 pese a ello: el merge first+resume del harness
(diseñado para conservar la historia pre-rewind) carrya launch-install
dos veces — y el shape-validator, que prohíbe duplicados en un pipeline
single-attempt, rechazó la forma que el propio harness había construido.
Auto-contradicción del harness, no fallo del pipeline. Fix ca707cba:
dedupeResumedSteps colapsa los duplicados SOLO cuando hubo merge de
retry (última ocurrencia = ejecución autoritativa); el contrato estricto
se mantiene para runs single-attempt. Test TestDedupeResumedSteps pinea
la secuencia real del incidente.

### rocky-cloud CI (53280061617) — ✅ REPIN VALIDADO en amd64

El primer run con código sano confirma la reparación de los mirrors:
las 4 filas amd64 pasan en 152-224s cada una (rocky-cloud, -8, -9,
-10). Los 3 fallos son exclusivamente filas **arm64** (wait-ssh
timeout a los ~2500s) — emulación aarch64 bajo TCG puro en runner x86,
una restricción de capacidad/plataforma independiente del mecanismo
(no hay KVM para el guest arm64; el boot completo + cloud-init no cabe
en el presupuesto). Pendiente: decidir el tratamiento de filas
cross-arch en CI (budget mayor, skip en schedule, o evidencia-only).

### linuxmint 22.1 cinnamon (ubiquity-preseed) — ✅ DESKTOP VERIFICADO

Batería desktop completa verde: dm-running/session-up/de-proc/de-apps/
autologin-conf/**session-user** rc=0. Frame final: escritorio Cinnamon
vivo con la welcome app corriendo en sesión de usuario (no greeter) —
verificación visual directa. Reds residuales fw-active/power-freeze —
mismas verdades de plataforma que los flavors ubuntu (ufw inactivo por
diseño, rtc wakealarm dry-run host-driven en qemu) — calibración
equivalente pendiente con la evidencia de zorin.

### lubuntu-2404 (casper-clone) — ✅ DESKTOP VERIFICADO (tras fix)

El único fallo de aceptación era autologin-conf rc=2 — bug del check
(no matcheaba la sección `[Autologin]` capitalizada de sddm) corregido
en 4545e5a8; los píxeles ya mostraban escritorio LXQt vivo con sesión
del usuario provisionado. Revalidación en cola al final de la campaña.

### zorin 17 core64 (ubiquity-preseed) — ✅ DESKTOP VERIFICADO

Batería desktop completa verde (autologin-conf + session-user rc=0) y
frame final con el escritorio GNOME de zorin vivo — la welcome tour
corriendo en sesión de usuario. Reds residuales: fw-active (verdad de
plataforma ubuntu-family, calibración pendiente) y **pm-refresh** —
`apt-get update` falló contra los repos vivos (zorinos.com). No
bloquea la visión desktop pero es evidencia a vigilar: si es sistemático
(keyring/sources rotos out-of-box en zorin 17.3) es un defecto real
del sellado, no solo flaky de red. La evidencia mínima por check
(solo rc, sin stdout) hace este post-mortem más ciego de lo necesario
— candidato a enriquecer guest-evidence con el output de los checks
fallidos.

### Aprendizaje operativo de la campaña

- El token ONLY matchea por nombre-caso, provider Y FAMILIA — lanzar
  `linuxmint`/`zorin` sin QESPEC_PROVISION_FAMILY=1 barre TODAS las
  filas de la familia (39 mint, 12 zorin). Corregido en el batch tras
  detectarlo en la fila mint nº2.
- El pipeline crea inicialmente el rundir bajo el nombre sin edición
  (zorin-17/) mientras quickget trabaja en zorin-17-core64/ — los
  events tempranos van al dir equivocado; el estado real hay que
  buscarlo en el dir con edición. Paper-cut de observabilidad.

## fedora-43 live-clone: nogrubentry root-caused + fixed (2027-01-02 ~18:30)

Primer caso del mecanismo live-clone en la campaña — fallo rápido
(14min) en await-install con __LIVECLONE_FAIL__ rc=1. Autopsia del
serial (artefactos preservados en artifacts/TestProvisionRunE2E-
fedora-43-workstation-20270102-181222):

- grub2-install --target=i386-pc OK ("Installing for i386-pc platform")
- grub2-mkconfig generó /boot/grub2/grub.cfg — pero con UNICA entrada
  "UEFI Firmware Settings": fedora lleva GRUB_ENABLE_BLSCFG=true y las
  entries reales se esperan como snippets BLS en /boot/loader/entries
  que el clone plano live no porta — nogrubentry pese a tener AMBOS
  kernels (vmlinuz-6.17.1-300.fc43 + rescue) en /boot

Fix e342fb07 (3 piezas): (1) GRUB_ENABLE_BLSCFG=false antes de generar
— config autocontenido; (2) síntesis estática disparada cuando faltan
entries (no solo cuando falta cfg), escribiendo AMBOS layouts grub y
grub2 porque el core parcheado de fedora lee /boot/grub2, con kernels
rescue ordenados al final; (3) re-síntesis tras el segundo pass del
generador post-regen, que si no clobbera las entries estáticas con
otro cfg vacío. Tests verdes; validación end-to-end pendiente en el
fedora-retry encadenado al final de la lane.

Cadena activa: void-reval (18:12) → kubuntu-retry → fedora-retry.

## void-xfce REVALIDADO — fix sesión confirmado end-to-end (18:36)

Revalidación formal con binarios post-fix (6e7cd1fb): rc=0 en 24min.
Batería honesta de 233 envchecks: fail=0 pass=165 skip=68 complete —
los 6 discriminadores desktop TODOS rc=0 (dm-running, session-up,
de-proc, de-apps, autologin-conf y session-user, el discriminador
greeter-vs-sesión que antes del fix era rc=1). Frame final: escritorio
XFCE vivo — panel Applications, iconos Home/File System, indicador de
usuario dev arriba-derecha, hora correcta — contra el 90.7%-negro del
greeter lightdm permanente pre-fix. La cadena causal queda cerrada:
ls-sort aplanaba la prioridad xsessions/wayland-sessions → pin a
xfce-wayland (experimental, moría al instante) → greeter permanente;
con la prioridad explícita lightdm pinea xfce X11 → sesión viva.

## kubuntu-24.04.5 — anomalía frame resuelta: de-live incompleto (19:05)

El RETRY pasó formal (rc=0 18:55) con la batería honesta plasma verde
(dm-running/session-up/de-proc/de-apps/autologin-conf/session-user
todos rc=0) — pero el frame final mostraba la ventana del instalador
live ("Try/Install Kubuntu") en vez del escritorio. La investigación
descartó las hipótesis de harness:

- verify corrió como paso formal post-provision contra el sistema
  INSTALADO (secuencia de pasos en events.jsonl; user-1000.slice con
  sesión de dev en el shutdown final; los checks honestos son
  imposibles en el entorno live, donde no existe el usuario dev)
- el frame de verify-time (18:54:31) muestra la MISMA ventana — no es
  artefacto de timing de captura

Root cause real — defecto de-live del producto: el serial del install
muestra la cadena causal completa. La purga eliminó calamares,
calamares-settings-kubuntu y casper correctamente, pero
kubuntu-installer-prompt NO entraba en la regex de purga — y ese
paquete hard-depende de calamares-settings-kubuntu. Resultado: el
primer apt-get install falló con "unmet dependencies", y el paso
apt --fix-broken "sanó" el árbol REINSTALANDO calamares +
calamares-settings-kubuntu + calamares-settings-ubuntu-common. El
sistema provisionado arranca la sesión plasma como dev (autologin
correcto — por eso la batería da verde) pero el autostart del
installer-prompt lanza la ventana de bienvenida del instalador dentro
de la sesión del usuario — la promesa zero-config rota de la forma
más visible posible.

Fix e085bccc: la regex de purga cubre la familia *-installer-prompt,
manteniendo el árbol de dependencias consistente — nada reinstala el
stack del instalador. Validación end-to-end encadenada en la lane
kubdeliv tras el fedora-retry.
