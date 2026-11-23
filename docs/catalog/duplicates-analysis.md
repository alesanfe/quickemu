# Catalog duplicate/family analysis

Inventario de las 396 entradas de `catalog/data/catalog.json` buscando
OS repetidos que deberían ser releases/editions de una sola entrada.
Método: comparación estática de `os`, `releases`, `editions`, `url`,
`image_type`, `status` + revisión de los resolvers en
`tools/quickget-catalog/scrape_*.go` (misma función/fuente = candidato
estructural a fusión) + solape de conjuntos de releases.

## A. Duplicados reales — mismo proyecto upstream (7 pares confirmados)

| Par | Evidencia | Propuesta |
|---|---|---|
| `turnkey` + `turnkeylinux` | 91 ediciones idénticas; mismo `indexISOChain` sobre `turnkeyMirrors`; `turnkey` solo `latest` (regex sin pin, `scrape_index2.go:353`), `turnkeylinux` versionado 18.x–19.0 (`scrape_index2.go:154`) | Unir: `latest` como alias en `turnkeylinux` |
| `android` + `android-x86` | Mismo proyecto Android-x86, mismas releases 7.1/8.1/9.0. `android` vía fosshub/OSDN (`scrape_misc.go:404`), `android-x86` vía SF (`scrape_sf.go:448`); `status` diverge sobre el mismo upstream | Unir en `android-x86` (upstream murió en ambos — status debe unificarse) |
| `mabox` + `maboxlinux` | `mabox` resuelve `repo.maboxlinux.org/iso/` (`scrape_index.go:376`); `maboxlinux` resuelve `sourceforge.net/projects/mabox-linux` — mismo proyecto, dos espejos, ambos `latest` | Unir en una entrada |
| `rosa` + `rosalinux` | Mismas 5 ediciones (gnome/lxqt/plasma5/plasma6/server). `rosalinux` hardcodea `ROSA.FRESH.<ED>.13.3.x86_64.iso` en mirror.rosa.ru (`scrape_html2.go:329`); `rosa` indexa `mirror.rosalab.ru/rosa/rosa13/` con versiones (`scrape_index2.go:365`) | Unir: `rosalinux` es el caso estático degenerado de `rosa` |
| `peppermint` + `peppermintos` | Ambos resuelven el proyecto SF "peppermintos": `peppermint` por nombre directo debian/devuan (`scrape_misc.go:100`), `peppermintos` vía `sfISO("peppermintos","isos/XFCE")` (`scrape_sf.go:445`) | Unir; `peppermint` es la variante viva (bases debian/devuan) |
| `linuxfx` + `wubuntu` | WindowsFX→LinuxFX→Wubuntu→winux es la misma distro renombrada; `linuxfx` resuelve el SF viejo `linuxfxdevil`, `wubuntu` resuelve `windows-linux` con `winux-*.iso` (`scrape_sf.go:130,375`) | Unir (renombre upstream); `linuxfx` es la entrada obsoleta |
| `freenas` + `truenas-core` | Cadena de renombre iXsystems: FreeNAS 11.x `discontinued` → TrueNAS CORE 12/13 | Unir como releases 11.2→13.0, o mantener por claridad de marca (decidir consciente). `truenas-scale` NO aplica (producto distinto, base Linux) |

## B. Mismo producto, distinto artifact/edición — candidatos a `edition`

### Familia Ubuntu — `scrapeUbuntuFamily` ya los trata como parámetros

`scrape_ubuntu.go:15-17` — un solo `switch` resuelve 12 OS con la misma
función (parametrizada solo por `osName` y un bool `server`):

```
ubuntu, edubuntu, kubuntu, lubuntu, ubuntu-budgie, ubuntu-mate,
ubuntucinnamon, ubuntukylin, ubuntustudio, ubuntu-unity, xubuntu  → getUbuntuFlavour(false)
ubuntu-server                                                     → getUbuntuFlavour(true)
```

