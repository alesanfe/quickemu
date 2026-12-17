# Quickprovision — arquitectura, inventario y calidad

Estado: canónico. Este documento es la fuente de verdad del subsistema
de provisioning; `tools/quickprovision/provider_inventory_test.go`
verifica que el inventario coincide con el código en cada ejecución.
Las guías operativas por marco, la checklist de autoría de providers y
el troubleshooting están en
[quickprovision-operators.md](quickprovision-operators.md).

## 0. Aceptación de evidencias y alcance de la evaluación

La existencia de una celda de matriz, un `plan` correcto o un job programado
no demuestra una instalación. `e2eLevel()` expresa el **techo planificado**;
las evidencias de una ejecución concreta deben demostrar el nivel alcanzado.
Un `run.completed` demuestra la finalización del pipeline, no por sí solo
que todas las comprobaciones del entorno hayan pasado.

La revisión usa como referencias ISO/IEC 25010:2023 (calidad del producto),
ISO/IEC/IEEE 29119-2:2021 (procesos de prueba), ISO/IEC 25019:2023 (calidad
en uso) y principios de integridad y protección de evidencias de NIST
SP 800-53 Rev. 5. Es una evaluación técnica orientada por esos modelos,
**no una certificación ni una declaración de conformidad con sus cláusulas**.
Los resúmenes públicos no sustituyen el texto normativo completo.

| Control local | Requisito observable | Evidencia / prueba | Límite de la afirmación |
|---|---|---|---|
| EV-01 — integridad | Cada check planificado tiene exactamente un resultado; no hay ids extra | `probeIntegrity`, `TestProbeIntegrity`, `TestEnvironmentEvidenceAcceptance` | Valida completitud del protocolo, no que un guest hostil diga la verdad |
| EV-02 — canales | SSH, QGA y serial conservan identidad del check y código de salida | `TestEnvironmentChannelIntegrity`, `TestSerialEnvExec`, `TestProbeTerminalFraming` | SSH/QGA simulados validan transporte; cada SO necesita ejecución real |
| EV-03 — aceptación | Evidencia ausente, parcial, duplicada o fallida impide aprobar la campaña | `assertEnvironmentEvidence` en `TestProvisionRunE2E` | Los casos interactivos/appliance conservan su techo inferior; no se promocionan a validación operacional |
| EV-04 — cobertura | La clasificación incluye todos los SO de la matriz y usa vocabulario cerrado | `TestEnvCheckFamilyCoversMatrix`, `TestEnvCheckFamilyVocabClosed`, `TestProvisionPlanMatrix` | Cobertura estática, no instalaciones ejecutadas |
| FN-01 — funcionalidad | Red, almacenamiento, servicios, identidad y roles producen resultados explícitos | `envPlanFor`, `[[verify]]`, `verifyChecks` | Proceso escuchando no demuestra un vhost o transacción de negocio correctos; declararlos en `[[verify]]` |
| RL-01 — fiabilidad | Soak y reboots solicitados no pasan con muestras vacías, cancelación o canal ausente | `soak.complete`, `bootTrials.complete`, `TestTemporalEvidenceUnavailable` | Faltan campañas prolongadas y varias repeticiones por plataforma para afirmar estabilidad |
| PF-01 — rendimiento | Se mide bajo recursos y acelerador conocidos | `bench-*`, recursos del perfil | Umbrales absolutos no sustituyen regresiones contra baseline ni comparación KVM/TCG |
| SC-01 — secretos | La batería no inserta la contraseña del perfil en comandos que se puedan ecoar | `TestEnvironmentPlanDoesNotEmbedPassword`; `sudo-auth` declara RC=77 | La autenticación por contraseña requiere un canal dedicado no ecoable; no está demostrada por este skip |
| UX-01 — interacción | Hay framebuffer válido y evidencia visual revisable | `TestVisualEvidenceRealQEMU`, `visual`, `screen-final.ppm` | SeaBIOS con texto no demuestra escritorio sano, respuesta a tareas ni calidad estética; hacen falta escenarios con referencias visuales |
| OP-01 — reproducibilidad | El informe distingue planificación, ejecución, resultado e infraestructura | `envChecks.planned/complete/status/notExecuted/errors` en `guest-evidence.json` y `run-summary.json` | Procedencia/frescura de todos los artefactos y ejecución reproducida siguen requiriendo revisión |

### Estados que no deben confundirse

- `passed`: batería completa sin fallos observados.
- `failed`: defecto observado; no se transforma en skip para hacer verde una celda.
- `not-applicable`: todos los checks devuelven RC=77; no equivale a éxito operacional.
- `incomplete`: faltan resultados, hay duplicados/ids extra, falla el transporte
  o no puede completarse una capa solicitada.
- `notExecuted`: ids concretos sin resultado. Un skip del arnés completo no
  demuestra que los checks del guest sean no aplicables.

La campaña exige evidencia completa y coherente para las celdas operacionales.
Con `QESPEC_PROVISION_E2E=1`, KVM ausente es un error de precondición, no un
PASS por skip, salvo la aceptación explícita de TCG con `QESPEC_ALLOW_TCG=1`.
El modo normal, sin esa variable, mantiene las pruebas de
instalación inertes. Una campaña bloqueada no se cuenta como ejecutada.

### Comparación con marcos de validación

