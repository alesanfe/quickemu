---
author: Martin Wimpress
date: February 2, 2026
footer: quickemu_conf
header: Quickemu Configuration Manual
section: 5
title: QUICKEMU_CONF
---

# NAME

quickemu_conf - Options and parameters in the quickemu \<vm\>.conf

# DESCRIPTION

**quickemu** will create and run highly optimised desktop virtual
machines for Linux, macOS and Windows. It uses sensible defaults, but
many configuration options can be overridden in the required
configuration file, which will as a minimum specify the path to the
installation ISO and QEMU disk for the installed VM

# OPTIONS

These are the options and defaults for the \<vm\>.conf file

``` shell
# Lowercase variables are used in the VM config file only
arch=""           # x86_64 (default) or aarch64
boot="efi"
boot_order=""     # QEMU -boot order letters (a/b floppy, c first hard
                  # disk, d CD-ROM, n network) — first-boot device
                  # override; quickget stamps it on vom machines from
                  # the museum's Boot-Script metadata, or from the
                  # machine package's own emulator config (.vom-boot)
                  # when the script targets a non-QEMU launcher
boot_esp=""       # path to a generated mini-ESP image (raw), attached
                  # read-only as the first boot target (virtio-blk,
                  # bootindex=0); quickprovision writes it for aarch64
                  # anaconda installs, where QEMU's -kernel stub boots
                  # without EFI runtime services and the installer dies
                  # probing the platform — AAVMF booting the ESP's
                  # shim+grub restores them
cpu_cores=""
disk_img=""
extra_disks=()   # secondary disks: extra_disks=("data.qcow2" "scratch.img:raw")
extra_nics=()    # secondary NICs: extra_nics=("user" "bridge:br1"); MACs via extra_macs=()
extra_macs=()   # MACs for extra_nics, same positional order: extra_macs=("52:54:00:aa:bb:cc")
disk_format="qcow2"
disk_size=""
display=""        # gtk|sdl|spice|spice-app|vnc|none|spice+vnc —
                  # spice+vnc runs BOTH servers on one console
                  # (external SPICE viewers + the embedded VNC client)
extra_args=""
fixed_iso=""
floppy=""
gl=""             # on, off (empty: auto-detect)
guest_os="linux"
img=""
iso=""
unattended_iso=""  # provider-written: absolute path to an unattend.xml
                  # answer ISO attached as an extra cdrom (index=3) for
                  # Windows installs; empty = probe _vmdir/conf dir for
                  # unattended.iso
kernel=""         # direct kernel boot: path to a kernel image
initrd=""         # initrd to pair with kernel=
boot_args=""      # -append arguments when kernel= is set
seed=""           # cloud-init/NoCloud seed ISO attached as a cdrom
keep_media=""     # 1: keep img=/iso= attached even when disk_img=
                  # already exists (macOS Recovery setup needs the
                  # installer media alongside the installed disk)
macaddr=""        # applied to the NIC in every mode except network="none"
macos_cpu=""      # full -cpu model+flags override for guest_os="macos"
                  # (e.g. the Skylake-Client recipe macOS guests need);
                  # empty = the launcher's per-OS default
macos_net=""      # NIC model override for guest_os="macos" (e.g.
                  # "e1000" for the OSX-KVM OpenCore path, "virtio-net-pci"
                  # for the cocoon golden image); empty = per-release default
macos_release=""
max_outputs=""    # multi-head outputs for virtio/qxl displays
network=""        # '' (user), 'none', 'restrict', 'passt', 'qenet:NAME' (managed
                  # host-only net via quickemu-net) or a bridge name
vlan=""           # 802.1Q VID 1-4094 for the primary NIC (qenet only)
iscsi_secret_file="" # 0600 file with the iSCSI CHAP secret — keeps
                  # credentials out of QEMU's argv (-iscsi password-secret)
bridge=""         # deprecated alias for network= (quickemu <= 4.0)
port_forwards=()
preallocation="off"
ram=""
secureboot="off"
tpm="off"
usb_devices=()
gpu_passthrough=""
viewer="spicy"
viewer_extra_args=""
width=""          # requires height=; both must be numeric
height=""         # requires width=; both must be numeric
ssh_port=""
spice_port=""
spice_tls=""      # on: TLS-encrypt every SPICE channel for TCP access;
                  # a per-VM CA + server cert are generated under
                  # <vm>/tls (0600 keys) and connect with
                  # spicy --spice-ca-file <vm>/tls/ca-cert.pem.
                  # Ignored on the local unix-socket endpoint.
public_dir=""
monitor="socket"
monitor_telnet_port="4440"
monitor_telnet_host="localhost"
sound_card=""     # intel-hda (default), ac97, es1370, ich9-intel-hda, sb16, usb-audio, virtio-sound-pci, none
sound_duplex="hda-micro"  # hda-micro, hda-duplex, hda-output
vnc_listen="127.0.0.1:0"  # -vnc listen address when display="vnc" or
                  # display="spice+vnc"
monitor_cmd=""
serial="socket"
serial_telnet_port="6660"
serial_telnet_host="localhost"
# options: ehci(USB2.0), xhci(USB3.0)
usb_controller="ehci"
# options: ps2, usb, virtio
keyboard="usb"
keyboard_layout="en-us"
# options: ps2, usb, tablet, virtio
mouse="tablet"

# --- CPU / memory / accelerator tuning ---
balloon=""        # true: attach virtio-balloon for memory ballooning
hugepages=""      # true: back guest RAM with hugepages from the first hugetlbfs
                  #   mount (usually /dev/hugepages); or an explicit mount path.
                  #   Linux only — the pool must be provisioned beforehand:
                  #   echo <count> | sudo tee /proc/sys/vm/nr_hugepages
cpu_pinning=""    # host core mapping, e.g. "0-3" or "0,2,4,6" (Linux only)
iothreads=""      # virtio-blk iothread count (max 64)
mq=""             # virtio-net multiqueue queue count
nested=""         # on: pass host virtualisation extensions to the guest
qemu_accel=""     # force accelerator: kvm|tcg|hvf (env QEMU_ACCEL works too)
tcg_cpu_model=""  # CPU model to expose under TCG emulation
tcg_thread=""     # TCG threading mode (multi|single)
video=""          # override the display device (e.g. virtio-vga, qxl-vga)
fullscreen=""     # on: start the display in fullscreen
ignore_tsc_warning="" # non-empty: skip the TSC stability warning (macOS/AMD)

# --- boot / lifecycle ---
efi=""            # true|false: force UEFI vars on/off regardless of boot=
pxe=""            # on: network boot before the disk (-boot order=nc)
snapshot=""       # on: discard disk writes for this run (temp overlay)
loadvm=""         # boot straight into an in-disk memory snapshot tag
resume_from=""    # resume from a suspend-to-disk file (gzip -dc source)
incoming=""       # incoming live-migration URI: tcp:host:port|unix:path|rdma:host:port
sandbox=""        # QEMU seccomp sandbox: on|strict|relaxed
hook_pre_start="" # shell command before QEMU spawns — nonzero/timeout aborts the launch
hook_post_start=""# shell command after the start liveness probe (warn-only)
hook_pre_stop=""  # shell command before user-initiated stop/powerdown (warn-only)
hook_post_stop="" # shell command when the QEMU process is gone (warn-only, VM log)
hook_timeout=""   # per-hook timeout in seconds (default 30)

# --- disk ---
disk_compress=""  # qcow2 compression at create time: zlib|zstd
disk_encrypt=""   # luks: qcow2 LUKS layer, key in <disk>.key (0600)
storage=""        # disk bus override (e.g. ide: legacy ATA attachment)

# --- devices / guest services ---
tpm_dev=""        # passthrough:<dev> — raw host TPM (tpm=on swtpm is safer)
watchdog=""       # watchdog device: virtio|i6300esb|ib700
watchdog_action=""# action on watchdog trigger (poweroff|reset|...)
qga=""            # qemu-guest-agent channel (default on; off disables it)
vsock=""          # vhost-vsock guest CID: auto|<n> (host↔guest socket)
braille=""        # on: braille device support
profile=""        # hardware preset (windows|macos|linux|linux_old|...)

# --- network / remote access ---
network_preset="" # shorthand → network=: nat|bridge|hostonly(→qenet)|isolated
access=""         # SPICE bind: local|remote (default local)
ssh_access=""     # SSH forward bind: local|remote|<interface-ip>
mac_addr=""       # alias of macaddr=

# --- host directory sharing (virtiofs) ---
share_dirs=""     # space-separated host dirs exported to the guest
share_tags=""     # mount tags for share_dirs (default: basename)
share_in_dirs=""  # guest→host inbox dirs (mounted as qe-inbox*)
```