Solape masivo de releases entre todos ellos (24.04.x/25.10/26.04
compartidos). `ubuntu`/`ubuntu-server` además comparten el template
literal `cdimage.ubuntu.com/${OS}/${DAILY_CODENAME}/daily-live/current`.
Con resolvers propios pero misma forma: `ubuntudde`, `ubuntusway`,
`mythbuntu` (discontinued, 16.04).

- **~15 entradas → ediciones de `ubuntu`** + tags DE del vocabulario
  cerrado (kde-plasma, xfce, lxqt, mate, budgie, cinnamon, pantheon…).
- `ubuntu-server` → edition `server` (mismo resolver, bool aparte).
- Mantener separados: `ubuntuce`, `uwuntu`, `wubuntu` (remixes
  terceros), `ubuntu-core` (IoT, esquema 16/18/20/22/24/26),
  `ubuntu-touch` (línea UBports), `ubuntu-cloud` (artifact qcow2).

### Los 9 `*-cloud` — `scrapeCloud` cubre todos con una función

`alpine-cloud`, `alma-cloud`, `arch-cloud`, `debian-cloud`,
`fedora-cloud`, `opensuse-cloud`, `rocky-cloud`, `centos-stream-cloud`,
`ubuntu-cloud` (`scrape_cloud.go:47`). Mismo producto, artifact
qcow2 — `image_type` existe para esto. Serían ediciones `cloud` del
padre; separadas solo por usar resolver distinto.

### Otros OS-que-son-edición/puerto

- `debian-edu` — Debian Edu/Skolelinux, blend oficial → edition de `debian`.
- `gnu-hurd` — resuelve literalmente `cdimage.debian.org/cdimage/ports/latest/hurd-amd64/debian-sid-hurd-amd64-NETINST-1.iso` (`scrape_index.go:251`) → es un **puerto de Debian**, no un OS separado.
- `guadalinexedu` — edición educativa de `guadalinex` (ambas archived).
  **Hecho**: fusionada — sus releases/editions viven en `guadalinex` con
  `release_editions` + pins de fichero reales en los items archive.org
  `guadalinex-v9-32B` / `guadalinexedu-version-archive` (resolver scrape).
- `macos` + `macos-golden` — mismo OS, dos paths de adquisición
  (recuperación Apple vs imagen ghcr digest-pinned). **Hecho**: las
  golden son releases `golden-sequoia`/`golden-tahoe` dentro de `macos`;
  `quickget macos golden-sequoia` enruta al pipeline ghcr.

## C. Solape `vom` ↔ entradas standalone (segundo eje de duplicación)

`vom` (museo, 395 máquinas qcow2 prebuilt) contiene ~35 familias de
proyecto que también existen como entradas standalone. Dos casos:

**Solape de versión verdadero** (misma versión, dos adquisiciones):
`plan9` (vom `2e`/`4e` = 2 de las 4 releases del catálogo), `minix`
(`3.3.0`), `templeos` (`5.03` — única release, duplicación total),
`helenos` (`0.4.0`), `freedos` (`1.3`). Mismo OS+versión, distinto
artifact (qcow2 museo vs ISO instalador) — duplicación de celda real.

**Cobertura complementaria** (vom cubre versiones que el catálogo no
declara): `beos` 3.1–5.1d0 vs catálogo `5pe`, `windows` 95/98/2000/
NT/XP/ME/betas (cairo, chicago, longhorn, memphis, nashville, neptune,
whistler) vs catálogo solo 10/11, `ubuntu` 4.10/11.04, `netbsd`
0.8–1.6, `freebsd` 1.0/4.7, `openbsd` 3.5, `slackware` 1.1/3.0,
`debian` 0.91–3.0 + `debian-gnu-hurd-*` (el museo también modela hurd
bajo debian), `minix` 1.x, `reactos` 0.2.x, `haiku` prealpha/alpha,
`kolibrios` 0.5.1.0, `menuetos` 0.76 + `menuetos64`, `aros` 2004/2007,
`syllable` ≤0.6.6, `jnode`, `fiwix`, `toaruos`, `dragonflybsd` 1.1,
`9front-10277` (build pineada de una entrada `latest`-only).

