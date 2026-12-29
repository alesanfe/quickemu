# Quickprovision — guías por marco, autoría de providers y troubleshooting

Complementa a `provisioning.md` (inventario, rúbrica y registro de deuda).
Este documento cubre el funcionamiento operativo de cada marco de
instalación, el contrato que debe cumplir un provider nuevo y una guía
de diagnóstico por familia. Todo lo descrito aquí está verificado contra
el código en `tools/quickprovision/`; cuando el comportamiento real de
un instalador difiera, la fuente de verdad es el código y los tests.

## 1. Flujo `seedBootSpec` de extremo a extremo

La mayoría de providers sigue el mismo patrón:

1. **Extracción** — `iso.go` localiza kernel e initrd dentro de la ISO
   (ISO9660, con tolerancia a truncamiento y Rock Ridge). Los nombres de
   directorio se normalizan; los candidatos bajo el directorio pedido
   tienen prioridad y un par kernel/initrd de versiones distintas se
   rechaza (caso NixOS).
2. **Render** — el provider genera el payload en `artDir/` (kickstart,
   preseed, autoinstall, ignition, answer-file serial…).
3. **Seed server** — `net.go` levanta un HTTP efímero en `10.0.2.2`
   (slirp) que sirve solo basenames de una allowlist (`ks.cfg`,
   `preseed.cfg`, `user-data`, `meta-data`, `install.sh`, …). Nunca
   sirve `id_ed25519`, `serial.log`, `http.log`, estado ni dotfiles;
   cada petición queda registrada en `http.log` (método, path, status —
   nunca el query string).
4. **Boot** — `runner_vm.go` arranca QEMU con los boot args efectivos
   (`console=ttyS0`, `ip=dhcp`, URLs `http://10.0.2.2:<port>/…`). Los
   args quedan registrados en el evento `run.started`.
5. **Install** — `driveInstall` del provider habla con la consola
   serie: login, envío del comando de instalación, espera de marcadores.
6. **Completion** — uno de tres mecanismos (ver §6).
7. **Post** — `wait-ssh`, `verify`, `shutdown`, `seal`. `seal`
   elimina `id_ed25519` y escribe `SHA256SUMS` sobre los artefactos.

## 2. Marcos de instalación

### NoCloud / cloud-init (`nocloud-image`, `ubuntu-autoinstall`, `kairos-configurl`)

- `WriteSeedISO` reconstruye una ISO seed (genisoimage/xorriso) con
  `user-data`, `meta-data`, `vendor-data` y `network-config`.
  `meta-data` es JSON compatible con la especificación NoCloud
  (`instance-id`, `local-hostname`).
- Ubuntu autoinstall usa el mismo seed NoCloud pero con
  `autoinstall` en `user-data`; el kernel/initrd se extraen de
  `casper/` de la ISO live.
- Kairos consume `config.yaml` servido por HTTP (`configurl`) además
  del seed ISO; el CIDATA va por IDE cdrom.

### Ignition (`flatcar-ignition`, `coreos-ignition`, `combustion`)

- Flatcar y CoreOS: el provider escribe un config Ignition (JSON con
  `ignition.version`, `kernel`, `passwd`, `storage`, `systemd` units)
  y lo sirve o lo embebe según el caso. La finalización es `completeSerial`:
  se espera un marcador en la consola serie.
- Combustion usa el formato `butane`/Ignition ligero con sus propias
  claves; no comparte renderer con los otros dos.

### Preseed (`debian-preseed`, `ubiquity-preseed`)

- Debian preseed: el payload es un fichero preseed clásico servido por
  HTTP y referenciado con `auto url=` en los boot args. La detección de
  layout (`/preseed.cfg` vs estructuras alternativas) está cubierta por
  fixtures en `providers_autoinstall_test.go`.
- Ubiquity: variante del preseed para el instalador de escritorio
  Ubuntu; sus 14 casos de matriz cubren releases y layouts distintos.

### Kickstart/Anaconda (`anaconda-kickstart` y derivados)

- 24 casos de matriz comparten el dialecto Kickstart pero cada
  distribución tiene su propia entrada (`inst.ks`, `ks.cfg`,
  variantes de path de kernel). openEuler usa `inst.ks` como boot arg.