# EXAMPLES

``` shell
guest_os="linux"
disk_img="debian-bullseye/disk.qcow2"
iso="debian-bullseye/firmware-11.0.0-amd64-DVD-1.iso"
```

The default macOS configuration looks like this:

``` shell
guest_os="macos"
img="macos-catalina/RecoveryImage.img"
disk_img="macos-catalina/disk.qcow2"
macos_release="catalina"
```

- `guest_os="macos"` instructs Quickemu to optimise for macOS.
- `macos_release="catalina"` instructs Quickemu to optimise for a
  particular macOS release.
  - For example VirtIO Network and Memory Ballooning are available in
    Big Sur and newer, but not previous releases.
  - And VirtIO Block Media (disks) are supported/stable in Catalina and
    newer.

### macOS host CPU requirements

Newer macOS releases require newer CPU features on the host:

- Ventura, Sonoma, Sequoia and Tahoe require a CPU with SSE 4.2 and
  AVX2 support.
- Catalina, Big Sur and Monterey require a CPU with SSE 4.2 support.
- High Sierra, Mojave and older require a CPU with SSE 4.1 support.

The default Windows 11 configuration looks like this:

``` shell
guest_os="windows"
disk_img="windows-11/disk.qcow2"
iso="windows-11/Win11_EnglishInternational_x64.iso"
fixed_iso="windows-11/virtio-win.iso"
tpm="on"
secureboot="on"
```