Veredicto: vom es mayormente *extensión histórica*, no duplicado — pero
las ~6 celdas solapadas y el `latest`-vs-build-pineada son ruido real.
Si se quiere, `vom` puede absorber las releases históricas como
`release` del entry padre con `image_type: qcow2` (el modelo ya lo
soporta).

## D. Confirmación por `info.json` (display name + homepage)

`catalog/data/info.json` (397 filas) sella los casos: solo DOS pares
de todo el catálogo comparten display name idéntico, y son duplicados
confirmados:

| os | name | homepage |
|---|---|---|
| `mabox` = `maboxlinux` | "Mabox Linux" (idéntico) | maboxlinux.org (idéntica) |
| `rosa` = `rosalinux` | "ROSA Linux" (idéntico) | rosalinux.ru (idéntica) |
| `android` ≈ `android-x86` | "Android x86"/"Android-x86" | android-x86.org (idéntica) |
| `peppermint` ≈ `peppermintos` | "PeppermintOS"/"Peppermint OS" | peppermintos.com (idéntica) |
| `turnkey` ≈ `turnkeylinux` | "TurnKey GNU/Linux"/"TurnKey Linux Core" | turnkeylinux.org (idéntica) |
| `gnu-hurd` | **"Debian GNU/Hurd"** | debian.org/ports/hurd — es un puerto Debian declarado |
| `debian-edu` | "Debian Edu" | blends.debian.org/edu — blend oficial declarado |
| `freenas`→`truenas-core` | FreeNAS apunta a truenas.com/freenas/ — el renombre lo declara la propia homepage |

## E. Datos estructurales que afectan a la fusibilidad

- **No existe capa de aliases de OS** en quickget-cli ni en el catálogo.
  Fundir `kubuntu`→`ubuntu` sin alias rompe `quickget kubuntu`.
  Requisito previo a cualquier fusión de grupo A/B.
- **`editions`: `null` vs `[]`** — 55 entradas con `editions: null`
  explícito vs 214 con `[]`. Semánticamente idéntico; ruido de schema
  que una fusión debería normalizar.
- **151/396 entradas (~38%) son `latest`-only** — sin releases
  declaradas no pueden participar en "mismo OS, otra versión"; la
  fusión les afecta solo por ediciones.
- **Metadata sin `based_on`/`family`** — solo `artifacts` está poblado
  (396×) + `description`/`homepage` en 4 entradas. Las relaciones de
  familia viven solo en convenciones de nombre; un campo `based_on`
  haría este análisis declarativo.
- **Divergencia de campos dentro de los pares duplicados**:
  `download_mode` difiere en `turnkey`/`mabox` (direct vs mirror — los
  pares se sembraron como *espejos alternativos* del mismo upstream),
  `support_level` community↔stable sobre el mismo upstream
  (turnkey/mabox/linuxfx/freenas), `status` contradictorio
  (`android` active vs `android-x86` discontinued sobre el mismo
  proyecto muerto), `license` divergente en linuxfx/wubuntu.
  La fusión obliga a resolver cuál es la verdad en cada campo.

## F. Bugs de modelado detectados (arch/locale metidos como editions)

| Entrada | Ediciones erróneas | Debería ser |
|---|---|---|
| `android` | `x86_64`, `x86` | `arch` (ya cubierto por fusionar con android-x86) |
| `haiku` | `x86_64`, `x86_gcc2h` | `arch`/variante de arch |
| `remixos` | `64bit`, `32bit` | `arch` (archived) |
| `minino` | `64`, `32` | `arch` (releases `queiles`/`artabros` son versiones reales) |
| `endless` | `pt_BR` (+`en`,`fr`,`es`) | mezcla: `base`+idioma — idioma ≠ edición; el vocab de tags ya tiene `english-only`,`spanish` para esto |
| `kolibrios` | `en_US`, `ru_RU`, `es_ES` | locales como ediciones — mismo problema |
| `regataos` | `en-us`, `pt-br` (+`nv` NVIDIA) | locales en kebab-case como ediciones — el detector debe cubrir `xx-yy` además de `xx_yy` |