- Ultramarine (`ultramarine-live`) es la excepción deliberada: Anaconda
  corre en foreground bajo `timeout -k 30 3300` heredando el tty serie;
  si muere, hay fallback `rpm --root` que busca RPMs en
  `/var/tmp/dnf.package.cache` y rutas alternativas. El marcador de
  fallo va partido (`__UM_INSTALL_F''AIL__`) para que `set -x` no lo
  auto-falsifique (QP-REG-003).
- La fuente de paquetes la decide `kickstartNetinst` con tres señales
  (nombre de OS, edición y basename del ISO): medios repo-less
  (netinst/boot/netinstall, ovirt-node, ultramarine, springdale)
  omiten `cdrom` para que anaconda use el mirror por defecto —
  springdale además recibe `url --url=` explícito porque su ISO no
  trae `.treeinfo`. Los ISO `minimal` (rocky/tencentos/opencloudos)
  sí tienen repo local pero incompleto: conservan `cdrom` y ganan
  líneas `repo --baseurl=` a mirrors públicos verificados que cubren
  AppStream (donde vive `qemu-guest-agent`). Un aborto de anaconda
  también hace poweroff — `completion.failRegex` re-escanea
  `serial.log` tras el completion wait y convierte ese falso éxito
  en `run.failed` en `await-install` en vez de fallar en
  `launch-installed` sobre un disco vacío.

### Drivers seriales propios (`provider_serial_*.go`)

`driveSerialScript` (`provider_serial.go`) implementa el baile común:
esperar prompt de login (o detectar autologin), enviar credenciales si
hacen falta, esperar prompt de root, enviar `curl -sf
http://10.0.2.2:%d/install.sh | sh`, y consumir marcadores sobre un
stream ordenado (`serMark` evita que prompts antiguos disparen pasos
posteriores). Los providers que NO usan el helper tienen driver propio
en `provider_serial_<name>.go`: Alpine (inyección apkovl +
`setup-alpine -ef`), Arch/Artix/Calculate/Gentoo/Guix/NixOS/Slackware/
Void (pacman/basestrap/stage3/babash/nixos-rebuild), Parrot/TurnKey
(live con persistencia), Ultramarine (anaconda+rpm fallback),
HardenedBSD (loader dance), FreeBSD/NetBSD (installs de sets),
VyOS/OpenWrt/RouterOS (consolas de appliances), OpenBSD (autoinstall).

### Proxmox (`proxmox-autoinstall`)

- El protocolo real de Proxmox NO escanea volúmenes `PROXMOX_ANSWER`:
  `unconfigured.sh` solo entra en modo automático cuando existe
  `/cdrom/auto-installer-mode.toml` **dentro del propio ISO
  instalador**, y ese archivo selecciona el answer source (iso /
  partition / http). Por eso `prepare()` reescribe el ISO con la
  herramienta oficial `proxmox-auto-install-assistant prepare-iso
  --fetch-from iso --answer-file answer.toml --on-first-boot
  firstboot.sh`: queda `proxmox-auto.iso` (~1.7GB, borrado
  post-install) con el modo file, el answer embebido, el script de
  primer arranque (source `from-iso` — no depende del seed server,
  que ya está cerrado cuando el guest instalado bootea) y una
  entrada "Automated Installation" en el menú GRUB. La herramienta
  se resuelve PATH → caché de usuario (`~/.cache/quickprovision/…`,
  descarga el .deb de download.proxmox.com la primera vez) y
  requiere `xorriso` en PATH — sin ambos el prepare falla con error
  claro.
- `answer.toml` sigue el schema que valida `validate-answer`:
  `[global]` exige `fqdn`; `keyboard`/`reboot-mode`/`ordering` usan
  los enums del instalador (`en-us`, `power-off`, `network-online`)
  — `renderProxmoxAnswer` traduce los keymaps X11 del perfil.
- El menú GRUB del ISO no tiene timeout y sale por ttyS0: el driver
  espera `Press enter to boot`, lee la cola del serial y envía Enter
  solo si el menú lista "Automated Installation" (primer entry del
  ISO preparado), o Down×2+Enter a "Terminal UI, Serial Console"
  en un ISO sin preparar. Luego funciona como expect-loop durante
  la espera del webhook — algunas builds siguen pidiendo el EULA de
  forma interactiva incluso en modo autoinstall, así que `<I
  agree>` (preseleccionado) se acepta con Enter cuando aparece.
  Completion = `completeWebhook`: el guest hace `POST /done` al
  seed server, que escribe `.install-done`; el runner espera el
  marcador y apaga la VM, con fallback a poweroff si el guest se
  apaga solo. El body del webhook debe ser JSON no vacío y acotado.

