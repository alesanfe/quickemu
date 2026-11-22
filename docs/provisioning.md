# Quickprovision — arquitectura, inventario y calidad

Estado: canónico. Este documento es la fuente de verdad del subsistema
de provisioning; `tools/quickprovision/provider_inventory_test.go`
verifica que el inventario coincide con el código en cada ejecución.
Las guías operativas por marco, la checklist de autoría de providers y
el troubleshooting están en
[quickprovision-operators.md](quickprovision-operators.md).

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

## 2. Inventario canónico (43 providers)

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

- **44 providers** en `providerCtors` (el análisis decía 34 — el mapa
  siempre tuvo 35; `TestProviderInventoryCount` lo pinea, y
  macos-recovery lo subió a 36; macos-golden a 37; turnkey-clone a 38;
  appliance-image a 39; casper-clone a 40; attach a 41; photon-kickstart
  a 42; solus-clone a 43; live-clone a 44).
- **25 serialDriver** (driveInstall propio o delegado — incluye
  macos-recovery, que conduce recoveryOS por el monitor HMP en vez
  de por puerto serie).
- **11** comparten `driveSerialScript` — flatcar-ignition vive en
  `provider_misc.go` y el censo original de "ocho" lo omitió;
  solus-clone fue el décimo (init=/bin/sh + clonado del squashfs
  dmsquash-live, mismo patrón que artix/turnkey); live-clone es el
  undécimo y generaliza el clonado a cualquier live rootfs
  (debian-live, dracut, archiso merged, modular slax/antiX).
- **2912 casos** de matriz `qespec` sobre 42 de los 44 providers
  registrados — una por celda `os×release×edición×arch` del
  catálogo COMPLETO (2863 celdas: 2491 amd64 + 372 arm64 de las 38
  entradas multi-arch; experimental/archived/discontinued
  incluidas porque sus URLs siguen resolviendo — `quickget
  --check` lo confirma; 124 cubiertas por los 173 casos base a
  mano más 2739 generadas por `gen-matrix-cases.py`, que prueba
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
release y arch. Las 731 celdas `visual` tienen caso propio: cada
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

La matriz se divide en `provisionMatrixBase` (casos
hand-tuned en `e2e_provision_test.go`) + `provisionMatrixExtra`
(generada en `e2e_provision_matrix_extra_test.go`: 231 casos de
providers automatizables + 378 casos visual de evidencia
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