Falsos positivos descartados en el barrido: `daphile rt` (realtime),
`lineageos tv/tv-go` (Android TV), `kdeneon ko`, `vicibox md`,
`regataos nv` — nombres de edición legítimos que parecen códigos.

## G. Relaciones verificadas que NO son duplicados

| Par/grupo | Veredicto |
|---|---|
| `fedoracore` vs `fedora-coreos` | Fedora Core 1–6 (2003–2006) vs Fedora CoreOS actual — proyectos distintos |
| `backtrack`→`kali`, `beos`→`haiku`, `centos`→`centos-stream`, `elastix`→`issabel` (Elastix PBX → fork comunitario), `coreos`→`flatcar`/`fedora-coreos` (Container Linux EOL → fork comunitario + sucesor RH) | Sucesores/forks/rebases, no renombres |
| `uwuntu` vs `wubuntu` | Trampa de nombre: UWuntu (remix Windows-look propio, `scrape_html2.go:567`) ≠ Wubuntu (renombre de LinuxFX, `scrape_sf.go:130`) — proyectos distintos |
| `templeos`/`shrine`/`tinkeros` | TempleOS + 2 forks independientes (minexew/Shrine, TinkerOS) |
| `m0n0wall`→`opnsense`/`pfsense`/`t1n1wall`; `slax`→`porteus`; `kolibrios`→`menuetos` (inverso: fork de) | Forks — distintos proyectos |
| `openkylin` vs `ubuntukylin` | openKylin = sucesor independiente (2.0/3.0) del flavor Ubuntu Kylin — productos distintos |
| `opencloudos` vs `tencentos` | Mirrors y series distintas (opencloudos.tech 8.x/9.x vs TencentOS-Server 4.x) — productos hermanos Tencent, no duplicados |
| `drbl` + `clonezilla` + `gparted-live` | Mismo equipo (NCHC): drbl-live (clonado SE), clonezilla-live (máquina única), gparted-live — artifacts distintos de una familia; mantener |
| `plan9`/`9front`/`9legacy`/`harvey` | Plan 9 original (archived) + 3 forks — distintos |
| `proxmox-ve`/`-backup-server`/`-mail-gateway`/`-datacenter-manager` | 4 productos; ve y datacenter-manager comparten host `enterprise.proxmox.com/iso` pero son filenames distintos |
| `opensuse` vs `-aeon`/`-microos`/`-slowroll` | Líneas de producto distintas |
| `truenas-core` vs `truenas-scale` | Base FreeBSD vs Linux |
| `lmde` vs `linuxmint` | Líneas distintas; `linuxmint` ya modela DEs como ediciones correctamente |
| `kdelinux` vs `kdeneon` | KDE Linux (immutable) vs KDE neon (Ubuntu LTS) |
| `windows` vs `windows-server` | Productos distintos |
| `lakka` vs `libreelec` | lakka es LibreELEC-based (no fork directo de OpenELEC — solo libreelec lo es), propósitos distintos (retro-gaming vs Kodi) |
| `antix` vs `mxlinux` | antiX es la base de MX Linux; productos distintos del mismo equipo |
| `arch-linux-gui`, `xebian`, derivados Arch/BSD/Android/Ubuntu/RHEL (~200 entradas) | Proyectos downstream independientes |
| `solydxk` | Una distro, editions `solydx`/`solydk` (Xfce/KDE) — correcto |
| `vom` | Museo de VMs — entrada agregada legítima |

## H. Resumen cuantitativo