### Windows (`windows-autounattend`)

- Genera `autounattend.xml` (todo valor controlado por el usuario pasa
  por `xmlEscape`) y una `unattended.iso`; descarga `virtio-win.iso`
  desde fedorapeople. Completion por poweroff del instalador.
- Bajo TCG (sin KVM) en `windows-server`, prepare fuerza
  `boot="bios"` (SeaBIOS por omisión de pflash) y renderiza la
  variante MBR del answer file — OVMF+BDS expira en el El Torito/UDF
  del ISO bajo emulación. Con aceleración hardware se mantiene
  UEFI/GPT. `windows` (11) no tiene fallback: exige UEFI.

### Visual (`visual`)

- `interactive` por diseño: el plan termina en el lanzamiento de la VM;
  no hay instalación automatizada. Los tests verifican que el plan se
detiene ahí y no finge pasos posteriores.

### Attach (`run --attach`)

`quickprovision run --profile p.toml --attach <vm|dir|conf>` provisiona
una VM **ya instalada** — cubre justo el hueco de `visual` y
`appliance-image`: instalación manual completada, disco pre-imaginado
o cualquier VM creada fuera de quickprovision.

- Pasos: `attach → wait-ssh → provision → verify`. Nunca `resolve`,
  `acquire-image`, `shutdown` ni `seal` — y `shutdownVM` es no-op en
  cualquier fallo/cancel: la VM del usuario nunca se apaga.
- `attach` reutiliza el `port_forwards *:22` existente; si no existe y
  la VM está parada lo escribe en el conf antes de lanzar; si la VM ya
  corre pide `hostfwd_add tcp::P-:22` al socket monitor (HMP vía
  `quickemu-qmp`). Una VM corriendo sin red user-mode rechaza con
  error accionable.
- Auth: `identity.ssh_key_file` y/o `identity.password*` — la cadena
  de `reconfigureAuth`. Sin credenciales el paso falla nombrando ambos.
- `system.os`/`system.release` son **opcionales** bajo `--attach`:
  sin install que describir. El conf `guest_os` rellena `system.os`
  cuando falta (su vocabulario grueso mapea a las familias
  `platforms[]`); declarado actúa de expectativa — mismatch de familia
  ⇒ evento `warning` `OS_MISMATCH`.
- `identity.hostname` no declarado se queda vacío: attach nunca
  renombra una VM ajena.
- `reconfigure` sigue siendo la vía para re-aplicar a un run QP
  completado (journal + guards); `--attach` no exige historial.

## 3. Los tres mecanismos de completion

| Kind | Espera | Apagado |
|---|---|---|
| `completePoweroff` | desaparición del PID de QEMU | el propio guest |
| `completeSerial` | regex sobre datos NUEVOS del serial (`serMark`) | `shutdownVM` del PID exacto del run |
| `completeWebhook` | `.install-done` (POST /done) | `shutdownVM`, tolera poweroff espontáneo |

Reglas duras:

- Un poweroff a los pocos segundos de lanzar NO es un install
  completado: `awaitInstall` aplica un dwell mínimo
  (`minPoweroffDwell`) antes de aceptar la señal (QP-COMP-003).
- Ningún timeout se interpreta como éxito.
- `completeSerial` consume líneas: un prompt viejo no puede completar
  una fase posterior.

## 4. Seguridad y tratamiento de configuración

- `safeHostname` (DNS-safe, minúsculas) y `safeUsername` (subset
  POSIX válido en shell/Nix/sudoers/JSON) se aplican SIEMPRE en
  `loadProfile`, incluidos valores explícitos.
- Windows trunca el `ComputerName` a 15 bytes NetBIOS
  (`winNetBIOSName`): un perfil con `hostname = "windows-server-2019"`
  produce un guest cuyo hostname real es `windows-se-2019`. Los checks
  `[[verify]]` que comparen hostname deben esperar la forma truncada —
  el valor del perfil no es lo que el guest reporta.
- Locale, keyboard, timezone, RAM, boot y disk_size se sanitizan antes
  de renderizar.