- `guest_os="windows"` instructs `quickemu` to optimise for Windows.
- `fixed_iso=` specifies the ISO image that provides VirtIO drivers.
- `tpm="on"` instructs `quickemu` to create a software emulated TPM
  device using `swtpm`.

### BIOS and EFI

Since Quickemu 2.1.0 `efi` is the default boot option. If you want to
override this behaviour then add the following line to you VM
configuration to enable legacy BIOS.

- `boot="legacy"` - Enable Legacy BIOS boot

### Tuning CPU cores, RAM & disks

By default, Quickemu will calculate the number of CPUs cores and RAM to
allocate to a VM based on the specifications of your host computer. You
can override this default behaviour and tune the VM configuration to
your liking.

Add additional lines to your virtual machine configuration:

- `cpu_cores="4"` - Specify the number of CPU cores allocated to the VM
- `ram="4G"` - Specify the amount of RAM to allocate to the VM
- `disk_size="16G"` - Specify the size of the virtual disk allocated to
  the VM

### Disk preallocation

Preallocation mode (allowed values: `off` (default), `metadata`,
`falloc`, `full`). An image with preallocated metadata is initially
larger but can improve performance when the image needs to grow.

Specify what disk preallocation should be used, if any, when creating
the system disk image by adding a line like this to your VM
configuration.

- `preallocation="metadata"`

### Remote disk images

`disk_img` accepts a network URI in addition to a file — QEMU's block
layer speaks the protocol natively, so no local image is created,
stated or lock-probed:

- `disk_img="iscsi://nas.local:3260/iqn.2024-01.local.nas:vm1/0"`
- `disk_img="rbd:vms/vm1"`
- `disk_img="nbd://nas.local:10809/export1"`

The remote store must be provisioned out of band (an iSCSI target,
a Ceph RBD pool, an NBD export) — quickemu never creates or resizes a
remote volume. iSCSI CHAP credentials may ride in the URI
(`user:pass@host`) but land in QEMU's argv — prefer
`iscsi_secret_file="/path"` (a 0600 file holding the secret): the
launcher emits `-object secret` + `-iscsi password-secret` instead,
keeping the password out of `ps`. Match
`disk_format` to the remote volume's format (`raw` is typical for
iSCSI/RBD LUNs). A remote `disk_img` counts as provisioned: installer
media (`iso`/`img`) detaches at boot like a used local disk. Before
launch the launcher probes the URI's TCP endpoint (`iscsi` 3260,
`nbd` 10809, `ssh` 22, `gluster` 24007 — or the explicit `:port`) and
warns when it does not answer; `rbd:` URIs carry no endpoint — reach
the monitors through Ceph's own config.

`extra_disks` accepts the same URIs: entries default to `raw` and a
`:format` suffix parses only when the tail is a known format word
(`qcow2`, `raw`, `vmdk`, `vdi`, `vhdx`), so `rbd:` option segments
are never misread as formats.

A remote transport failure at runtime (endpoint goes away, the LUN
disappears) surfaces through `--stats`: the `blockio` field carries
`query-block`'s per-device `io-status` — `ok`, `failed` or `nospace`.
Frontends can poll it for a disconnect indicator; QEMU does not retry
or reconnect a dead remote disk on its own. Once the endpoint is
back, `quickemu --vm VM.conf --reconnect-disks` re-opens every failed
block node (`blockdev-reopen`), which retries the remote transport —
exit 0 when all affected devices reopened, 1 while any still fails.

### CD-ROM disks

If you want to expose an ISO image from the host to guest add the
following line to the VM configuration:

- `fixed_iso="/path/to/image.iso"`

### Floppy disks

If you're like [Alan Pope](https://popey.com) you'll probably want to
mount a floppy disk image in the guest. To do so add the following line
to the VM configuration:

- `floppy="/path/to/floppy.img"`

### File Sharing

All File Sharing options will only expose `~/Public` (or localised
variations) for the current user to the guest VMs.

#### Samba 🐧 🍏 🪟

If `smbd` is available on the host, Quickemu will automatically enable
the built-in QEMU support for exposing a Samba share from the host to
the guest.

You can install the minimal Samba components on Ubuntu using:

``` shell
sudo apt install --no-install-recommends samba
```

If everything is set up correctly, the `smbd` address will be printed
when the virtual machine is started. For example:

     - smbd:     On guest: smb://10.0.2.4/qemu

If using a Windows guest, right-click on "This PC", click "Add a network
location", and paste this address, removing `smb:` and replacing forward
slashes with backslashes (in this example `\\10.0.2.4\qemu`).

#### SPICE WebDAV 🐧 🪟

- TBD

#### VirtIO-9P 🐧 🍏

- TBD

### Networking

#### Port forwarding

Add an additional line to your virtual machine configuration. For
example:

- `port_forwards=("8123:8123" "8888:80")`

In the example above:

- Port 8123 on the host is forwarded to port 8123 on the guest.
- Port 8888 on the host is forwarded to port 80 on the guest.

#### Disable networking

To completely disable all network interfaces in a guest VM add this
additional line to your virtual machine configuration:

- `network="none"`

#### Restricted networking

You can isolate the guest from the host (and broader network) using the
restrict option, which will restrict networking to just the guest and
any virtual devices.

This can be used to prevent software running inside the guest from
phoning home while still providing a network inside the guest. Add this
additional line to your virtual machine configuration:

- `network="restrict"`

#### IPv6 on user-mode networking

QEMU's `user`/slirp backend serves IPv4 only by default. Enable its
IPv6 stack (built-in `fec0::/64` with DHCPv6/SLAAC) with:

- `ipv6="on"`
- `ipv6_net="fd00::/64"` — optional explicit prefix (implies `ipv6`)

Applies to `network=""` and `network="restrict"`, and to `user` /
`restrict` entries in `extra_nics` (secondary NICs get the same IPv6
flags but never `hostname=` or hostfwd). Bridged and passt guests
already reach IPv6 through the host and ignore the flag.

### 802.1Q VLAN tagging (NET-07)

Managed networks created by `quickemu-net` run a VLAN-aware bridge
(`vlan_filtering`). Tag a NIC into a VLAN with either:

- `vlan="N"` — applies to the primary NIC when `network="qenet:NAME"`
- `qenet:NAME:N` — inline vid on `network=` or `extra_nics` entries
  (e.g. `extra_nics=("qenet:lab:20")`)

The tap gets VID N as PVID/untagged: guests on the same VID reach
each other, but are L2-isolated from other VIDs and from the VID-1
gateway/dnsmasq — configure tagged guests with static IPs or their
own DHCP. `vlan=` on a non-qenet network is a launch error, and VIDs
outside 1-4094 are rejected by `--validate`.

#### passt networking

[passt](https://passt.top/) provides unprivileged user-mode networking
as an alternative to QEMU's built-in `user` backend. It requires QEMU
10.1 or newer and the `passt` package installed on the host. Add this
additional line to your virtual machine configuration:

- `network="passt"`

#### Bridged networking

Connect your virtual machine to a preconfigured network bridge. Add an
additional line to your virtual machine configuration:

- `network="br0"`

If you want to have a persistent MAC address for the guest VM network
interface you can add `macaddr` to the virtual machine configuration. It
is applied to the guest NIC in user, restricted, passt and bridged
networking modes. QEMU requires that the MAC address is in the range:
**52:54:00:AB:00:00 - 52:54:00:AB:FF:FF**

So you can generate your own MAC addresses with:

- `macaddr="52:54:00:AB:51:AE"`

### USB redirection

Quickemu supports USB redirection via SPICE pass-through and host
pass-through.

**NOTE!** When a USB device is redirected from the host, it will not be
usable by host operating system until the guest redirection is stopped.
Therefore, do not redirect the input devices, such as the keyboard and
mouse, as it will be difficult (or impossible) to revert the situation.

#### SPICE redirection (recommended)

Using SPICE for USB pass-through is easiest as it doesn't require any
elevated permission:

Both `spicy` from
[spice-gtk](https://www.spice-space.org/spice-gtk.html) (*Input -\>
Select USB Devices for redirection*) and `remote-viewer` from
[virt-viewer](https://gitlab.com/virt-viewer/virt-viewer) (*File -\> USB
device selection*) support this feature.

- Start Quickemu with `--display spice` and then
- Select `Input` -\> `Select USB Device for redirection` from the menu
  to choose which device(s) you want to attach to the guest.
- \*\*`spicy` (default)
  - \*\*Select `Input` -\> `Select USB Device for redirection` from the
    menu to choose which device(s) you want to attach to the guest.
- \*\*`remote-viewer`
  - \*\*Select `File` -\> `USB device selection` from the menu to choose
    which device(s) you want to attach to the guest.

To ensure that this functionality works as expected, make sure that you
have installed the necessary SPICE Guest Tools on the virtual machine.

Automatic redirection of specific devices can be configured in the
configuration file by setting the `viewer_extra_args` variable.

For example (in the configuration file):

    viewer_extra_args="--spice-usbredir-redirect-on-connect=-1,0x1234,0x5678,-1,1"

Where `0x1234` and `0x5678` are example USB VID and PID, respectively.

The string format is described at:
<https://www.spice-space.org/usbredir.html#filter-string-format>.

##### Enabling SPICE redirection on NixOS

On NixOS, if you encounter this error:

    Error setting facl: Operation not permitted

Try setting [the following
option](https://search.nixos.org/options?channel=23.11&show=virtualisation.spiceUSBRedirection.enable&from=0&size=50&sort=relevance&type=packages&query=spiceusbredirec):

``` nix
virtualisation.spiceUSBRedirection.enable = true;
```

#### Host redirection (**NOT Recommended**)

**USB host redirection is not recommended**, it is provided purely for
backwards compatibility to older versions of Quickemu. Using SPICE is
preferred, see above.

Add an additional line to your virtual machine configuration. For
example:

- `usb_devices=("046d:082d" "046d:085e")`

In the example above:

- The USB device with vendor_id 046d and product_id 082d will be exposed
  to the guest.
- The USB device with vendor_id 046d and product_id 085e will be exposed
  to the guest.

### GPU passthrough

Pass a host GPU through to the guest using VFIO. The device must be in
an IOMMU group and bound to the `vfio-pci` driver. Requires IOMMU
enabled on the host (`intel_iommu=on` or `amd_iommu=on`). Multiple PCI
addresses can be given, space separated:

- `gpu_passthrough="0000:03:00.0 0000:03:00.1"`

`quickemu` will warn if no IOMMU groups are found or if a device is not
bound to `vfio-pci`.

If the USB devices are not writable, `quickemu` will display the
appropriate commands to modify the USB device(s) access permissions,
like this:

     - USB:      Host pass-through requested:
                  - Sennheiser Communications EPOS GTW 270 on bus 001 device 005 needs permission changes:
                    sudo chown -v user:root /dev/bus/usb/001/005
                    ERROR! USB permission changes are required 👆

### TPM

Since Quickemu 2.2.0 a software emulated TPM device can be added to
guest virtual machines. Just add `tpm="on"` to your VM configuration.
`quickget` will automatically add this line to Windows 11 virtual
machines.

## Lifecycle hooks (QE-438)

The four hook keys run shell commands (`sh -c`) at lifecycle points:

- `hook_pre_start` — in the launcher, before anything spawns at all:
  it runs ahead of the configure phase so even the companion daemons
  (swtpm, virtiofsd) never start when it fails. **Fail-closed**: a
  nonzero exit or timeout aborts the launch. Use for preconditions:
  host resource checks, mounts, network setup the guest depends on.
- `hook_post_start` — after the start liveness probe passes. Warn-only:
  the VM is already running, a failing hook never un-launches it.
- `hook_pre_stop` — before user-initiated stops (`--stop`, `--kill`,
  `--shutdown`, `--powerdown`). Warn-only by design: a broken hook must
  never brick your ability to stop your own VM. Does not fire when the
  guest powers itself off or crashes — nothing initiated that stop.
- `hook_post_stop` — fired by the reaper when the QEMU process is
  confirmed gone, **however it died** (quit, kill, ACPI shutdown, guest
  poweroff, crash) — exactly once per real stop. The conf is read at
  death time, so hooks added while the VM ran still fire. Output lands
  in the VM log. Warn-only.

Every hook receives `QE_HOOK_EVENT` (pre_start|post_start|pre_stop|
post_stop), `QE_VM_NAME`, `QE_VM_DIR` and `QE_VM_CONF` in its
environment, runs with the VM directory as working directory, and
inherits the caller's stdout/stderr. `hook_timeout` caps each hook in
seconds (default 30) — raise it for backup-style hooks. Setting the
environment variable `QE_NO_HOOKS` disables every hook everywhere —
the escape hatch when a fail-closed pre_start hook itself is broken
(the abort error mentions it).

Hooks never run in plan mode or under `--dry-run`. Keep in mind a
.conf with hooks is executable code: only launch confs you trust.

# AUTHORS

Written by Martin Wimpress.

# BUGS

Submit bug reports online at:
<https://github.com/quickemu-project/quickemu/issues>

# SEE ALSO

Full sources at: <https://github.com/quickemu-project/quickemu>

quickget(1), quickemu(1), quickgui(1)