| Grupo | Entradas | Fusión propuesta |
|---|---|---|
| Ubuntu + 11 flavors oficiales + server (+ mythbuntu dead, ubuntudde/ubuntusway extraoficiales-evaluables) | ~15 | → 1 OS con ~14 ediciones |
| `*-cloud` | 9 | → edition `cloud` del padre |
| turnkey, android, mabox, rosa, peppermint, linuxfx | 12 | → 6 |
| freenas + truenas-core | 2 | → 1 (opcional) |
| debian-edu, gnu-hurd, guadalinexedu | 3 | → editions/puerto del padre |
| macos + macos-golden | 2 | → 1 (`download_mode`) |
| centos + centos-stream + centos-stream-cloud | 3 | → 1 (releases 5→10 + cloud) |

Fusión completa: **396 → ~362 entradas** (y la semántica pasa a
`editions`/`image_type`/`download_mode`/`catalog_tags`/`arch`, que es
exactamente el contrato ya construido por `variants`).

Precedentes ya dentro del catálogo que validan el patrón:
- `debian.editions` ya mezcla DEs + `netinst` (artifact-mode) — fusionar
  `debian-edu`/`gnu-hurd`/`debian-cloud` como editions sigue ese
  modelo.
- `fedora.editions` ya incluye 23 sabores incl. atomic (Kinoite,
  Silverblue, Onyx, Sericea, *-Atomic) + Server/Everything —
  `fedora-cloud` encaja como edition más; `fedora-coreos` NO (producto
  ostree separado, igual que `opensuse-microos`).

Caveats:
- `quickget <os>` es contrato de usuario — fundir `kubuntu` en
  `ubuntu --edition kubuntu` requiere aliases de OS.
- Varios duplicados tienen `status` divergente (android active vs
  android-x86 discontinued sobre el mismo upstream muerto) — la fusión
  fuerza a revisar cuál es verdad.

## I. Linaje upstream verificado vía web (segunda pasada)

Relaciones de proyecto confirmadas con fuentes externas (homepage oficial,
Wikipedia, prensa técnica). Agrupadas por árbol de linaje. Ninguna es por
nombre — no salen en el substring-scan.

### Renombres / sucesores directos (una entrada nueva, la vieja no está)

| Catálogo | Es | Fuente |
|---|---|---|
| `aerynos` | Serpent OS renombrado (feb 2025, Ikey Doherty — fundador de Solus) | aerynos.com + Phoronix |
| `mocaccinoos` | Sabayon renombrado (nov 2020, Gentoo/Luet) | Wikipedia + mocaccino.org |
| `clearndr` | SELKS renombrado (dic 2024, Stamus — Clear NDR Community) | stamus-networks.com |
| `zimaos` | Evolución de CasaOS (IceWhale, NAS con RAID/OTA) | github IceWhaleTech |
| `azurelinux` | CBL-Mariner renombrado (Microsoft, 2024) | — |
| `educaandos` | Sucesor de `guadalinexedu` (Junta de Andalucía, ambos en catálogo) | blogsaverroes.juntadeandalucia.es |
| `issabel` | Sucesor de `elastix` (ya documentado) | — |
| `xcp-ng` | Fork de XenServer (no está en catálogo) | — |
| `springdale` | Antes PUIAS Linux (Princeton/IAS, clon RHEL) | springdale.math.ias.edu |
| `hellosystem` | Mismo autor que `furybsd` (probonopd) — proyectos distintos | — |

### Forks donde AMBAS ramas están en catálogo (artefactos distintos)