- Passwords: CR/LF eliminados (se teclean verbatim en diálogos
  serie); Harvester los emite YAML-quoted.
- `ssh_authorized_keys`: solo sobrevive la forma estricta
  `type base64 [comment]`; opciones tipo `command=` se descartan.
- Seed server: allowlist de basenames, sin traversal (`..`,
  `%2e%2e`), sin query strings en logs, `POST /done` exige JSON no
  vacío acotado.
- `seal()`: borra `id_ed25519` y escribe `SHA256SUMS`. Si el operador
  define `QE_SIGN_CMD` (plantilla con `{file}`/`{dir}`, ejecutada vía
  `sh -c`), cada artefacto de evidencia presente se countersigna con la
  herramienta que elija (cosign/minisign/gpg/…); los fallos solo
  advierten salvo `QE_SIGN_REQUIRED=1`, que falla el step. El wait de
  instalación ≥15 min arma un guard de stall (`query-blockstats` vía
  QMP cada 30 s; lectura+escritura cuenta como actividad) que aborta
  tras `QE_STALL_MINUTES` (def. 20) sin I/O de disco.
- `provision.env = ["VAR", …]`: vars del host que se exportan dentro
  del `sh -c` de cada `provision.command` (opt-in por nombre, valor
  resuelto en runtime, unset = skip). Canal para API keys/secretos:
  viajan en el payload SSH, nunca en TOML, argv ni `ps`; `redact()`
  los enmascara en el event stream igual que `password_env`.
- `provision.commands[].reboot = true`: reinicia el guest tras el
  comando y re-dializa SSH (guard de uptime <180s contra guest lento)
  antes del siguiente comando — cambios de kernel/init efectivos.
- `finalize.scrub = true`: paso `scrub` entre verify y shutdown —
  virt-sysprep de golden: machine-id truncado (systemd lo regenera),
  ssh_host_* borrados SOLO si se escribió regen unit (systemd
  oneshot o OpenRC local.d — si no hay vía de regen las claves se
  conservan y se reporta), package cache, logs, /tmp, historiales,
  udev net rules y `cloud-init clean`. Best-effort por item
  (`provision.scrub` status `done|partial`), nunca aborta el run.
- `[[provision.users]]`: cuentas extra (`name`, `shell`, `groups`,
  `sudo`, `key`). Idempotente vía probe `id`; sudoers.d y
  authorized_keys se (re)aplican siempre — un run resumido converge.
- `[provision.sysctl]`: mapa clave=valor →
  `/etc/sysctl.d/99-quickprovision.conf` (ordenado) + `sysctl
  --system`. Claves dotted-name y valores de una línea, validados en
  load — un valor con `\n` no puede partir el fichero en directivas
  extra.