[openQA](https://open.qa/docs/) separa jobs, módulos, resultados y referencias
visuales (*needles*). Aquí se aplican la separación planificación/resultado y
la aceptación por evidencia; la heurística de color de un screendump **no es**
equivalente a sus aserciones visuales.
[LISA](https://github.com/microsoft/lisa) separa orquestación, requisitos del
entorno y suites funcionales. Sus categorías de arranque, red, almacenamiento,
reinicio y rendimiento orientan el inventario, pero no se ha ejecutado LISA
ni se afirma equivalencia de cobertura.

Referencias públicas: [ISO 25010](https://www.iso.org/standard/78176.html),
[ISO 29119-2](https://www.iso.org/standard/79428.html),
[ISO 25019](https://www.iso.org/standard/78177.html),
[NIST SP 800-53 Rev. 5](https://nvlpubs.nist.gov/nistpubs/SpecialPublications/NIST.SP.800-53r5.pdf).

## 1. Arquitectura

`quickprovision` convierte una VM recién descargada (conf + imagen) en
un sistema instalado y accesible por SSH. La pieza central es la
interfaz `provider` (`tools/quickprovision/provider.go`):

| Método | Contrato |
|---|---|
| `prepare(r)` | Escribe media de respuesta (seed ISO, answer-file, config drive) y reescribe el conf para el arranque automatizado (kernel/initrd/boot_args, display=none, sockets serial/monitor, port_forwards). |
| `dropConfKeys()` | Claves del conf a eliminar antes del primer arranque del sistema instalado — lo que re-dispararía el instalador. |
| `postInstallFiles()` | Ficheros del vmDir a borrar al reconfigurar (p.ej. ISO de respuesta que el launcher auto-adjunta). |
| `needsSecondBoot()` | `true` = la ejecución para el boot de instalación y relanza; `false` = imagen preinstalada, arranca directo al sistema final. |
| `completion()` | Plan tipado de finalización (`completionKind`): `completePoweroff`, `completeSerial` (regex), `completeWebhook`. |
| `interactive()` | `true` = el usuario completa un instalador gráfico (provider `visual`). |
| `sshUser(p)` | Login que el seed instala. |

El orquestador (`runner_vm.go awaitInstall`) nunca parsea strings de
completion: si el provider implementa `serialDriver` (`driveInstall`),
el driver guía la instalación tecleando en la consola serie; si no,
espera el mecanismo declarado — exit de qemu (poweroff), marcador en
serial.log, o webhook `.install-done`.

### Marcos de instalación (7)

1. **`seedBootSpec`** — answer-file renderizado → servidor HTTP slirp
   (`10.0.2.2:<port>`) → `boot_args` apunta a la URL. Usado por
   anaconda-kickstart, opensuse-autoyast, mageia-autoinst,
   harvester-configurl. `prepareSeedBoot` comparte extracción de
   kernel/initrd con layouts alternativos (`alts`).
2. **NoCloud / cloud-init** — `buildSeed` genera user-data/meta-data
   (JSON ⊂ YAML por compatibilidad cirros-init) + `seed.iso` vía
   diskfs. nocloud-image, ubuntu-autoinstall, ubuntu-desktop-autoinstall,
   combustion (config drive Flatcar-style).
3. **Ignition** — flatcar-ignition (live env autologin `core`,
   `flatcar-install` con ignition embebido), coreos-ignition
   (imagen prehecha, `needsSecondBoot=false`).
4. **Preseed HTTP + boot ISO** — debian-preseed (d-i, multi-layout de
   extracción con fallback Devuan), ubiquity-preseed (casper).
5. **Serial-console scripted** — 25 providers `serialDriver`:
   11 delegan en `driveSerialScript` compartido (arch, artix,
   calculate, flatcar-ignition, gentoo, guix, live-clone, nixos,
   slackware, solus-clone, void) y 14 tienen driver propio
   (casper-clone, freebsd, hardenedbsd, macos-recovery, netbsd-sets,
   openbsd-autoinstall, openwrt-serial, parrot-live, proxmox,
   routeros-chr, turnkey-clone, turnkey-live, ultramarine-live,
   vyos-live).
   alpine-unattended es el
   caso especial: inyecta `setup.apkovl.tar.gz` en la ISO y el sistema
   corre `setup-alpine -ef` solo — no es serialDriver; su completion
   es `completeSerial` sobre `__ALPINE_SETUP_DONE__` porque el
   poweroff del guest no distingue éxito de fallo (rc=1 también
   apaga — visto en ejecución KVM real). slackware-live usa el mismo
   patrón vía `serialPrompt.doneMarker`: los serialDriver con
   `trap 'poweroff' EXIT` en su install.sh apagarían también en
   fallo, así que `awaitSerialDone` exige el marker antes de aceptar
   el poweroff (visto en ejecución KVM real: LILO murió con
   "experimental device 0xfd00" y el run anterior lo reportó como
   install completado).
6. **ISO remaster + webhook** — proxmox-autoinstall: el ISO
   instalador se reescribe con `proxmox-auto-install-assistant
   prepare-iso --fetch-from iso` (auto-installer-mode.toml +
   answer.toml embebido + entrada "Automated Installation" en el
   menú); el guest POSTea `.install-done` al seed server
   (`completeWebhook`, único).
7. **autounattend / visual** — windows-autounattend (XML, poweroff) y
   visual (interactivo por diseño).

## 2. Inventario canónico (47 providers)

Generado por `TestProviderInventoryDump`; cualquier cambio exige
actualizar este documento y el test.

| Provider | Marco | serialDriver | completion | 2º boot | interactive |
|---|---|---|---|---|---|
| alpine-unattended | apkovl ISO inject | no | serial `__ALPINE_SETUP_DONE__` | sí | no |
| attach | VM existente (`--attach` / TOML) — solo provision+verify, nunca apaga la VM | no | poweroff | no | no |
| anaconda-kickstart | seedBootSpec | no | poweroff | sí | no |
| appliance-image | pre-imaged disk (selfCompletes: el run acaba en launch) | no | poweroff | no | no |
| arch-pacstrap | serial (shared) | sí | poweroff | sí | no |
| artix-basestrap | serial (shared) | sí | poweroff | sí | no |
| calculate-clinstall | serial (shared) | sí | poweroff | sí | no |
| casper-clone | serial propio | sí | poweroff | sí | no |
| combustion | config drive | no | poweroff | no | no |
| coreos-ignition | ignition preimage | no | poweroff | no | no |
| debian-preseed | preseed HTTP | no | poweroff | sí | no |
| flatcar-ignition | ignition + serial | sí | serial-regex | sí | no |
| freebsd-shell | serial propio | sí | poweroff | sí | no |
| gentoo-stage3 | serial (shared) | sí | poweroff | sí | no |
| guix-serial | serial (shared) | sí | poweroff | sí | no |
| hardenedbsd-shell | serial propio | sí | poweroff | sí | no |
| harvester-configurl | seedBootSpec | no | poweroff | sí | no |
| kairos-configurl | seedBootSpec | no | poweroff | sí | no |
| k3os-configurl | kernel args `k3os.install.*` + config url | no | poweroff (`k3os.install.power_off`) | sí | no |
| kiwi-raw | KIWI `.install.iso` → raw GPT disk (squashfs→raw→qcow2, ESP grub.cfg→ttyS0) | sí | poweroff | no | no |
| knoppix-clone | serial (shared) | sí | poweroff | sí | no |
| live-clone | serial (shared) | sí | poweroff | sí | no |
| mageia-autoinst | seedBootSpec | no | poweroff | sí | no |
| macos-golden | ssh bootstrap (pw→key) | no | poweroff | no | no |
| macos-recovery | HMP screen (screendump+sendkey) | sí | poweroff | sí | no |
| netbsd-sets | serial propio | sí | poweroff | sí | no |
| nixos-serial | serial (shared) | sí | poweroff | sí | no |
| nocloud-image | nocloud | no | poweroff | no | no |
| openbsd-autoinstall | serial propio | sí | serial-regex | sí | no |
| opensuse-autoyast | seedBootSpec | no | poweroff | sí | no |
| openwrt-serial | serial propio | sí | poweroff | sí | no |
| parrot-live | serial propio | sí | poweroff | sí | no |
| photon-kickstart | seedBootSpec | no | webhook | sí | no |
| proxmox-autoinstall | remaster+webhook | no | webhook | sí | no |
| rancheros-configurl | cloud-init url datasource | no | poweroff (`ROS_RC` fail-regex) | sí | no |
| routeros-chr | serial propio | sí | poweroff | sí | no |
| slackware-live | serial (shared) | sí | serial `__SLACKWARE_SETUP_DONE__` | sí | no |
| solus-clone | serial propio | sí | poweroff | sí | no |
| turnkey-clone | serial propio | sí | poweroff | sí | no |
| turnkey-live | serial propio | sí | poweroff | sí | no |
| ubiquity-preseed | preseed HTTP | no | poweroff | sí | no |
| ubuntu-autoinstall | subiquity | no | poweroff | sí | no |
| ubuntu-desktop-autoinstall | subiquity desktop | no | serial-regex | sí | no |
| ultramarine-live | serial propio | sí | poweroff | sí | no |
| visual | interactivo | no | poweroff | no | sí |
| void-xbps | serial (shared) | sí | poweroff | sí | no |
| vyos-live | serial propio | sí | poweroff | sí | no |
| windows-autounattend | autounattend | no | poweroff | sí | no |

**Recuentos reconciliados** (corrigen el análisis inicial):

- **47 providers** en `providerCtors` (el análisis decía 34 — el mapa
  siempre tuvo 35; `TestProviderInventoryCount` lo pinea, y cada
  provider nuevo lo incrementa: macos-recovery 36, macos-golden 37,
  turnkey-clone 38, appliance-image 39, casper-clone 40, attach 41,
  photon-kickstart 42, solus-clone 43, live-clone 44, knoppix-clone
  45, rancheros-configurl 46, k3os-configurl 47).
- **25 serialDriver** (driveInstall propio o delegado — incluye
  macos-recovery, que conduce recoveryOS por el monitor HMP en vez
  de por puerto serie).
- **11** comparten `driveSerialScript` — flatcar-ignition vive en
  `provider_misc.go` y el censo original de "ocho" lo omitió;
  solus-clone fue el décimo (init=/bin/sh + clonado del squashfs
  dmsquash-live, mismo patrón que artix/turnkey); live-clone es el
  undécimo y generaliza el clonado a cualquier live rootfs
  (debian-live, dracut, archiso merged, modular slax/antiX).
- **2834 casos** de matriz `qespec` sobre 45 de los 47 providers
  registrados — una por celda `os×release×edición×arch` del
  catálogo COMPLETO (2785 celdas; 2540 casos amd64 + 294 arm64 de
  las 38 entradas multi-arch; experimental/archived/discontinued
  incluidas porque sus URLs siguen resolviendo — `quickget
  --check` lo confirma; 124 cubiertas por los 173 casos base a
  mano más 2661 generadas por `gen-matrix-cases.py`, que prueba
  cada celda con `quickprovision plan` a SU release Y arch — la
  inferencia de provider es release-aware: turnkey≥19→live,
  alpine floors, freepbx 17 vs 16). La enumeración replica
  `editionsFor` de variant.go: `release_editions` sobreescribe el
  set por release cuando existe y un set efectivo vacío produce
  la celda sin-edición `(os, rel, "")` — las entradas sin
  `editions` aportan una celda por release (1095 celdas que una
  enumeración previa con filtro incorrecto omitía), re-pineado
  tras la regen completa
  (los launch-ended cubren appliance-image y visual;
  `attach` es la herramienta --attach sobre VM existente, no un
  provider de instalación; el único provider de instalación sin lane
  es `combustion`: la imagen MicroOS kvm del catálogo no dispara
  `firstboot.target` en QEMU/KVM — gap documentado, no silencio).
- Completion: **poweroff 32**, serial-regex 5 (alpine, flatcar,
  openbsd, slackware, ubuntu-desktop), webhook 1 (proxmox); los
  launch-ended (appliance-image, visual) completan en el propio
  launch — sin wait posterior — pero desde el boot-probe registran
  evidencia real de arranque (`boot-evidence.json`, ver abajo).
- Concentración de casos (denominador = 107 casos): anaconda 21 (19,6 %),
  ubiquity 13 (12,1 %), nocloud 12 (11,2 %), debian 11 (10,3 %),
  ubuntu-desktop 7 (6,5 %) → top-5 = **64 casos (59,8 %)**. El "44 %"
  del informe mezclaba providers con casos; el denominador correcto
  es casos.

### 2.1 Cobertura de configuración post-install

Lo que cada provider deja configurado en el sistema instalado —
usuario del perfil (U), sudo (S), sshd (H), qemu-guest-agent (A),
red persistente (N), hostname (n), consola serial post-install (C),
bootloader (B).

| Provider | U | S | H | A | N | n | C | B | Notas |
|---|---|---|---|---|---|---|---|---|---|
| alpine-unattended | ●¹ | · | ● | ● | ● | ● | ● | ● | sshUser=root; USEROPTS da grupos de hardware, no privilegio |
| anaconda-kickstart | ● | ● | ● | ● | ● | ● | ● | ● | user --groups=wheel + %post serial-getty |
| arch-pacstrap | ● | ● | ● | ● | ● | ● | ● | ● | qga pacstrap aparte (parabola-safe) |
| artix-basestrap | ● | ● | ● | ● | ● | ● | ● | ● | qga-openrc best-effort |
| calculate-clinstall | ● | ● | ● | ◐ | ● | ● | ● | ● | qga via emerge best-effort (binhost) |
| casper-clone | ● | ● | ● | ● | ● | ● | ● | ● | validado en KVM real (lubuntu-24.04) |
| combustion | ● | ● | ● | ●² | ●² | ● | · | ● | MicroOS kvm trae qga; serial de la imagen |
| coreos-ignition | ● | ● | ● | ● | ●² | ● | ●² | ● | qga como unit ignition |
| debian-preseed | ● | ● | ● | ● | ● | ● | ● | ● | pkgsel incluye openssh+qga |
| flatcar-ignition | ● | ● | ● | ● | ●² | ● | ●² | ● | flatcar trae serial+qga de plataforma |
| freebsd-shell | ● | ● | ● | ● | ● | ● | ● | ● | loader.conf comconsole + pkg sudo/qga |
| gentoo-stage3 | ● | ● | ● | ● | ● | ● | ● | ● | qga via emerge getbinpkg |
| guix-serial | ● | ● | ● | ● | ● | ● | ● | ● | agetty-ttyS0 + qemu-guest-agent-service |
| hardenedbsd-shell | ● | · | ● | · | ● | ● | ● | ● | root+usuario wheel; sin sudo/pkg offline |
| harvester-configurl | appliance | | ● | ●² | ◐ | ● | · | ● | root-only; net = mgmt iface por defecto (sin install.networks); qga en la imagen |
| kairos-configurl | ● | ● | ● | · | ●² | ● | ● | ● | grub default_cmdline serial |
| kiwi-raw | ● | ● | ● | · | · | ● | ● | ● | sshd+rede da imagem; serial bootstrap root→key + useradd wheel |
| live-clone | ● | ● | ● | ● | ● | ● | ● | ● | clonado del rootfs live (merged / o squashfs+anidado); sshd+qga por pm nativo best-effort; de-live genérico; grub i386-pc |
| mageia-autoinst | ● | ● | ● | ● | ● | ● | ● | ● | serial-getty@ttyS0 explícito |
| macos-* | ● | ● | ● | n/a | ●² | ● | n/a | ● | dscl/RemoteLogin; qga no existe en macOS |
| netbsd-sets | ● | ◐³ | ● | · | ● | ● | ● | ● | wheel+su; qga inviable offline (pkgsrc) |
| nixos-serial | ● | ● | ● | ● | ● | ● | ● | ● | qemuGuest + kernelParams ttyS0 |
| nocloud-image | ● | ● | ● | ● | ●² | ● | ●² | ● | cloud image ya trae serial/sshd |
| openbsd-autoinstall | ● | · | ● | · | ● | ● | ● | ● | usuario en wheel sin doas.conf — modelo root; com0 en answers |
| opensuse-autoyast | ● | ● | ● | ● | ● | ● | ● | ●⁵ | serial-getty@ttyS0 post-script |
| openwrt-serial | appliance | | ● | · | ● | ● | ● | ● | dropbear+root; qga sin net offline |
| parrot-live | ● | ● | ● | ● | ● | ● | ● | ● | |
| proxmox-autoinstall | appliance | | ● | ●² | ● | ● | ● | ● | root+UI web por diseño |
| routeros-chr | appliance | | ● | · | ● | ● | ● | ● | RouterOS sin qga |
| slackware-live | ● | ● | ● | · | ● | ● | ● | ● | qga fuera de repos oficiales |
| solus-clone | ● | ● | ● | ● | ● | ● | ● | ● | sshd+qga desde bundle eopkg local (sin solver); ldd -r de los binarios nuevos decide si hace falta upgradear el resto del bundle; net = NetworkManager del rootfs clonado |
| turnkey-live | ● | ● | ● | ● | ● | ● | ● | ● | chroot en extra_commands (base64) |
| turnkey-clone | ● | ● | ● | ● | ●² | ● | ● | ● | qga apt best-effort; net = interfaces de la imagen (eth0 fijado) |
| ubiquity-preseed | ● | ● | ● | ● | ● | ● | ● | ● | qp-sshd oneshot + grub serial |
| ubuntu-autoinstall | ● | ● | ● | ● | ● | ● | ● | ● | late-commands grub serial |
| ubuntu-desktop-autoinstall | ● | ● | ● | ● | ● | ● | ● | ● | user-data runcmd (sin late-commands en schema desktop) |
| ultramarine-live | ● | ● | ● | ● | ● | ● | ● | ● | grub serial hand-wired |
| void-xbps | ● | ● | ● | ● | ● | ● | ● | ● | qemu-ga/qemu-guest-agent por detección |
| vyos-live | appliance | | ● | ●² | ● | ● | ●² | ● | qemu-ga+serial integrados en imagen; host-name vía expect |
| windows-autounattend | ● | ●⁴ | ● | ● | ● | ● | n/a | ● | qemu-ga.msi + OpenSSH.Server |

● presente · ausente ◐ parcial/sustituto n/a no aplica
¹ Alpine crea el usuario vía `USEROPTS` de setup-alpine.
² Delegado al mecanismo propio de la imagen (NM/wicked/networkd/cloud-init).
³ Privilegio vía wheel+su/doas — sin paquete sudo offline.
⁴ AutoLogon + LocalAccounts (no sudo POSIX).
⁵ Autoyast instala el bootloader por defecto sin sección explícita.

**Gaps declarados no subsanables offline:** netbsd (qemu-guest-agent
solo en pkgsrc — requiere red post-boot), slackware (sin paquete
oficial), openwrt/routeros (appliances sin qga en imagen), macOS (sin
agente para darwin).

**Capa "entrar al escritorio"** (ortogonal a la matriz — la aplica el
paso `provision`, no el installer): `identity.autologin = true`
primero materializa la cuenta identidad si no existe (useradd /
busybox adduser / pw / dscl, con home, password del profile,
authorized_keys, grupos de sesión — video/input/audio/render/seat —
y `nopasswdlogin` para los greeters PAM que lo exigen), después
configura el display manager detectado (gdm/gdm3, sddm, lightdm,
lxdm, nodm, greetd, slim, emptty, ly, xenodm en POSIX — rutas bajo el
prefijo ports del OS: `/usr/local/etc`, `/usr/pkg/etc`;
`autoLoginUser` + `/etc/kcpassword` en macOS — warning si FileVault
activo —; Winlogon `AutoAdminLogon` en Windows — que además ya trae
AutoLogon de fábrica en el unattend; warning en Server Core) **y lo
habilita+arranca** bajo el init del guest (enable --now +
graphical.target, rc-update, runsvdir, sysrc, rcctl, svcadm/SMF,
update-rc.d/chkconfig), reiniciándolo si ya corría. Un guest sin DM
no se reporta y se abandona: se instala `lightdm`(+greeter) por el
gestor de paquetes propio (`dm_provided` en el evento) y, si tampoco
hay session files, `icewm` como sesión mínima real (`sess_provided`)
— verificado end-to-end en un Alpine instalado limpio: lightdm+icewm+
xorg+elogind+eudev+polkit instalados, sesión activa y escritorio
visible en screendump, persiste tras reboot. La convergencia de
dependencias instala también lo que el DM necesita para pintar
(xserver, elogind/seatd, eudev/udev con coldplug+settle, dbus,
polkit — el probe exige binario de polkitd/pkcheck: los dirs de
rules los traen paquetes que solo declaran policies — y dos
necesidades descubiertas en Debian real: `acctsvc`, porque el lightdm
de Debian muere con exit 1 cuando `org.freedesktop.Accounts` no está
en el bus, y `dispdrv`, cuando el kernel no puede pintar nada —
linux-image-cloud-amd64 no lleva drivers/gpu/drm; se instala el
kernel completo y se elimina el sabor cloud para que GRUB arranque
en él, con evidencia de reboot pendiente — `reboot:dispdrv` en el
evento). Las pseudo-sesiones
(`lightdm-xsession.desktop`, `Exec=default`) nunca cuentan como
sesión — enmascaraban `noSess` en Debian. Un DM solo cuenta si su
**binario** existe: un `apt-get remove lightdm` deja `/etc/lightdm`
(y rc-links sysv) sin el daemon, y detectar por directorio hacía
pasar por instalado lo que no lo estaba. Sin DM pero con
session files → `getty@tty1` autologin + hook de perfil, **solo como
último recurso**: el primer probe lo suprime para que un DM real
instalable gane siempre; cuando un DM vuelve, el drop-in getty
obsoleto se elimina y el getty se reinicia. Skips
honestos: distros declarativas (NixOS/Guix), xdm/wdm (sin autologin
upstream — aun así se intenta lightdm antes de rendirse), usuario
inexistente e incréable — `provision.skip`, nunca falso éxito;
RouterOS registra el mismo skip. `provision.desktop` emite el
resultado (`dm`, `enabled`, `dm_provided`, `sess_provided`, `deps`,
`deps_missing`, `reboot`); el purpose `desktop` verifica post-boot en
linux/*bsd/illumos (session files reales + DM habilitado **y activo**
/getty override + spice-vdagent + sesión gráfica — el check exige
`Type=x11|wayland` vía loginctl: una sesión SSH no tiene seat ni tipo
gráfico y false-positivó en la primera pasada Debian; el fallback
SysV de rc*.d solo cuenta sin systemd, porque Debian conserva
enlaces S* de paquetes remove-dos-sin-purge). El agente
SPICE se instala **tras**
provisionDesktop (su probe de stack gráfico exige que el DM ya
exista) y habilita el servicio `spice-vdagentd`/`spice-vdagent` según
lo nombre el init; la detección cubre stacks Wayland puros y rutas
BSD — antes solo miraba X11 bajo /usr.

Validado E2E también en FreeBSD 14 (`rc.d`): `pw useradd`/`pw
groupmod` preceden al `adduser` interactivo de base (colgaba el run
al 97% CPU — el `</dev/null` además blinda cualquier adduser no
busybox); `qemu-guest-agent` es el nombre real del rc script de
ports y `service status` acepta "ya corre" como éxito de enable;
los probes `dbus`/`seatd` exigen daemon **corriendo** (lightdm moría
en "Failed to get system bus" con dbus instalado pero parado — ports
no auto-habilita); `fbbind` escribe el fragmento `scfb` con el BusID
de `pciconf` cuando no hay DRM (X moría con "Cannot run in
framebuffer mode"); y `ps -Ao user,comm` sustituye al GNU-only
`ps -eo user=,comm=` (en FreeBSD `-e` muestra el entorno). En RHEL/
Rocky el primer intento de `lightdm`/`icewm` falla sin repo —
`ensureEPEL` instala `epel-release`, refresca metadata y reintenta
(la vía documentada; validado en Rocky 9 con autologin x11 real).
`spice-vdagent` no existe en ports de FreeBSD — el check queda como
warning honesto, nunca falso éxito.

Validado E2E en pacman+systemd (Arch), zypper+systemd (openSUSE TW),
xbps+runit (Void live) y opkg+procd (OpenWrt 24.10), con cuatro gaps
reales corregidos: `xbps-install` corre ahora `-Syu` del propio
gestor antes de cada paquete (en un guest sin repodata, o con xbps
desactualizado, todo install fallaba — Void lo exige literalmente);
openSUSE enlaza `display-manager.service → display-manager-legacy`
y `systemctl enable` rechaza sustituirlo, así que el enable reintenta
con `-f`; el grupo PAM sin contraseña de Arch se llama `autologin`
(no `nopasswdlogin` — se crea y se asigna igual); y el probe de
`dbus` reconoce `dbus-broker-launch` (TW ya no trae `dbus-daemon`).
En OpenWrt el agente se llama `qemu-ga` (paquete y servicio procd) —
su daemon muere en silencio por un script init.d vacío en el feed,
defecto upstream; el enable procd queda verificado (S99qemu-ga).

Validado E2E en Guix (shepherd, `--attach` sobre live image): el path
declarativo emite `provision.desktop dm:declarative` +
`provision.skip` igual que NixOS — `herd enable` es solo runtime y la
config del DM vive en el `config.scm` declarado. El check
`desktop-session-files` se amplió a los perfiles del sistema
(`/run/current-system/{sw,profile}/share/{x,wayland-}sessions`): sin
él, un live GNOME/XFCE real fallaba el gate *required* aunque la
sesión estuviera activa (`desktop-active-session` pasaba a la vez —
falso negativo).

Hallazgos del sondeo de catálogo durante la campaña: `netbsd 10.1` y
`mageia 9` ya no están en el CDN primario (movidos a
archive.netbsd.org / mirrors históricos — `quickget --check` falla con
404 honesto; usar 11.0/10), y `solus` tenía dos bugs: cdn.getsol.us devolvía bodies
vacíos (200/0B) y las releases 4.4/4.5 usan otro naming
(Solus-<ver>-<Ed>.iso vs Solus-<Ed>-Release-<fecha>.iso) —
corregido a downloads.getsol.us + override `iso` por artifact.
Los OS sin provider desatendido resuelven a `visual` por diseño
(hoy 52 casos): sistemas sin userspace POSIX para el contrato SSH del
pipeline (haiku, kolibrios, reactos, redoxos, openindiana, ghostbsd,
furybsd, android/lineageos/remixos, altlinux-server), medios que no
son un rootfs instalable (tails amnesic, tinycore frugal, supergrub2,
t2sde, endless-ostree, daphile-appliance) y los spins atómicos de
Fedora (silverblue/kinoite/…: un rootfs clonado no puede levantar la
cadena rpm-ostree). La instalación es manual y el path automatizable
empieza en `--attach` una vez el sistema existe.

Esta matriz es **ejecutable**: `TestProviderConfigCoverage`
(tools/quickprovision/provider_payloads_test.go) renderiza el payload
de cada provider y exige un token por cada ● — y verifica ausencia en
los gaps declarados para agent/serial, de modo que una mejora futura
rompe la fila y obliga a actualizar matriz y doc. Todo provider nuevo
registrado en `providerCtors` sin fila de cobertura también falla.

## 3. Rúbrica de calidad (QP-GOV-009)

Cada área se puntúa 0-10 con evidencia; la nota del área es la mínima
de sus criterios, no la media.

| Criterio | Peso | Evidencia exigida |
|---|---|---|
| Contrato/interfaz | obligatorio | Implementa `provider` completo; completion kind correcto |
| Tests directos | obligatorio | ≥1 test que ejercita prepare/render/driveInstall del provider |
| Casos +/−/límite | alto | Positivos, negativos (config inválida, artefacto ausente) y errores |
| Artefactos | alto | Payload validado estructuralmente, no solo `Contains` |
| Ejecución real | bloqueante para ≥9.5 | ISO/imagen oficial + checksum + logs + estado final |
| Errores acotados | medio | Timeouts por fase, errores diferenciados de infraestructura |
| Deuda | bloqueante | Cero hallazgos abiertos sin tarea de cierre |
| Reproducibilidad | medio | Mismas entradas → mismo resultado; sin estado residual |
| Documentación | medio | Ficha en este documento + comentarios de dialecto |

## 4. Registro de deuda y defectos (QP-GOV-010)

| # | Hallazgo | Estado | Tarea backlog |
|---|---|---|---|
| D1 | 35 providers, análisis decía 34 | corregido | QP-GOV-001/004 |
| D2 | driveSerialScript: 9 callers, no 8 (flatcar en provider_misc.go) | corregido | QP-GOV-007 |
| D3 | Porcentajes del informe usaban denominador mixto | corregido §2 | QP-GOV-005/006 |
| D4 | harvester/kairos/mageia/parrot/turnkey sin tests directos de render/prepare | corregido — `providers_prepare_test.go` cubre los 7 (prepare+render+driveInstall+fallos) | QP-HAR/…/QP-KAI, QP-PAR/TUR, QP-MAG |
| D5 | combustion: solo render test; sin caso de matriz propio | abierto — gap documentado (imagen MicroOS kvm no dispara firstboot.target en QEMU/KVM) | QP-COM |
| D6 | guix getty "unverified on real ISO" | parcial — el batch real destapó un panic ISO9660 en `extractBootfiles` (corregido: `isoPanicGuard`+`isoChildren`, test `TestISO9660MalformedNoPanic`); getty sigue sin verificar en guest | QP-GUIX + QP-ACC-004 |
| D7 | openEuler inst.ks "unverified" | corregido — `TestProvisionRunE2E/openeuler` PASS real (1050 s) | QP-ACC-004 |
| D8 | Ningún provider ejecutado contra ISO real | en curso — batch prov-e2e real: ~85 providers PASS (ubuntu-server, debian-*, fedora-*, *bsd, proxmox-*, etc.); fallos reales restantes: guix (panic ISO — corregido), nixos, opensuse, void, linuxmint, windows-server, qubes, macos (reintentos en cola) | EPIC 2 + QP-ACC-005 |
| D9 | Fixtures ISO9660 sin Rock Ridge (>8 chars) | corregido — `TestExtractBootfilesRockRidge` construye media real con/sin `-R` vía genisoimage | QP-ISO-002/003 |
| D10 | openwrt/routeros dropConfKeys vacío — verificar intencional | verificado intencional — ambos son imágenes raw de disco (no ISO): `prepare` solo escribe claves de observabilidad de `commonConfEdits` (display/serial/monitor/ports/hostname), nada que re-dispare instalador | QP-NET |
| D11 | Webhook proxmox nunca ejercitado offline | corregido — `TestSeedServerDoneEndpoint`, `TestAwaitWebhookMarker/GuestPoweroff/PromptsAnswersEULA` ejercitan el endpoint `/done` y el marker `.install-done` contra servidor real en loopback | QP-PVE-004..009 |
| D12 | 31/34 dependen de poweroff como única señal | abierto — riesgo documentado; mitigado por serial-regex/webhook donde existe alternativa real | QP-COMP |
| D13 | `desktopConvergeScript` braces desbalanceados — el script entero no parseaba en sh/dash/busybox (nada se ejecutaba: password+grupos+usermod) | corregido — `TestPosixCommandSyntax` verde en los 3 shells | — |
| D14 | casper-clone solo probaba `vmlinuz`/`initrd` exactos — respins con `initrd.lz` u otras variantes morían en prepare (linuxlite real) | corregido — `extractCasperBootfiles` compartido (candidatos + scan de dir) en casperClone y ubiquityPreseed | — |
| D15 | d-i media con nombres no estándar (SNGDEB/FAI) — `debian-preseed` solo probaba `vmlinuz`/`linux`+`initrd.gz` fijos | corregido — fallback `pickDIBootnames` escanea cada dir candidato por basename | — |
| D16 | preseed mirror suite caía a `stable`→trixie para respins Debian — elastix (buster, kernel 4.19) y freepbx17 (bookworm) → "Bad archive mirror" | corregido — pins por OS: elastix→archive/buster, freepbx→bookworm (+test) | — |
| D17 | proxmox post-installation-webhook puede fallar tras instalar (PBS 4.2: "failed to find installed kernel image path" al 94.6%) → `/done` nunca llega y el run espera 90 min | mitigado — expect `poweroff` al shell del instalador cuando el hook falla; el second boot decide si el disco es booteable | — |
| D18 | anaconda-kickstart no heredaba los args dracut del ISO — media live-anaconda (nobara, risios) moría en `dracut-emergency` sin `root=` | corregido — merge de tokens `root=`/`rd.live*`/`rd.neednet*` del APPEND del propio ISO | — |
| D19 | fedoracore (Core 1–6, 2003–2006) es BIOS-only pero arrancaba con firmware efi → "No bootable option", cae a network boot | corregido — `boot="legacy"` en staticTweaks de quickget-vm | — |
| D20 | openmediavault ISO installer es semi-interactivo por diseño (whiptail: location/language/root password) — `debian-preseed` no lo cubre | corregido — FALSO: `debian-preseed` SÍ lo cubre. Verificado E2E real en ambos firmwares: BIOS (pc/SeaBIOS) e EFI (q35/OVMF, la config real de quickemu). Install→poweroff limpio→boot del disco instalado→`omv-test login:`→sshd en :22. Requería `grub-installer/bootdev=/dev/vda` (ya emitido) + disco ≥~10 GB para la receta `atomic` EFI (ESP+boot+root+swap; default quickemu 16G OK — un disco de 8G da "Unable to satisfy all constraints"). El "media couldn't be mounted" de EFI era artefacto de probar con `-machine pc` bajo OVMF — quickemu usa q35 para EFI, donde `index=2` cae en AHCI y funciona | — |
| D21 | mythbuntu 16.04: ubiquity headless cuelga >1 h (reproducido en vivo — ni `auto=true priority=critical` lo destraba) | corregido — reroute a `casper-clone` + verificado E2E real con el ISO: `__CASPER_INSTALL_DONE__`, disco bootea en SeaBIOS hasta login, sshd vivo en :22 | — |
| D22 | windows-server-2016/2019: 2 h sin señal de fin | mitigado — colisión de medios corregida (`unattended.iso` iba a `index=2` igual que el ISO de instalación → ahora `index=3` + clave conf `unattended_iso` explícita + `existingFile` anti-stale); XML autounattend escapado (`&`→`&amp;`); OpenSSH 2016 vía MSI Win32-OpenSSH (sin capability en esa versión); imagen eval server fijada a index 4 sin ProductKey en windowsPE | — |
| D23 | casper-clone/parrot-live: `unsquashfs -d /mnt/dst` sobre mountpoint → squashfs-tools 4.3 aborta dir_scan con "File exists" y crea 0 ficheros → FAIL nokernel | corregido — extracción a leaf `/mnt/dst/.rootfs` + `mv` del árbol (mismo fs, rename) en ambos providers; verificado en guest real Xenial | — |
| D24 | alpine: el hook `auto-provision.start` sobrevive al sistema instalado — setup-disk copia el /etc vivo (y lbu el apkovl) al target, así que el primer boot real re-corre `setup-alpine`; éste falla rápido sin su entorno y el `poweroff` final del script apaga el guest segundos después de subir sshd (verificado KVM: SSH responde → RST + QEMU exit ~4s después, run 20261123-051211) | corregido — el script monta la raíz instalada y borra el hook, `/etc/answers`, el link `runlevels/default/local` y cualquier `*.apkovl*` del media de boot del target; regresión en `TestAlpineAutoStartSelfCleanup`; **E2E verde KVM** run 053148+ (241s, install→reboot→ssh→verify→batería 128✓→seal) | — |
| D25 | providers que instalan vía `kernel=`+sys-install y cuyo mecanismo de instalación se auto-persiste (hooks local.d/answers/apkovl que aterrizan en el target) producen guests que se re-instalan o se apagan solos en el primer boot real | mitigado — D24 fija alpine; el patrón exige scrub-explicit del hook en cada provider con hooks auto-ejecutables | — |
| D26 | live-clone/casper-clone (32+ respins mapeados por layout ISO): el initramfs LIVE clonado espera cdrom/overlay — un regen fallido en silencio dejaba el ramdisk roto y el fallo solo afloraba como timeout de wait-ssh; casper-clone instalaba grub-pc en `/dev/vda` hardcodeado con `|| true` (invisible en guests no-virtio) y `update-initramfs` iba tras `| tail || true` (un initrd truncado pasaba el check de existencia); el rootfs clonado conservaba live-config (re-ejecuta hostname/user-setup en cada boot), presets mkinitcpio/dracut con hooks live y usuarios de sesión live | corregido — live-clone exige regen de initramfs exitoso para familias live-bound (`noinitramfs`, modular exento por diseño) y purga live-config/hooks/presets/rc.local del target; casper-clone borra el initrd previo, exige exit-status + fichero no-vacío (`noinitrd`), instala grub en `$DISK` detectado con fallo explícito (`grubinstall`) y purga paquetes live-*; regresiones en `TestLiveCloneInitramfsGate`/`TestCasperScriptInvariants` | — |
| D27 | rancheros era `visual` por contrato no probado: `ros install` parecía exigir prompt interactivo + pull de `rancher/os` desde Docker Hub | resuelto — provider `rancheros-configurl`: cloud-init url datasource (`rancher.cloud_init.datasources=[url:…]`, arg documentado) sirve `user-data` con `write_files` → `/etc/rc.local` que corre `ros install -f --no-reboot -d /dev/vda -c <config.yaml>` tras `wait-for-docker`, imprime `ROS_RC` a ttyS0 y apaga; `config.yaml` (sin hooks) es lo que `ros install -c` persiste a la state partition — el segundo boot no tiene plumbing de instalador; el guard `[ -b /dev/sr0 ]` impide re-ejecución porque `dropConfKeys` quita `iso=`; `failRegex ROS_RC=[1-9]` evita que un install fallido lea como éxito; par kernel/initrd versionado (`vmlinuz-4.14.138-rancher`/`initrd-v1.5.8`) vía `extractDirPair` (1+1 exacto en `/boot`, prefijos vmlinuz/kernel/bzimage + initrd/initramfs/initrfs — los helpers isolinux no pueden emparejar); **E2E VERDE KVM** run 20261123-090114 — install→`ROS_RC=0`→poweroff→boot SeaBIOS del disco→ssh(rancher)→verify→seal, L9, `health_os_version=v1.5.8`; dos bugs cazados en vivo: (a) `seedPublicFiles` 404 con nombres no-whitelisted → `user-data`/`config.yaml`; (b) `ros install` escribe syslinux/MBR (RancherOS 1.5.x no soporta EFI) → `boot="legacy"` en conf. envChecks: 108✓/13✗/95skip — los fallos son gaps honestos del OS (sin qga, usuario `rancher`, sin lvm) | — |
| D28 | knoppix era `visual`: su layout (kernel `linux`/`linux64` + `minirt.gz` + cloop `KNOPPIX/KNOPPIX`, sin squashfs ni par initrd reconocible) no encajaba en ningún extractor compartido, y el "poor man's install" documentado (`tohd`/`fromhd`/`mkimage`/`image`) exige orquestar partición + imagen persistente + bootloader a mano | resuelto — provider `knoppix-clone`: `extractKnoppixBoot` elige kernel por ranking (linux64>linux>vmlinuz64>vmlinuz — el ISO trae ambos anchos) y minirt por prefijo en `/boot/isolinux`; boot con cheatcode documentado `init=/bin/bash` → PID1 bash en ttyS0 (root shell sin login); el script serial particiona+formatea, copia cloop+boot files a `/KNOPPIX/`, crea `knoppix-data.img` ext2 2G (la capa rw del unionfs que `mountdata` monta desde `/mnt-system/$knoppix_dir/knoppix-data.img` — sin ella QEMU fuerza ro y nada persiste; el cheatcode `image` la activa), siembra host keys ssh + pubkey del run + `/etc/shadow` parcheado + symlinks `rc?.d/S99ssh` (openssh-server ya viene en el cloop) dentro de la imagen, instala syslinux MBR+VBR (la familia de boot del propio ISO — no hay grub-install) y apaga con `__KNOPPIX_DONE__`; segundo boot `fromhd=/dev/vdaN knoppix_dir=KNOPPIX image` + `boot="legacy"` (syslinux no tiene EFI); contrato pineado en `TestKnoppixInstallContract`/`TestKnoppixScriptParses`/`TestKnoppixExtractRealISO` | pendiente E2E KVM — promovido por contrato documentado + probes de ISO/initramfs, verificación real en curso |
| D29 | k3os era `visual`: su ISO es GRUB puro — el kernel vive dentro de `/k3os/system/kernel/current/kernel.squashfs` (GRUB hace loopback y bootea `(loop0)/vmlinuz`) y NO hay vmlinuz plano para `-kernel/-initrd`; además k3os está discontinuado (superseeded por Elemental) | resuelto — provider `k3os-configurl`: `extractK3osBoot` localiza el par `kernel.squashfs`+`initrd` bajo `/k3os/system/kernel/<ver>/` (matching por nombre normalizado — `dirNorm` elimina puntos, así que `kernel.squashfs`→`kernelsquashfs`), los extrae y recupera `vmlinuz` del squashfs con `unsquashfs` del host (verificado: bzImage 5.4.0-88 real); boot con el contrato documentado `k3os.mode=install k3os.install.silent=true k3os.install.power_off=true k3os.install.device=/dev/vda k3os.install.config_url=http://10.0.2.2:<port>/config.yaml k3os.hostname=<h>` (README rancher/k3os + install.sh env mapping); el seed sirve `config.yaml` (nombre whitelisted) con `ssh.authorized_keys` — install.sh lo persiste en `/k3os/system/config.yaml` del target; el ISO queda como cdrom `iso=` (`keep_media=on`) porque install.sh localiza el medio por `blkid -L K3OS`; `power_off` apaga el instalador y el segundo boot es GRUB del disco sin args de install; contrato pineado en `TestK3osConfigContract`/`TestK3osBootArgsContract`/`TestK3osExtractReal`/`TestK3osInfer` | pendiente E2E KVM — promovido por contrato documentado + extracción verificada contra ISO real |

## 5. Política de versiones (QP-GOV-011)

- Los providers no fijan versión de ISO: el catálogo `qespec` elige
  release/edition y el provider recibe el ISO resultante.
- Dialectos con marcadores de incertidumbre se declaran en el caso de
  matriz (`notes:` en `e2e_provision_test.go`) — hoy: guix getty,
  openEuler inst.ks.
- Cambios de prompts/dialectos del instalador requieren: actualizar el
  driver + corpus de logs + nota en changelog (QP-DOC-010).
- Los tests no descargan ISOs: los fixtures son sintéticos u
  opt-in (`genisoimage` gate) para no acoplar la suite a WAN.

## 6. Informe de calidad reproducible (QP-GOV-012)

`go test ./tools/quickprovision -run 'TestProviderInventory' -v`
imprime el inventario completo (TestProviderInventoryDump). Los
conteos de providers/drivers/completion están pineados en tests —
dos ejecuciones sobre el mismo commit producen el mismo resultado.

### Auditoría de cobertura catálogo↔matriz

`QESPEC_PROVISION_COVERAGE=1 go test ./tools/qespec -run
TestProvisionCatalogCoverage` mapea cada celda os×release×edition
del catálogo contra `provisionMatrix`: `exact` = caso dedicado
release+edition, `latest` = cobertura a nivel familia vía caso
"latest", `none` = sin caso — estos últimos se sondean con
`quickprovision plan` para registrar el provider que resolverían
(visual/manual incluidos: la ausencia de automatización también es
evidencia). Emite `coverage-report.json` + `.md` en
`$QESPEC_PROVISION_DIR/coverage/` (offline, ~1400 planes).

El reporte incluye **`nextBatch`**: las celdas `none` agrupadas por
provider resuelto en una cola priorizada — `plan-error` (planes
rotos = bugs, no deuda), `incremental` (provider ya ejercitado por la
matriz, hermano barato), `new-provider` (primer caso, riesgo de
madurez) y `manual` (bucket visual, techo honesto = download+launch).
Cada fila propone el os×release×edition representante y estima
descarga y runtime; el `.md` las lista como tabla "Recommended
next batch".

Estado de la matriz ideal (2834 casos): **2785 celdas
os×release×edición×arch-efectivo del catálogo completo, una por
caso** — los 173 casos base cubren 124 celdas concretas (sus
releases pineadas) y `gen-matrix-cases.py` emite las 2661
restantes, cada una probada con `quickprovision plan` a su propia
release y arch. Las 600 celdas `visual` tienen caso propio: cada
una ejerce descarga + prepare + launch + boot-probe (evidencia de
arranque real), pero NO instalación unattended, SSH, verify ni
seal — ese sigue siendo su techo honesto.

La afirmación "toda VM arranca sin configurar nada" queda
sustentada en dos tests offline: `TestProvisionMatrixVariants`
demuestra que cada caso es una variante `available` del catálogo
(la celda se descarga vía `quickget` sin intervención), y
`pipelineShapeViolation` en `TestProvisionPlanMatrix` exige un
paso `launch`/`launch-install` en cada pipeline — toda celda
produce una VM que arranca. Las entradas sin `releases`
declaradas (artixlinux, pureos, slitaz — scrape-only) se sondean
a su pin `latest` porque su matriz de variantes se resuelve en
vivo.

### Boot-probe de runs launch-ended

Los providers que terminan en `launch` (visual interactivo,
appliance-image auto-completado) ya no certifican solo "el spawn
volvió": tras la ventana de asentamiento el runner ejecuta
`bootProbe` (`runner_vm.go`) que:

- espera `QP_BOOT_PROBE_SEC` segundos (default 60; `0` = snapshot
  inmediato) sondeando cada 5 s — un qemu que muere pronto falla
  rápido en vez de quemar toda la ventana;
- verifica `pidAlive` del pidfile, hace handshake QMP mínimo
  (`query-status` → running/paused/shutdown) sobre el socket QMP y
  registra bytes+tail de `serial.log`;
- escribe `boot-evidence.json` en el directorio de artefactos del
  run (`waitedSec`, `qemuPid`, `qemuAlive`, `qmpStatus`,
  `serialBytes`, `serialTail`);
- **falla el run** si qemu ya no está vivo — media que no bootea
  no es un pase. `serialBytes=0` NO es fallo: los boots gráficos
  raramente emiten serie.

`QP_BOOT_PROBE=0` desactiva el probe por completo (los tests
herméticos de pipeline lo usan: su pidfile stub lleva un pid
reaped y no hay VM real que observar). La evidencia es
launch+boot, nunca instalación: un caso visual PASS significa
"ISO descargada, conf generada, qemu arrancó y siguió vivo" — la
instalación sigue siendo manual por diseño.

### Evidencia de framebuffer ("arrancada en el escritorio")

Además del probe de proceso, el runner vuelca el **framebuffer del
guest** por QMP `screendump` y analiza el PPM (`runner_screen.go`):

- **En `bootProbe`** (casos launch-ended): `boot-evidence.json` lleva
  `screen.drawn` + métricas — un instalador/escritorio que pinta en
  pantalla es prueba más fuerte que un pid vivo.
- **En el último paso con guest vivo** de CADA pipeline
  (`guestUpAfterStep` + `anyLaterGuestUp`): `final-evidence.json` +
  `screen-*.ppm` — la prueba de "la máquina se quedó arrancada en su
  UI" para TODAS las formas de run: carriles `verify`, `verify-post`,
  `provision`, `await-install`, `launch-installed`, `attach`… El
  guest instalado llegó hasta dibujar su escritorio, greeter o
  consola de login (lo que sea honestamente visible se registra;
  `drawn=false` en pantalla negra/muerta no infla el resultado).

El análisis es conservador: `drawn` = el color dominante cubre <99.5%
del frame (un cursor, banner u widget rompe la uniformidad; una
consola muerta no). `run-summary.json` refleja `bootScreenDrawn` y
`finalScreenDrawn` para que la campaña distinga "instalado + SSH"
de "instalado + UI visible" sin abrir PPMs.

### Checks de entorno por familia ("todo el entorno funciona")

`runner_envchecks.go` implementa el equivalente del `basic_test` /
`network` de openQA adaptado a cada familia del catálogo: una
batería de sondeos POSIX/Windows ejecutada en el último momento con
guest vivo, por el mejor canal disponible (SSH > QGA `guest-exec` >
`channel:"none"` honesto). Cada check devuelve rc: `0` pasa, `1`
falla, `77` *skipped* (herramienta ausente — n/a honesto, nunca un
cero fabricado):

- **Universales** (todo guest POSIX): ruta por defecto, DNS real,
  HTTPS saliente, reloj sincronizado, entropía/hwrng, swap, errores
  de fs en dmesg, OOM-kills, restos de crash, drivers virtio
  *bound* (presente ≠ cargado), agente corriendo, sshd enabled.
- **Servicios** (init-aware): `systemctl --failed`/`is-system-running`,
  `rc-status --crashed`, `sv status` runit, s6, dinit, sysvinit,
  `service -e` BSD, `rcctl ls failed`, **`svcs -xv` vacío** (SMF) y
  `launchctl`.
- **Familia de paquetes** (tabla `osFamily`, ~390 OSes → 33
  familias): coherencia de la base de paquetes (`apt-get check` +
  `dpkg --audit`, `dnf check`, `zypper verify`, `xbps-pkgdb -a`,
  `nix-store --verify`, `eopkg`, `urpmi`, `pkg -q` BSD, `pkg_add`,
  IPS, `svcs`, tazpkg, tce, petget, snap, ostree, moss, pisi, luet,
  pkgtools…) + repos configurados.
- **Update real del gestor** (`pm-refresh`/`pm-updates`, ~25
  familias): no basta coherencia de db — se ejercita la vía de
  actualización de verdad: `apt-get update`+`-s upgrade`,
  `dnf makecache`+`check-update` (rc≤100 = repos OK),
  `zypper ref`+`lu`, `pacman -Sy`+`-Sup`, `apk update`, `xbps -S`+`-n`,
  `eopkg ur`, `emerge --sync`, `nix-channel --update`, `slackpkg update`,
  `opkg update`, `pkg update`+`upgrade -n` BSD, `syspatch -c`,
  `pkgin update`, `pkg refresh` IPS, `tazpkg recharge`,
  `rpm-ostree upgrade --check`, `snap refresh --list`, `pkgman refresh`,
  `softwareupdate -l` (macOS)… Van al final del script: si el deadline
  cae a mitad, los checks baratos ya emitieron sus marcadores.

La misma tabla `osFamily` alimenta a los providers: el post-script
chroot de `live-clone` ya no hace *shotgun probing* — `pmTryScript`
ordena sus bucles `for try` de sshd/qemu-ga/grub poniendo primero el
pm real de la familia (un guest debian intenta apt antes que las
otras 16 alternativas; void, xbps). El fallback completo se
conserva — la familia es prior, nunca puerta.
- **Escritorio** (cuando la edición lo espera — `desktopExpected`
  por tokens DE vs server/minimal/cloud): display-manager activo,
  sesión en `loginctl`/`who`, proceso de DE vivo, `/dev/dri`,
  `graphical.target`, audio, spice-vdagent, conf de autologin y
  `display-out` — salida realmente conectada vía xrandr/DRM-status.
- **LISA/Canonical-derived** (test-spec de Microsoft LISA + guía de
  certificación de servidor de Canonical, mapeados a POSIX): ciclo
  real de `cpu-hotplug` en sysfs, `time-source` (NTP bound),
  `sb-state` (mokutil), `disk-discard` (TRIM anunciado), `disk-nvme`,
  `mem-balloon` (virtio_balloon), `net-arp`/`net-inetdiag`/
  `net-congestion`/`net-stats`/`net-speed` (estadísticas RX>0 y
  ethtool), `crypto-ssl` (openssl rand real), `fips-flag`,
  `drm-driver` (driver vinculado, no solo nodo), `kmods`, `dbus`
  (ListNames real), `share-fs` (9p/virtiofs/vboxsf/vmhgfs/smb3),
  `watchdog`, `console-serial`, `floppy`, `cloud-init status: done`,
  `fstab-uuid` (montajes por UUID/PARTUUID), `selinux-mode`,
  `hist-clean` (historiales de shell vacíos en plantilla),
  `power-freeze` (rtcwake — suspend/resume real *dentro* del guest),
  `machine-id`, `boot-entries`, `cdrom`, `ssh-hostkeys`, `cron`,
  `kdump`, `logs-journal` (journald escribe), `net-dns6` (AAAA).
- **RHEL-cert / LISA-extended** (suspend, cpuscaling, Docker,
  Nested, Msr, Zram, Mdatp, MetricsExtension): `power-s3` (`rtcwake
  -m mem` — S3 real, más profundo que freeze), `cpu-freq` (cpufreq
  sysfs + governor), `container-rt` (docker/podman/nerdctl info —
  §7 contenedores), `nested-virt` (vmx/svm en cpuinfo), `zram`,
  `msr`, `edr-agent` (antimalware vivo cuando existe), `mon-agent`
  (observabilidad viva — node_exporter/telegraf/beats…), `time-ptp`
  (ptp4l cuando se usa PTP), `rtc` (hwclock legible), `net-cfg`
  (config de red persistida), `sudoers-cfg` (sudoers legible con
  reglas), `win-hibernate` (powercfg /a), `win-audio`, `mac-audio`.
- **openQA console / kernel-interface** (módulos mount/proc/auth
  de os-autoinst): `pseudo-fs` (/proc montado), `root-rw` (root rw
  — ro = boot degradado), `dev-nodes` (null/zero/urandom char),
  `shm` (/dev/shm escribible — DBs/browsers lo requieren),
  `cgroups` (cgroup2 — prerrequisito de systemd-slices y
  contenedores), `sysctl-ok`, `ulimits`, `ca-certs` (bundle CA —
  raíz de confianza TLS), `pam`/`nss`/`polkit` (pila de auth
  completa), `getty` (vía de login serie — binario presente pero
  sin proceso es defecto real), `lvm`/`raid` (volúmenes/arrays
  cuando existen).
- **Canonical virtual-machine-full** (plan de certificación de VM,
  blockers): `kernel-taint` (tainted & oops|warn|badpage == 0),
  `cpu-topo` (sockets/cores/threads), `cpu-cstate`, `disk-hdparm`
  (identify read-only), `container-rt`+lxc/incus (verify_lxd),
  `debsums -c` dentro de `pkg-apt` (integridad de ficheros
  instalados).
- **QEMU/virtio + kernel-health**: `fw-cfg` (fingerprint QEMU real),
  `qga-channel` (puerto virtio-serial del agente — transporte,
  distinto del daemon), `virtio-input`, `vsock`, `ivshmem`,
  `zombies` (procesos defunct), `lockups` (soft/hard/RCU stall),
  `clocksource` (unstable = find), `mitigations` (vulnerabilities
  reportadas), `seccomp`, `ptrace-scope`, `thp`.
- **Canonical server-functional** (plan `server-functional-*.pxu`,
  blockers) + espacio de fs/DMI genérico: `dmi` (tabla SMBIOS con
  producto real — `dmitest_server`), `cpu-es` (no engineering-sample),
  `disk-smart` (SMART donde aplica → 77 en virtio), `fstrim` (exec
  real cuando hay discard-capable), `net-v6ll` (link-local inet6),
  `net-selfname` (el propio hostname resuelve — sudo/cron/mail lo
  necesitan), `fs-free`/`fs-inodes`/`boot-space` (≥5% de holgura en
  root, inodos y /boot — una imagen al 98% es una avería latente),
  `tmp-w` (/tmp escribible), `efi-vars` (nvram UEFI accesible —
  BIOS → 77), `acpi` (tablas presentes), `initrd` (initramfs/initrd
  cuando el modelo lo usa), `core-pattern` (los volcados tienen
  destino), `zfs-pools` (pools importados cuando ZFS existe).
- **Superficie de sistema base** (lo que toda suite asume y
  ninguna lista): `ld-missing` (`ldd` sin "not found" en binarios
  núcleo), `ldconfig` (cache ld.so regenera), `iconv` (conversión
  real — locales *generados*), `terminfo` (db para serie/tmux),
  `path-ok` (PATH alcanza /usr/bin), `ipc` (SysV shm/sem/msg),
  `namespaces` (prerrequisito real de container-rt), `udev`
  (device-manager vivo — sin él no hay hotplug ni naming),
  `logrotate` (config parsea — logs que no rotan llenan el disco),
  `auditd` (auditctl habla con el kernel), `io-sched` (scheduler
  registrado en el disco de boot), `pci-enum` (bus PCI poblado —
  todo virtio cuelga de él), `thermal` (zonas ACPI), `fs-native`
  (btrfs/xfs/zfs tools responden sobre su propia fs), `dkms`
  (módulos compilados para el kernel corriente), `iommu`,
  `input-dev` (event* — la otra mitad de virtio-input).
- **Paravirtualización y estado de boot** (capa implícita que
  toda suite asume): `disk-vio`/`net-vio` (disco de boot y NIC
  en bus virtio/nvme — un fallback e1000/ata_piix es degradación
  silenciosa), `systemd-running` (is-system-running —
  'starting'/'maintenance' = boot inacabado), `hosts-local`
  (localhost resuelve — sin él sudo/X11/cron-mail se rompen),
  `nss-resolve` (getent resuelve root por la cadena real — un
  nsswitch.conf existente no basta), `cmdline-root` (root= en
  cmdline — boot reproducible), `irq` (entrega de interrupciones
  fluyendo), `load-sane` (<50 — provisioning no dejó un
  fork-bomb), `inotify` (file-watchers vivos), `geom` (gpart —
  BSD), `pseudo-fs`+devpts (pty allocation — SSH lo necesita).
- **Sedimento de seguridad/auditoría**: `lockdown`/`ima`
  (superficie de integridad del kernel), `tpm2-cap` (query TPM2
  real por protocolo — swtpm end-to-end), `apparmor` (perfiles
  cargados), `sssd` (dominios resueltos cuando unido), `wtmp`
  (rastro forense de logins), `pm-history` (transacciones de
  paquetes audibles), `env-basic` (HOME/USER/umask sanos),
  `moddep` (modules.dep consistente), `mem-avail`, `procs`;
  `win-lsa` (lsass vivo), `win-restore` (System Restore),
  `win-wer` (WER), `mac-boot` (volumen blessed — el firmware
  lo arrancará).
- **Capas opt-in** (`envchecks_purpose.go`): los `provision.purposes`
  declarados añaden `svc-<purpose>` — todo servicio candidato que
  resuelve a una unidad instalada debe estar activo (los nombres
  alternativos tipo `php8.2/8.3/8.4-fpm` cuentan el instalado;
  ninguno presente → 77 honesto, la verdad de instalación es de la
  fase verify) — **más probes funcionales por rol** (`purposeProbes`,
  ~30 roles cubiertos): `web-server-port`+`-http` (ss :80 + curl
  responde HTTP/), `db-server-port`+`-ready` (pg_isready),
  `db-mysql-port`+`-ping` (mysqladmin), `cache-redis-port`+`-ping`
  (redis-cli PONG), `db-nosql-port`+`-ping` (mongosh ping),
  `observability-metrics` (curl :9100/metrics con `node_`),
  `file-server-port`+`-proto` (smbclient -L), `dns-filter-answer`
  (dig/nslookup real contra 127.0.0.1), `k3s-node-api`
  (:6443/healthz), `mail-server-smtp`+`-imap`+`-postfix`,
  `object-storage-health` (minio /health/live), `mq-ctl`
  (rabbitmqctl status), `cms-http` (contenido wp-*),
  `print-server-http` (CUPS :631), `iot-home-sub` (mosquitto_sub
  real a $SYS), `directory-ping` (ldapsearch namingContexts),
  roles dockerizados (media/cloud-files/photos/paas/…) →
  `-docker-ps` (contenedores realmente arriba, no solo compose
  desplegado), `backup-server-tool`, `mumble`/`crafty`/`xrdp`-port.
  `provision.benchmark = true` añade la batería de
  rendimiento `bench-cpu`/`bench-mem` (stress-ng bogo-ops/s,
  floor 20), `bench-disk` (fio randrw 4k, floor 100 IOPS) y
  `bench-net` (iperf3 loopback, floor 200 Mbit) — **juzgan**: los
  floors cazan degradación patológica (disco en ATA emulado,
  virtio-net roto, TCG disfrazado de KVM), no son SLA de
  rendimiento; rc 77 si la herramienta falta y la métrica viaja
  en `out` para el scorecard.
- **Transacción real de paquetes** (`pm-install`, 15 familias —
  `verify_package_install_remove` de LISA): install+remove real de
  `ed` (editor POSIX, presente en todo repo base) — `apt`, `aptrpm`,
  `dnf`/`yum`/`tdnf`, `zypper`, `pacman`, `apk`, `xbps`, `emerge`,
  `urpmi`, `opkg`, `slack` (slackpkg), `bsdpkg`, `openbsd`, `ips` y
  `pisi` con guard de disponibilidad (`pkg list -a`/`pisi search` →
  77 honesto si el repo no lo ofrece).
- **Identidad por perfil**: `hostname`, `locale`, `timezone`
  (cuando `identity.hostname`/`locale.lang`/`locale.timezone` están
  declarados), `home-dir`, `user-shell` y `sudo-auth` — su+sudo con
  la contraseña real del perfil, no solo pertenencia a grupo.
- **Windows** vía `guest-exec` cmd.exe: drivers virtio en
  `driverquery`, cero "problem devices" en `pnputil`, servicio
  QEMU-GA, IPv4 + gateway + DNS, `fsutil`, eventos críticos
  `wevtutil`, sesión `query session`, usuario y `AutoAdminLogon`,
  `win-rdp` (TermService), `win-pending-reboot`, `win-secureboot`
  (Confirm-SecureBootUEFI), `win-optical`, `win-arp`, `win-whea`
  (WHEA-Logger = fallos de hardware virtual), `win-defsig`
  (firmas de Defender ≤30d — el servicio corre *y* se actualiza).
- **macOS** vía `guest-exec` sh: `sw_vers`, red, `launchctl`, disco,
  `mac-sip` (csrutil) y `mac-gatekeeper` (spctl assessments).

Los resultados caen en `guest-evidence.json → envChecks`
(`channel`, `family`, contadores pass/fail/skip, `failures`,
detalle por check) y `run-summary.json` expone el resumen para el
scorecard. La cobertura OS↔familia está testeada en CI
(`TestEnvCheckFamilyCoversMatrix`): todo OS de la matriz tiene
familia asignada — "none" es una decisión explícita (boot tools,
kernels exóticos, appliances sin shell), no una omisión.

**Paridad de nivel** (`TestEnvPlanParity` + `TestEnvNetBatteryAllFamilies`,
contratos en CI): dos OS de la misma familia y forma (desktop/server)
planean el *mismo* conjunto de check-ids — ninguna OS se valida más
hondo que su hermana por accidente de tabla. La batería `net-*`
(link, IP, ruta, DNS, resolv.conf, gateway, gestor, HTTPS) es
obligatoria en toda familia POSIX; Windows y macOS reciben sus
equivalentes nativos (`win-route`, `win-fs-dirty`, `win-services`,
`win-swap`, `win-time`, `mac-failed`…). Familias sin gestor emiten
`pkg-none` con rc 77 — el slot de veredicto existe para todas.

**Canales de ejecución** (orden: `ssh` > `guest-exec` > `serial` >
`none`): SSH ejecuta la batería en **chunks por bytes** (≤6 KiB por
sesión) — los sshd antiguos (dropbear en cirros/openwrt) cierran la
conexión ante exec-requests de ~34 KB, y un deadline único no puede
tarifar 200+ sondeos en busybox. Si un chunk muere a nivel de
transporte se conservan los resultados parciales y el error queda en
`channelFailures`; cuando no se obtuvo nada se **cae al siguiente
canal** en vez de abandonar la batería (`ssh-failed` → `serial` si
hay consola). El canal que sí produjo resultados queda en
`channel`, y los intentos fallidos en `channelFailures`. Cuando ni
SSH ni QEMU Guest Agent producen datos, el runner usa la
**consola serie** como canal — es el mecanismo openQA. `serialEnvExec`
escribe por el `serialTap` sobre la conexión que ya alimenta
`serial.log`: login con las credenciales del perfil (fallback `root`),
centinela de shell spliceado (`echo '@@SER_'42` — el eco del tty nunca
produce el token esperado), y cada check como `sh -c '…'` cuyos
marcadores `@@PROBE:…:RC=$rc` / `@@DONE:…:$((40+2))` se computan
*dentro* del guest — el eco del comando tecleado contiene `$rc`/`$((…))`
literales, jamás los dígitos que los patrones exigen, así que ni el
eco ni un wrap a 80 cols pueden fabricar un veredicto. Tras la
batería se lee el mismo bundle `key=value` de identidad+salud
(`health_*`, `osObserved`/`osMatch`) que por SSH — la profundidad de
evidencia no depende del canal. `none` queda solo para lo
estructuralmente inalcanzable: guests sin canal alguno (Windows/macOS
sin QGA — su `-serial none` no da shell — o POSIX sin getty ni
credenciales válidas), registrado honesto, no fabricado.

**Familia `routeros`** (mikrotik-chr): RouterOS no tiene shell POSIX
pero sí su propia CLI sobre SSH — `routerosChecks` expresa la misma
evidencia en comandos nativos: cada check es una línea RouterOS que
calcula su veredicto dentro del guest (`:if`/`:do`+`on-error`) y
emite el marcador `@@PROBE:<id>:RC=<rc>` vía `:put`. Una sesión SSH
por check (`routerosBattery`), misma tabla de rcs (0/1/77), mismas
reglas de integridad. Incluye veredictos reales que el canal POSIX
no podía medir: `net-dns` (`:resolve`), `net-https` (`/tool/fetch
mode=https`), `disk-write` (`/system/backup/save` real + borrado),
`pm-refresh` (`/system/package/update/check-for-updates`),
`cpu-count`/`mem-total`/`fs-free` desde `/system/resource`, y
`pm-install`/`fw-efi` declarados 77 — RouterOS no tiene instalación
remota de paquetes (.npk exige upload+reboot) ni expone firmware.
`provisionRouterOS` además repara el entorno de verdad: fija
`/ip/dns/set servers=` al upstream real del host con
`use-peer-dns=no` (un renew DHCP no lo deshace) y habilita el
cliente SNTP. `envNA` sigue existiendo para casos donde ningún
canal de comandos puede existir — una batería parcial sigue siendo
sospechosa.

**Remediación de guest** (POSIX): `ensureGuestDNS` detecta un
resolver roto (p.ej. hosts con stub systemd-resolved `127.0.0.53`
inalcanzable vía slirp `10.0.2.3`) y escribe el upstream real del
host en `resolv.conf` + persistencia (`resolved.conf.d/qp-dns.conf`,
`dhclient.conf` `supersede`), más líneas `localhost`/`<hostname>`
en `/etc/hosts`. `normalizeGuestFiles` reescribe `/etc/fstab` a
UUIDs estables, borra restos de configuración (`*.ucf-dist`,
`*.rpmnew`/`*.rpmsave`) y espera acotada a la primera sincronización
NTP — los checks `fstab-uuid`/`cfg-leftover`/`clock-sync` miden un
sistema ya corregido, no tolerado.

**Cobertura contra la matriz de certificación** (`TestEnvMatrixCoverage`,
contrato en CI): cada sección genérica §1–§19 mapea a checks
concretos exigidos por plataforma — §3 cpu/mem/disco/usb/tpm
(`cpu-count`/`cpu-arch`/`mem-total` comparan contra `machine.*`,
`disk-write` ejecuta el dd+fsync de la matriz), §2 firmware
(`fw-efi`/`fw-secure` hard-checks cuando `machine.boot` lo declara),
§6 red/hora, §4+§5 servicios/agentes, §7 admin (`svc-listening`),
§8 paquetes/updates, §10 seguridad (`fw-active`, `mac-active`,
`win-defender`, `win-wu`), §11 logs sin errores, §12 ciclo de vida
(`suspendResume` QMP stop→cont + re-ping del agente y skew del reloj
post-resume; persistencia vía `certifyChecks` post-reboot). Un plan
que pierda el último check de una sección rompe el build.

La matriz se divide en `provisionMatrixBase` (casos
hand-tuned en `e2e_provision_test.go`) + `provisionMatrixExtra`
(generada en `e2e_provision_matrix_extra_test.go`: 2064 casos de
providers automatizables + 597 casos visual de evidencia
launch/boot — regenerable desde catálogo+base, no editar a mano;
el generador idempotente vive en `prov-e2e/gen-matrix-cases.py`
(sibling del repo, junto a scorecard.py — requiere
`bin/quickprovision` recién compilado).

**Profundidad certify**: 7 casos representativos (uno por familia
de provider: anaconda, debian-preseed, ubiquity, turnkey-live,
nixos-serial, freebsd-shell, solus-clone) declaran `postReboot` —
el perfil emite un check `phase="post-reboot"` de hostname y el
runner ejecuta el triple `guest-reboot → await-reboot → verify-post`
antes de sellar, probando persistencia real tras reinicio sin
multiplicar el coste KVM (un boot extra por caso, no una segunda
matriz).
El batch real corre aparte vía `prov-e2e/run-batch.sh` +
`scorecard.py` (PASS/FAIL/fail-class por caso sobre KVM).

## 7. Niveles de validación L0–L10 y estados terminales

La taxonomía compartida vive en `tools/qelib/provstatus.go` y es el
vocabulario único de tests, runner y scorecards. Los niveles se
**derivan** de la evidencia producida, nunca se declaran a mano:

| Nivel | Significado | Evidencia que lo otorga |
|-------|-------------|-------------------------|
| L0 | Declarada | celda existe en catálogo |
| L1 | Resuelta | `resolve` completado (variant + URL) |
| L2 | Adquirida | `acquire-image` completado |
| L3 | Planificable | `prepare` completado (conf + payloads) |
| L4 | Lanzable | `launch*` completado (qemu vivo) |
| L5 | Live/instalador | medio arrancado y alcanzable |
| L6 | Instalación iniciada | installer corriendo |
| L7 | Instalación completada | `await-install` completado |
| L8 | Reboot limpio | `launch-installed`/`await-reboot` OK |
| L9 | Guest operativo | `wait-ssh`/`verify`/`seal` OK |
| L10 | Reproducible | manifiesto inmutable re-ejecutado |

Los casos visual/interactivos tienen techo honesto en L5 — no
cuentan como instalación unattended. `e2e_provision_levels_test.go`
fija el contrato nivel↔flags por caso y por provider.

### Estados terminales (cerrados, nunca ambiguos)

`TerminalStatus` en `qelib/provstatus.go`: `PASS`,
`FAIL_{PRODUCT,PROVIDER,CATALOG,DOWNLOAD,INTEGRITY,GUEST,HOST,INFRA,UPSTREAM}`,
`BLOCKED_STRUCTURAL`, `SKIPPED_POLICY`, `CANCELLED`, `EXPIRED`,
`QUARANTINED`. `RUNNING`/`RETRYING`/`QUEUED` existen como estados
*en curso* pero nunca son resultado terminal — una campaña cerrada no
puede dejar ninguno sin reclasificar (`failStatus` en
`runner_summary.go` mapea fase+código de fallo al estado terminal
correcto).

## 8. run-summary.json — registro terminal por run

Cada run escribe `run-summary.json` en su directorio de artefactos,
tanto en éxito como en fallo (`runner_summary.go`). El esquema
`run-summary/v1` incluye: identidad (runId, vm, os, provider),
resolución (requested vs resolved release/edition/arch),
clasificación (`status`, `failureClass`, `failedStep`, `lastError`),
nivel alcanzado (`level`/`levelRank` derivado de pasos completados),
identidad de código/config (`profileHash`, `origin`, `catalogSHA256`),
host, timestamps y duración. Es la unidad de agregación de
campañas — el scorecard lo consume directamente en vez de parsear
logs.

## 9. Contratos CI de la matriz

- **`TestCatalogMatrixBijection`** (`e2e_provision_bijection_test.go`):
  cada celda efectiva del catálogo ↔ exactamente un caso. 0 missing,
  0 phantom, 0 duplicados, 0 pines `unavailable`. Emite
  `catalog-matrix-bijection.json` con `QESPEC_ARTIFACT_DIR`.
- **`TestProvisionMatrixVariants`**: cada caso es una variante
  `available` — respeta `release_editions`/`release_arches`/
  `edition_arches` y excepciones registradas.
- **`TestProvisionFamilyTotals`**: el conteo por provider se verifica
  contra `testdata/provision-family-totals.json`, regenerado por
  `prov-e2e/gen-matrix-cases.py`.
- **`TestProviderFichas*`** (`e2e_provision_fichas_test.go`):
  `provider-inventory.json` (44 providers, generado por
  `prov-e2e/gen-provider-fichas.py`) — cada provider con casos tiene
  ficha consistente, vocabularios cerrados (lane/kind/access), y los
  únicos sin carril son `combustion` y `attach` (excepciones
  estructurales registradas).
- **`TestLiveCloneLayoutTable`**
  (`e2e_provision_liveclone_test.go`): los 510 casos `live-clone`
  llevan familia de layout esperada del conjunto cerrado
  `archiso|debianlive|casper|modular|generic` — el mismo que
  `liveBootCands` en `provider_serial_liveclone.go`; el test parsea
  el vocabulario del código fuente para que no pueda derivar.
- **Registro de excepciones**
  (`testdata/provision-exceptions.json` + schema test): toda celda
  sin caso o caso sin celda requiere entrada con `kind`, `reason`,
  `owner`, `review` y condición de cierre — las excepciones no
  inflan la cobertura.

## 10. Campañas: cola, shards y canarios

`prov-e2e/gen-queue.py` clasifica los ~2832 casos en shards por
coste (`special`=restringidos/macOS, `tcg`=sin KVM/arm64,
`heavy`=disco≥25G, `install`=instaladores KVM, `quick`=imágenes) y
ordena `queue-prioritized.txt` por **riskScore** — novedad del
provider, fallo histórico (RUNNING/RETRY previo pesa ×4), arquitectura
no-amd64, volatilidad de scrape, alias `latest`, estado archived.
`prov-e2e/gen-canary.py` selecciona la **ola-1 estructural**
(`shards/canary-wave1.txt`): 60 casos de máxima información — uno por
provider, por familia de layout live-clone, por arquitectura,
representantes visual/appliance, y fracasos históricos que deben
reprobarse. Olas posteriores consumen los shards restantes por orden
de la cola priorizada.
| D27 | runner podía quedar vivo sin QEMU: run 20261123-042448 (alpine) — QEMU murió 04:26:39 durante await-reboot→wait-ssh y el proceso quickprovision siguió >1 h sin emitir un solo evento. Todos los waits auditados tienen deadline propio (waitSSH=ssh_timeout, serialMatch, qgaExec, waitSSHDown, sshDialAuth=5s), así que el bloqueo exacto queda sin localizar — el stack capturado mostraba el TEST esperando en exec.Cmd.Wait, no el punto interno | mitigado — `context.WithTimeout` global = install_timeout + ssh_timeout + 90 min en runner.go (acota cualquier paso enredado); abierto: capturar goroutine-dump del hijo la próxima vez (el dump del test solo muestra dónde espera el padre) | QP-RUN |