| Fork | De | Nota |
|---|---|---|
| `kolibrios` | `menuetos` | fork 2004 del MenuetOS-32 cuando upstream pasó a 64-bit cerrado (kolibrios.org) |
| `t1n1wall` | `m0n0wall` | fork 2015 post-discontinued; smallwall es el otro fork (no está) |
| `pfsense` | `m0n0wall` | fork 2004; `opnsense` es a su vez fork de pfsense (2015) |
| `xigmanas` | `freenas` | **linaje bifurcado**: XigmaNAS = NAS4Free = continuación del código FreeNAS 0.7 original; el `freenas` del catálogo es el rewrite de iXsystems → `truenas-core`. Tres entradas cubren el linaje entero |
| `dragonflybsd` | `freebsd` | fork de FreeBSD 4.x (2003) |
| `hardenedbsd` | `freebsd` | fork hardening |
| `midnightbsd` | `freebsd` | fork desktop |
| `pisilinux` | `pardus` | fork del Pardus original independiente cuando TÜBİTAK rebasó a Debian (2013) |
| `funtoo` | `gentoo` | fork de Daniel Robbins (fundador de Gentoo) |
| `batocera` | recalbox | fork 2016 (recalbox NO está en catálogo) |
| `lakka` | `libreelec` | "based on" — distro retro oficial de RetroArch sobre build system LibreELEC |
| `libreelec` | openelec | fork 2016 (openelec NO está) |
| `ponyos` | `toaruos` | re-skin paródico por el mismo autor (klange) — artefactos distintos |
| `nemesis` | `porteus` | sub-proyecto oficial de Porteus rebasado a Artix (codeberg.org/porteus/nemesis) |
| `porteus` | `slax` | empezó como "Slax Remix" comunitario cuando Slax se estancó (2010) |
| `mxlinux` | `antix`+MEPIS | MX = Mepis+antiX; usa componentes antiX core; antiX a su vez salió de MEPIS |
| `refracta`,`dynebolic` | `devuan` | Devuan-based (refracta.org, dyne.org) |
| `devuan` | `debian` | fork sin systemd |
| `mageia`,`rosa`,`pclinuxos` | Mandriva | forks del linaje Mandriva (openmandriva = continuación directa) |

### Mismo proyecto, entradas distintas — CANDIDATOS A REVISAR

- **`centos` / `centos-stream` / `centos-stream-cloud`**: el MISMO proyecto
  CentOS — `centos` tiene releases EOL 5–8.5, `centos-stream` tiene 9–10
  (+su cloud). Es el patrón `freenas`→`truenas-core`: fusible como
  releases 5→10 de una sola entrada. NUEVO candidato de fusión.
- **`tencentos` / `opencloudos`**: OpenCloudOS es la versión comunitaria
  donde Tencent donó el kernel de TencentOS Server (github Tencent:
  "source moved to OpenCloudOS"). Relación comercial↔comunidad, artefactos
  distintos — relacionados pero no merge directo.
- **`kicksecure` / `whonix`**: mismo autor/proyecto — Whonix se construye
  SOBRE Kicksecure (kicksecure.com: "Whonix is based on Kicksecure").
  Artefactos distintos (base hardened vs appliance Tor) — mantener.
- **`mythbuntu`**: flavor oficial de Ubuntu (MythTV), discontinued desde
  16.04 — al mismo nivel que los flavors fusionables de la sección B,
  solo que muerto. Si se fusionan los flavors como editions, entra igual.

### Derivados "based on" (misma base, proyecto distinto — NO duplicados)

- **openSUSE**: `geckolinux`, `kamarada`, `life` (Li-f-e edu), `vicibox`
  (appliance ViciDial), `regataos` (verificado: regataos.com.br)
- **Fedora**: `ultramarine`, `nobara`, `risios`, `bazzite`, `fedoracore`
  (Fedora Core histórico)
- **Debian/Ubuntu**: toda la familia regional/educativa española
  (`guadalinex`/`guadalinexedu`/`educaandos`, `gnulinex`, `molinux`,
  `maxlinux`, `linkat`, `lliurex`, `vitalinux`) + `canaima`, `blankon`,
  `hamonikr`, `nova`, `bosslinux` (regionales) + `trisquel`, `pureos`,
  `q4os`, `bunsenlabs`, `crunchbang++`, `sparkylinux`, `spirallinux`,
  `antix`, `mxlinux`, `devuan`-family, `deepin` (ahora Debian), etc.
- **Slackware**: `slackware` + `salix`, `slackel`, `slint`, `zenwalk`,
  `slax`/`porteus`/`wifislax`/`nemesis`