- Verify host-side (`type = "proc"|"tcp"|"qmp"|"qmp-probe"|
  "snapshot"|"manifest"`): se ejecutan SIN canal SSH — miden justo
  las capas de las que SSH depende. `proc` = pidfile + `kill -0`
  (vm-running), `tcp` = dial al forward del host (`port`, 0 = el
  puerto SSH del run; ssh-port-open), `qmp` = handshake QMP +
  `guest-ping` real (guest-agent-alive; ping fallido = QEMU vivo sin
  canal de agente), `qmp-probe` = solo la negociación de capabilities
  (qmp-responsive — distingue "QMP arriba, agente caído" de "QMP
  caído"), `snapshot` = `qemu-img snapshot -l` del disco del conf
  (`expect` = nombre; vacío = cualquiera), `manifest` = manifest.json
  sellado bajo `.quickprovision/*/` (installation-manifest-valid).
  Mismo timeout/retries/severity/`blocked` por dependencias que los
  checks de guest.
- Verify `type = "derive"` + `derive = "tool"|"service"|"daemon"|
  "web-service"|"mount"`: marcador parametrizado — `name` es el
  objetivo y el loader expande la pila atómica in-place (tool =
  `<x>-installed` binary + `<x>-runnable`; service = `<x>-running` +
  `<x>-enabled` + `<x>-no-restart-loop`; daemon = ambas; web-service =
  la pila service + `<x>-listening` (listener sobre `port`, por
  defecto 80) + `<x>-responds` (http sobre `url`); mount, con `path`
  obligatorio, = `<x>-mounted` + `<x>-writable`). `bin`/`package`/
  `service` sobreescriben el nombre sondeado; severity/platforms/
  timeout/needs del marcador se propagan a los átomos. `type =
  "binary"` + `bin` es el átomo de presencia (`command -v`) con
  auto-reparación por `repair_packages` (por defecto el propio `bin`).
  Átomos de una sola responsabilidad: `mount` (¿hay fs montada EN
  `path`?), `listener` (¿socket en LISTEN local sobre `port`? —
  distinto de `port` que *conecta*), `dns` (¿resuelve `host`?
  `expect` fija subcadena de la dirección), `version` (`<bin>
  --version` vs `expect` bajo `op`, comparación por componentes),
  `log` (¿cero entradas de journal ≥`state`=err en la ventana
  `value`=600s?, `service` = unidad opcional), `sysctl` (`sysctl -n
  <path>`, `expect` fija el valor).
- Política de reparación: `repair_level` gobierna la auto-ejecución
  del repair — `safe-auto` (por defecto, corre siempre),
  `safe-confirm`/`privileged-confirm` solo corren si el run lo aprueba
  (`automation.repair_approve` o `--repair-approve` en
  run/resume/reconfigure; si no → evento `pending-approval` y
  `repairPending` en el veredicto), `manual-only` nunca se auto-ejecuta
  (`manual-required`). `repair_id`/`repair_risk`/`repair_flags`
  (requires-reboot, creates-snapshot, changes-network,
  changes-permissions)/`repair_rollback` declaran el alcance para la
  UI de aprobación; `post_repair_checks` re-verifica checks anteriores
  tras una reparación exitosa (veredicto fresco con `postRepairOf`,
  los dependientes bloqueados se re-evalúan).
- `identity.autologin = true`: la VM arranca directo en el
  escritorio — el runner detecta el display manager y escribe su
  config de autologin (GDM/GDM3 merge en `custom.conf`, drop-ins
  `conf.d` para SDDM y LightDM — timeout 0 incluido —, LXDM,
  NODM, greetd, SLiM, emptty — con su grupo `nopasswdlogin` —,
  ly — `auto_login_user`/`auto_login_session` + PAM
  `ly-autologin` — y el recurso `DisplayManager.*.autoLogin` de
  xenodm en Linux/BSD; `autoLoginUser` + `/etc/kcpassword` en
  macOS cuando hay `identity.password` — con warning si
  FileVault está activo, el autologin no salta el unlock
  pre-boot —; `AutoAdminLogon`/`DefaultUserName` —
  `DefaultPassword` solo si hay password — en Windows, con
  warning en Server Core, que no tiene shell gráfica). Las rutas
  siguen el prefijo ports del OS (`/usr/local/etc` en
  FreeBSD/DragonFly, `/usr/pkg/etc` en NetBSD). Configurar no
  basta: cada DM configurado se habilita+arranca bajo el init
  detectado (`systemctl enable --now` + `set-default
  graphical.target`, `rc-update`, symlinks runsvdir de runit,
  `sysrc <dm>_enable=YES`, `rcctl`, `svcadm` en SMF,
  `update-rc.d`/`chkconfig` en sysv) y se reinicia si ya estaba
  corriendo para aplicar en este boot. Antes de nada
  materializa la cuenta identidad si falta (useradd/adduser/
  pw/dscl + home + password + keys + grupos de sesión +
  `nopasswdlogin`). Un guest **sin** DM no se abandona:
  instala el set lightdm del gestor propio (`dm_provided`),
  instala `icewm` si tampoco hay session files (`sess_provided`)
  y converge el stack necesario para pintar — xserver,
  elogind/seatd, eudev/udev (con coldplug+settle post-start
  para que el seat sea gráfico), dbus, polkitd (probe por
  binario, no por dirs de rules) — todo reportado en `deps`/
  `deps_missing`. Si aún no hay DM pero sí session files, cae
  a un drop-in `getty@tty1` + hook de perfil. Rechazos
  honestos: distros declarativas (skip con la vía declarativa),
  DM que no pudo instalarse (reportado) y usuario identidad
  que no pudo crearse (skip). Resultado en el evento
  `provision.desktop` (`autologin`, `user`, `dm`, `enabled`,
  `dm_provided`, `sess_provided`, `deps`, `deps_missing`,
  `rc`); lo que siga sin autologin produce `provision.skip`
  (`identity`/`autologin`), nunca un "configurado" fingido —
  RouterOS registra el mismo skip. El purpose `desktop` aporta
  la evidencia post-boot (session files, DM habilitado — o el
  getty override —, sesión gráfica activa, spice-vdagent
  corriendo) en linux/*bsd/illumos. **Seguridad**: quita
  la barrera del login — cualquiera con acceso a la consola/SPICE
  entra en la sesión; correcto en VMs dev/kiosco, incorrecto en
  cualquier cosa expuesta. El agente `spice-vdagent` se instala
  tras provisionDesktop (su probe de stack exige un DM ya
  presente), cubre stacks Wayland puros y BSD, y habilita el
  servicio `spice-vdagentd`/`spice-vdagent` según el init.
- Verify `type = "preset"` + `name = "basic"|"full"|"production"`:
  el loader expande el grafo del catálogo in-place antes de validar
  (basic = 15 checks anclados en vm-running→ssh-port-open→ssh-alive;
  full = +13 del perfil completo; production = full + ~30 de
  profundidad transversal — SSH semántico, identidad, rutas de red,
  recursos, ciclo de vida de servicios, más los derivados del propio
  perfil: os-version, timezone, expected-disk-size, snapshot-present,
  `<svc>-enabled`/`-no-restart-loop`, requested-packages-installed y
  provisioned-*). Los nombres generados colisionan con los
  declarados a propósito: redeclarar `disk-space` junto a un preset es
  error de validación, no sombreado.

## 5. Checklist para añadir un provider (QP-DOC-009)

Antes de integrar un provider nuevo:

1. **Ficha**: nombre, familia, ISO/imagen de referencia, artefactos,
   pasos, señal de fin, reinicios, limitaciones → `docs/provisioning.md`
   §2 y caso en `tools/qespec/e2e_provision_test.go` (`provisionMatrix`).
2. **Contrato**: implementar `prepare`, `dropConfKeys`,
   `postInstallFiles`, `needsSecondBoot`, `completion`, `interactive`,
   `sshUser` — los tests de contrato en `provider_contract_test.go`
   deben pasar sin tocarlos.
3. **Render**: payload + tests de render en `providers_render_test.go`
   (o suite propia), incluyendo escaping de campos de usuario.
4. **Drive**: `driveInstall` — reutilizar `driveSerialScript` si el
   flujo encaja; si no, driver propio con corpus de prompts en
   `serial_script_test.go` (fragmentación, CRLF, backspaces,
   resume sin reenvío del comando).
5. **Completion**: elegir el kind correcto; si es serial, el regex debe
   ser específico (nada que coincida con ruido de boot); si es webhook,
   recordar el body JSON.
6. **Tests negativos**: configuración inválida, artefacto ausente,
   instalación fallida — al menos uno por familia.
7. **Matriz**: añadir caso con `wantProvide`, `wantSteps`, timeouts y
   `notes`; `TestProvisionMatrixInventory` debe seguir cuadrando.
8. **Docs**: entrada en este documento si el marco es nuevo, y nota en
   el registro de deuda si queda algo pendiente de evidencia real.

## 6. Troubleshooting por familia

| Síntoma | Mirar primero |
|---|---|
| Instalador no arranca | `serial.log` cola + `events.jsonl` `run.started` (boot args reales); comparar con `wantSteps` de la matriz |
| Seed no llega | `http.log`: ¿llegó petición? ¿404 = basename fuera de allowlist o fichero no escrito? ¿conexión rechazada = server muerto antes de tiempo? |
| Prompt detectado tarde | prompts fragmentados: el matcher tolera fragmentos, pero un prompt radicalmente distinto necesita entrada en el corpus (`serial_script_test.go`) |
| Falso "install completado" | `completePoweroff` con poweroff prematuro → revisar dwell; `completeSerial` con regex amplio → el match consume hasta fin de línea, afinar el patrón |
| Webhook no dispara | `POST /done` debe ser JSON no vacío; comprobar en `http.log` si el guest llamó y con qué status |
| Poweroff inmediato | boot failure o kernel/initrd mal extraídos — QP-COMP-003 lo reporta como error, no como éxito |
| Secretos en logs | `http.log` nunca registra query string; si aparece un secreto en `serial.log` es salida del propio guest — revisar qué imprime el instalador |
| Post-install falla | `wait-ssh` timeout → `verify` nunca corre; revisar `http.log` y cola de `serial.log` para ver si el guest quedó en installer |
| `run rc=-1` sin `run.failed` en qespec | El hijo murió por señal — en la práctica suele ser el **watchdog de disco**: `events.jsonl` muestra `watchdog: host free space N MiB < 5120 MiB — aborting run`. No es bug del provider: liberar espacio en el FS del workdir (los qcow2 crecen durante installpkg) y reintentar |
| Instalación colgada tras `installpkg` | Si el script aborta antes de `poweroff`, el guest queda en `root@…:/#` hasta `install_timeout_min`. Con providers `completeSerial` el marker distingue éxito de fallo; con `completePoweroff` un fallo tardío puede colgar — revisar cola de `serial.log` |

## 7. Limitaciones conocidas (sin evidencia real)

Lo siguiente está cubierto por tests offline pero NO por una ejecución
KVM/WAN real; no debe citarse como verificado de extremo a extremo:

- Dialectos derivados de Anaconda (openEuler `inst.ks`, Springdale)
  comparten renderer pero no tienen ISO real ejercitada.
- Guix getty y prompts de appliances (VyOS/OpenWrt/RouterOS) tienen
  corpus de tests, no instalación real.
- Providers visuales/interactive (visual, parrot) se validan
  por contrato de plan, no por flujo completado.
- **slackware-live está verificado end-to-end en KVM real**
  (slackware64-15.0-install-dvd, 2026-11-15): installpkg de todas
  las series → `__SLACKWARE_SETUP_DONE__` → GRUB → 2º boot → SSH →
  verify → shutdown → seal. La ejecución destapó y fijó cuatro bugs
  reales: boot args `huge.s` (no `hugesmp`), `wget` (no `curl` en el
  initramfs), netconfig estático slirp (no hay
  `/usr/share/udhcpc/default.script`), bind-mounts `/dev|proc|sys`
  para chroot, GRUB en vez de LILO (no soporta virtio-blk) y el gate
  `doneMarker` para que un poweroff por fallo no sea falso éxito.
- **mageia-autoinst está verificado end-to-end en KVM real**
  (Mageia-9-x86_64 DVD, 2026-11-15, dos ejecuciones consecutivas
  PASS): drakx auto_install embebido en all.rdz → 18 pasos →
  poweroff → 2º boot legacy → NetworkManager+ifcfg → sshd → verify →
  shutdown → seal (`snapshot: prepared`). La certificación destapó
  once bugs reales; los decisivos: `sync` antes del poweroff forzado
  (el reboot(2) perl no sincroniza filesystems y virtio-blk no
  vuelca page cache — todas las escrituras postInstall morían en
  memoria), `networkmanager` en default_packages (sin él el sistema
  instalado no tiene NINGÚN gestor de red: systemd-networkd existe
  pero está deshabilitado y nada lee ifcfg-*), tmpfiles para
  `/run/sshd`, y un oneshot `qp-bootdiag` que vierte estado de red/
  sshd al console serie ~15s tras multi-user para que el próximo
  fallo silencioso sea legible en serial.log.
- **alpine-unattended está verificado end-to-end en KVM real solo en
  v3.22** (y se espera v3.19–v3.21 por la misma vía apkovl). En v3.23
  y v3.24 `setup-alpine` muere dentro de "Disk & Install" con
  `fchdir: Not a directory` + triggers apk error 127 — regresión del
  lado de Alpine, no del payload (mismo apkovl funciona en v3.22).
  `alpineReleaseOK` limita el provider unattended a v3.19–v3.22; las
  releases nuevas caen a `visual` hasta re-verificar upstream.
  Evidencia: `.quickprovision/<run>/serial.log` + `run.completed`
  en ejecuciones locales del 2026-11-15.
- **turnkey-clone está verificado end-to-end en KVM real**
  (turnkey-core-18.1-bookworm-amd64.iso, 2026-11-16): di-live no
  tiene modo unattended, así que el provider clona el 10root.squashfs
  live → MBR/ext4 → chroot fixups (fstab, machine-id, host keys,
  RUN_FIRSTBOOT=false, user+keys+sudoers, purge live-boot,
  initramfs sin hooks live, grub-pc i386-pc) → `__TKL_CLONE_DONE__`
  → poweroff → 2º boot SeaBIOS (boot="legacy") → multi-user.target
  con ssh.service + serial-getty@ttyS0, sin wizard firstboot ni
  búsqueda de medio live. La validación destapó dos bugs reales:
  el EXIT trap xtraceaba su propia definición `set -x` y un
  `__TKL_CLONE_FAIL__` literal leía como fallo instantáneo (ahora el
  marcador se construye vía `$TM`), y la ausencia de udev bajo
  `init=/bin/sh` dejaba `/dev/vda1` sin nodo (mknod desde
  `/sys/class/block/*/dev`). turnkey-live (19+) tiene su propia
  evidencia en la corrida batch del 2026-11-16 (`TKL_RC=0`, install
  unattended completo en ~40s sobre ISO real).
- **netbsd-sets está verificado end-to-end en KVM real**
  (NetBSD-11.0-amd64, 2026-11-19/20): sets extraídos → MAKEDEV en el
  target → chroot fixups → 2º boot → slim+icewm con sesión X real
  visible en screendump; verify 3/4 con `desktop-active-session`
  PASS (únicamente `spice-vdagent` es skip honesto — no existe en
  pkgsrc). La campaña destapó: `/dev/null` creado como fichero por
  un redirect de chroot pre-MAKEDEV (MAKEDEV ahora corre tras
  extraer los sets), `slim.conf` vacío cuando `pkg_add -I` salta el
  +INSTALL (ahora se siembra desde el ejemplo de pkgsrc), `.xsession`
  ausente en la rama slim (Xsession cae al fallback ctwm), y el poll
  de escalado sudo/doas quemando 5 min con `sshUser=root`.
- **artix-basestrap está verificado end-to-end en KVM real**
  (artix-base-openrc-20261102, 2026-11-20): el live ISO no expone
  getty en ttyS0 y el typing VGA por sendkey perdía carreras contra
  los campos del getty, así que el driver bootea el kernel extraído
  con `init=/bin/sh` — shell root en serial que levanta slirp estático
  (10.0.2.15/24 vía 10.0.2.2), exporta PATH, pre-crea `/dev/pts` y
  `/dev/shm` en el devtmpfs vivo para que el chroot de basestrap
  monte, descarga install.sh del seed HTTP y reporta
  `QP-ARTIX-DONE`/`QP-ARTIX-FAILED` por el failMarker serial.
  `label=<volid>` alimenta el hook mkinitcpio y el shell de emergencia
  `[rootfs ~]#` reintenta el label poll con `exit`. Desktop: 4/4 —
  session-files, display-manager, spice-vdagent y active-session
  PASS tras el fix split-init (`lightdm-openrc`, `spice-vdagent-openrc`,
  `qemu-guest-agent-openrc` en world; sin ellos rc-update no tiene
  /etc/init.d que habilitar).
- **gentoo-stage3: install verificado; provision.desktop converge
  lento por naturaleza** (gentoo-latest-minimal, 2026-11-19/20):
  stage3+chroot instala y bootea; el attach provisiona
  qemu-guest-agent + spice-vdagent + lightdm correctamente pero
  `emerge icewm` desde fuente excede la ventana de verify (~30-60
  min de build real). lightdm queda instalado+enabled+corriendo;
  el resto converge en el siguiente attach una vez emerge termina
  (los paquetes merged persisten). No es un fallo del mecanismo —
  es el coste intrínseco de compilar el desktop.
- **Familias sin provider automatizado (limitación honesta)**:
  photonos (tdnf), solus (eopkg), clearlinux (swupd), chimera
  (apk+dinit), dragonflybsd, q4os, antix, pclinuxos resuelven a
  `visual` — quickprovision adquiere la imagen, construye el conf y
  la lanza, pero la instalación es manual y provision/verify solo
  llegan vía `--attach` una vez el guest tiene SSH. easyos
  (image_type=raw) usa appliance-image: el disco pre-imagen arranca
  sin instalador; sin sshd nativo el provision reporta skip honesto.
  Los sets `desktopDMSets` ya cubren urpmi/tdnf/eopkg por si un
  attach futuro los ejercita.

Cada limitación tiene tarea de cierre en el registro de deuda de
`provisioning.md` §4; cuando una Ejecución real exista, mover el estado
y enlazar la evidencia.