- **Arch**: ~20 derivados (`omarchy` = config Arch de DHH, `instantos`,
  `nwg-shell`, `artixlinux`, `parabola`, `archstrike`, `blackarch`,
  `manjaro`-family: `mabox`, `biglinux`, etc.)
- **RHEL-rebuild class**: `centos*`(×3), `alma`(+cloud), `rockylinux`
  (+cloud), `oraclelinux`, `eurolinux`, `springdale`, `anolis`,
  `opencloudos`, `tencentos` — 9+ entradas del ecosistema EL.
- **illumos**: `openindiana`, `omnios`, `smartos`, `tribblix`
- **Android-x86**: `android-x86` → `blissos`, `primeos`, `phoenix-os`,
  `openthos`, `remixos` (derivados) + `lineageos`
- **ChromiumOS**: `openfyde` (upstream abierto de FydeOS — no está),
  `galliumos` (Chromebook Ubuntu, muerto)
- **Firewall/NAS appliances**: `ipfire`(fork IPCop), `smoothwall`,
  `endian`, `openmediavault`, `easynas`, `openfiler`, `haos`, `umbrelos`,
  `freedombox`, `yunohost`, `nethserver`, `koozali` (SME Server),
  `zentyal`, `freepbx`, `grommunio`, `ovirt-node`, `xcp-ng`, `harvester`,
  `proxmox-*`
- **Retro/gaming**: `steamos`, `chimeraos`, `bazzite`, `nobara`,
  `drauger-os`, `regataos`, `batocera`, `lakka`, `libreelec`
- **Privacidad/seguridad**: `whonix`, `kicksecure`, `tails`, `qubes`,
  `septor`, `subgraph`, `pureos`, `kodachi`-class + pentest family
- **Hobby/research**: `moros`, `vinix`, `dahliaos`, `toaruos`, `ponyos`,
  `sortix`, `helenos`, `redoxos`, `menuetos`/`kolibrios`, `templeos`/
  `shrine`/`tinkeros`, `plan9`/`9front`/`9legacy`/`harvey`, `fiwix`,
  `jnode`, `asterinas`, `sculpt-os` (Genode), `minix`, `haiku`, `beos`,
  `syllable`, `aros`, `reactos`, `freedos`, `rou2exos`, `serenity`(no)
- **No-OS/tooling**: `netboot`, `ipxe`, `ventoy`, `memtest86plus`,
  `minikube`, `cirros`, `dban`, `shredos` (nwipe — sucesor de dban),
  `rescatux`/`supergrub2`/`boot-repair` (mismo autor adrian15),
  `rescuezilla`, `redo-rescue`, `systemrescue`, `grml`, `finnix`,
  `hirens` (WinPE), `drweb`, `kaspersky-rescue`, `ploplinux`, `vom`
  (museo interno), `webos-ose`, `os2warp`, `sailfish-x86`,
  `postmarketos` (Alpine-based), `mobian` (Debian mobile), `ubuntu-touch`

### Nuevos candidatos añadidos por esta pasada

1. `centos` + `centos-stream` + `centos-stream-cloud` — mismo proyecto,
   releases no solapadas (5–8.5 | 9–10 | cloud) → fusible como `freenas`.
2. `mythbuntu` — flavor oficial de Ubuntu (discontinued) → al grupo de
   flavors de la sección B si se fusionan.
3. `xigmanas` — parte del linaje FreeNAS pero es la OTRA rama (código
   0.7 original), NO se fusiona con freenas/truenas (rewrite iXsystems).
4. `opencloudos`↔`tencentos` — comunidad↔comercial, documentar
   `based_on`/relación, no fusionar.

### Impacto actualizado en el recuento

- `centos`×3 → 1 suma -2 al total: **396 → ~362** tras fusión completa.
- La web no destapó más pares "mismo artefacto" de los que ya había —
  las relaciones nuevas son linaje (fork/sucesor/based-on), que no se
  fusionan pero merecen un campo `based_on`/`related_to` en el schema si
  se quiere metadata explicable.

## J. Implementado (2026-11-22)

El campo `related_os` propuesto en I ya existe — estado actual:

- **Schema**: `related_os` declarado como array top-level en
  `catalog-entry.schema.json` (fork/rename/descendiente directo).
- **Catálogo**: 181 entradas con `related_os` declarado cubriendo los
  linajes de esta sección (FreeNAS×3, m0n0wall→pfsense→opnsense→t1n1wall,
  CentOS×3 + rebuilds EL, Slackware family, Arch/Ubuntu/Debian/Fedora/
  openSUSE/Gentoo/illumos/Android-x86/TempleOS/Plan9 derivados).
- **vom**: `related_os` derivado por máquina — `base_variant` curado del
  museo (`os2/ibm`→os2warp, `linux/mandrake`→openmandriva…) + prefijo de
  slug (`windows-311`→windows). 168/395 máquinas mapeadas.
- **Superficie**: `ArtifactVariant.related_os` en `--variants` y
  `metadata.related_os` en `machine-info`/`--list-json` (la vía
  `detail.related_os` por edición ya la tenía quickget-cli preparada).
- **Vocabulario**: `beta` (release_level alpha/beta/pre-alpha/rc) y
  `emulator-*` (boot_script designado por el museo) registrados en
  `knownArtifactTags` + enum del schema — quickgui ya los tenía.
- **Gate**: `embeddedEditions` enchufa los 395 slugs en `editionsFor` —
  `--variants vom` emite las celdas reales y `VariantStatus` rechaza
  slugs desconocidos offline; `resolveOS` defaultea `""`→primera máquina.
- **Trust**: `scrapeChecksumSource["vom"]` = Packages.gz → grado **A**
  (checksum https same-origin) en vez de C.
- **Schema sanado**: `release_editions`/`release_arches`/`edition_arches`,
  `metadata.description`/`homepage` y `artifacts[].iso` estaban en uso
  en catalog.json sin estar declarados — ahora declarados; **396/396
  entradas validan**.
- `network_addresses`: las IPs internas del museo (172.16.x) no mapean
  a QEMU user-net — el "prefill de ssh" no es accionable. Se estampan
  eso sí como comentario `# museum guest address:` en el conf
  generado (provenance del curador, no configuración viva) y quedan
  como metadata en machine-info/detail.

Corrección respecto a G: la fila "lakka vs libreelec — ambos forks de
OpenELEC" es imprecisa — lakka es **LibreELEC-based** (build system),
solo libreelec es fork directo de openelec. `related_os` ya lo modela
correctamente (lakka→libreelec).

## J. Huecos de versiones — investigación y decisión (2026-11-23)

Añadidas tras verificación HTTP real: `netbsd` 9.0–9.4 (cdn.netbsd.org),
`debian` 9.13.0/10.13.0 (cdimage archive, live+netinst+SHA512SUMS),
`reactos` 0.4.10–0.4.16 (SourceForge files dirs — tres esquemas de
naming coexisten: `-iso.zip` ≤0.4.14, `-x86-iso.zip` 0.4.15, `-i386.zip`
0.4.16; el resolver cubre los tres y excluye RC/live/src).

Descartadas con evidencia:
- `freebsd` 13.x/12.x — movidos a ftp-archive.freebsd.org, host que no
  responde desde el entorno; 15.2 solo existe como BETA2.
- `solaris` — Oracle OTN exige cuenta (login-walled); archive.org solo
  preserva media SPARC antigua (2.5.1–8), sin ISO x86 instalable. El
  catálogo no tiene plumbing para `download_mode: manual` (la enum lo
  admite pero ninguna entrada lo usa). La familia illumos ya está
  cubierta: `openindiana`, `omnios`, `smartos`, `tribblix`.
- `windows` 7/8.1/XP — solo archive.org/terceros; el flujo MSDL-gated
  actual es el único legal-mantenible.
