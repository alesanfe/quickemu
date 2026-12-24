---
author: Martin Wimpress
date: February 2, 2026
footer: quickemu
header: Quickemu User Manual
section: 1
title: QUICKEMU
---

# NAME

quickemu - A quick VM builder and manager

# SYNOPSIS

**quickemu** \[*OPTION*\]...

# DESCRIPTION

**quickemu** will create and run highly optimised desktop virtual
machines for Linux, macOS and Windows

# OPTIONS

**--vm**
:   vm configuration file

You can also pass optional parameters

**--access**
:   Enable remote spice access support. 'local' (default), 'remote',
    'clientipaddress'

**--braille**
:   Enable braille support. Requires SDL.

**--cpu-pinning \<mapping\>**
:   Choose which host cores correspond to which guest cores
    (comma-separated, e.g. 0,2,4,6)

**--delete-disk**
:   Delete the disk image and EFI variables

**--delete-plan**
:   Show what '--delete-vm' would remove without changing anything. Prints a
    'planId' (sha256 of the canonical resource list); pass it to '--delete-vm'
    via '--plan-id' so deletion refuses to run if the filesystem changed
    meanwhile (DELETE_PLAN_STALE).

**--plan-id \<sha256:...\>**
:   Verify '--delete-vm' against the planId printed by '--delete-plan'.
    Rejects stale plans (files added/modified after the plan was made).

**--delete-vm**
:   Delete the entire VM and its configuration. Requires the VM stopped and
    confines deletion to the VM directory resolved under the conf directory.

**--delete-shortcut**
:   Delete the desktop shortcut for this VM

**--display**
:   Select display backend. 'gtk' (default), 'sdl', 'cocoa', 'vnc', 'none',
    'spice' or 'spice-app'

**--fullscreen**
:   Starts VM in full screen mode (Ctl+Alt+f to exit)

**--ignore-msrs-always**
:   Configure KVM to always ignore unhandled machine-specific registers

**--ignore-tsc-warning**
:   Skip the TSC stability warning for macOS guests on AMD hosts

**--kill**
:   Kill the VM process if it is running

**--shutdown**
:   Request a graceful ACPI shutdown via the monitor (system_powerdown)

**--wol**
:   Send a Wake-on-LAN magic packet to the guest MAC; requires a bridged
    network ('user-mode' cannot deliver broadcast packets)

**--reset**
:   Hard reset the VM via the monitor (system_reset)

**--status**
:   Show whether the VM is running, paused, stale or stopped

    The JSON data carries guest.agentState (QE-361/362 closed
    vocabulary): off — VM not running; active — agent answers;
    absent — running VM with no agent answer (install
    qemu-guest-agent); no-channel — launched without the channel;
    unknown — paused/transitional. Probing is skipped when
    undecidable, so a paused VM never stalls the status call.


**--host-info**
:   Print the machine-readable host inventory in the JSON envelope:
    kernel, arch, CPU (vendor, model, cores, threads, virtualization
    flags), memory (total and available), KVM, QEMU, firmware and
    dependency availability — plus the Host Capability Report: a
    `features` matrix where every capability (hardware acceleration,
    EFI, Secure Boot, TPM, USB passthrough, SPICE viewers, VirGL,
    shared folders, Samba, networking modes, audio, disk tooling)
    reports `available` and, when not, a machine-stable `reason` code
    and an actionable `howTo` hint — the report explains WHY a feature
    is missing (CPU virt disabled in firmware vs. kvm module unloaded
    vs. permission denied vs. nested-virt-unavailable inside a VM)
    instead of merely listing absent dependencies. `accel` resolves the
    acceleration the launcher would actually use (kvm/hvf/tcg).

**--batch** \<op\> [--dry-run] \<conf...\>
:   Apply one lifecycle operation to several VMs in a single invocation:
    'start', 'shutdown', 'stop', 'kill', 'pause', 'resume', 'reset',
    'restart' or 'status', with the VM confs positional. Execution is
    sequential and always continue-on-error — every VM runs through the
    normal single-VM engine (locks, state machine, journal) and the
    result enumerates each one, so nothing is silently skipped. Exit 0
    when all succeed, 1 when any fails, 2 on usage errors. With
    '--format json' a single batch envelope carries per-VM rows with
    the child operation's error code and message; '--dry-run' forwards
    to every child, validating the whole batch without writing.

**--disk-convert** \<format\>
:   Convert the VM's disk image to another format
    ('qcow2', 'raw', 'vmdk', 'vdi', 'vhdx' or 'qed'). The converted image
    is a new file beside the source — the original is never modified or
    removed — and the conf repoints disk_img/disk_format only after a
    successful conversion. The VM must be stopped. LUKS-encrypted disks
    are refused (conversion would write plaintext), same-format requests
    point at '--disk-compact', an existing target is never clobbered,
    and a backing-chained source flattens into the target. With
    '--dry-run', print the conversion plan without writing.

**--migrate-conf**
:   Write '<vm>.toml' next to the .conf: a declarative migration produced
    WITHOUT executing the config. The original is never modified.

**--op-status \<id\>**
:   Print the state of an async operation (export/import/clone records an
    operationId under <vmdir>/ops/ while it runs).

**--inspect-conf**
:   Print the VM configuration values as parsed data — the Go backend
    never executes .conf contents.

**--check-host**
:   Compare the VM configuration requirements against host capabilities
    without starting anything (RAM fit, vCPU overcommit, firmware/TPM
    prerequisites, cross-arch TCG, hugepages pool, display session).
    Rows explain WHY a requirement fails and how to fix it; exit status
    is non-zero when the VM is not runnable as configured.


**--capabilities**
:   Print the machine-readable capability descriptor (JSON)

**--disk-audit**
:   Inventory-wide disk analysis: broken backing chains (QE-172),
    orphan images (QE-173), disks shared by several VMs (QE-189) and
    per-disk actual/virtual sizing with compaction candidates (QE-191).
    Exit status is non-zero when broken chains or unreadable images
    are found; sharing and orphans are informational.


**--format human|json**
:   Output format for '--status', '--list-vms', '--snapshot' and '--dry-run'
    (default: human)

**--port-forward-list** / **--port-forward-add** *rule* / **--port-forward-remove** *rule*
:   Manage persistent port forwards in the conf (QE-258). Rules are
    host:guest[/tcp|/udp] — a bare pair forwards both protocols.
    Overlapping-protocol collisions on one host port are rejected;
    mutations are atomic, style-preserving and apply at next boot.
    add/remove honor --dry-run.

**--check-ports**
:   Diagnose broken port-forward rules (QE-265): inert rules on
    network modes that never render them, malformed tokens,
    same-conf and cross-VM host-port collisions, and host ports
    occupied by foreign processes — severity and remediation per row,
    rc 1 when error-severity findings exist.

**--create-disk** *name:size[:format]*
:   Create a secondary disk image in the VM directory (QE-174/188).
    The name must be a bare filename — slashes and spaces are
    rejected because extra_disks is space-separated; sizes take the
    qemu-img suffix; format defaults to qcow2 (raw, vmdk, vdi, vhdx
    accepted — the launcher's own vocabulary). Existing files are never overwritten. Honors
    --dry-run.

**--attach-disk** *path[:format]* / **--detach-disk** *path*
:   Add or remove a secondary disk in the conf's extra_disks list,
    applied at next boot. Attach validates the image parses
    (qemu-img info; remote URIs pass through), rejects duplicates
    and the VM's own disk_img. Detach matches by path part and
    always keeps the image file. Conf mutations are atomic and
    style-preserving; both honor --dry-run.


**--pause**
:   Pause the running VM (QEMU monitor stop)

**--resume**
:   Resume a paused VM (QEMU monitor cont)

**--migrate \\<uri\\>** [**--migrate-blk**]
:   Live-migrate the running guest to a peer QEMU listening with
    '--incoming <uri>' (e.g. 'tcp:host:4444'). The disk image must be
    reachable from both sides (shared storage or a pre-copied image at
    the same path) unless '--migrate-blk' requests a full block copy.
    On completion the source QEMU exits and the destination owns the
    guest. Timeout: 'QE_MIGRATE_TIMEOUT_SEC' (default 30 min).

**--migrate-status**
:   Show the live-migration status and progress percentage.

**--incoming \\<uri\\>**
:   Launch QEMU already listening for an incoming live migration on
    'tcp:host:port', 'unix:path' or 'rdma:host:port'. Mutually
    exclusive with 'resume_from='/'loadvm='.

**--screenshot \\<file.ppm|file.png\\>**
:   Save a screenshot via the QEMU monitor. PNG requires ImageMagick or netpbm.

**--clone \\<newname\\>**
:   Clone this VM (config, firmware vars, TPM state). The disk becomes a qcow2 backing-file overlay; combine with '--full' to copy it instead. An explicit 'macaddr'/'mac_addr'/'extra_macs' in the source conf is regenerated for the clone — two guests must never answer the same network address — so pin a specific one in the clone's conf afterwards if needed.

**--full**
:   With '--clone', copy the disk fully instead of using a backing file

**--disk \\<op\\>**
:   Unified disk operation — the '--snapshot'-style grammar for every disk verb: 'compact', 'convert \<fmt\>', 'resize \<sz\>', 'resize-commit', 'check', 'repair'. A pure alias of the individual '--disk-*' flags below: both spellings share locks, dry-run plans and error codes

**--disk-resize \\<size\\>**
:   Resize the VM disk (e.g. 32G). Grow the partition/filesystem inside the guest afterwards.

**--resize-commit**, **--disk-resize-commit**
:   Commit the VM disk's changes back into its backing file
    (qemu-img commit) — the inverse operation of an external snapshot.
    The VM must be stopped. With `--dry-run`, inspect the backing chain
    and report the commit plan without touching any image.

**--disk-compact**
:   Reclaim unused space in the disk image (qemu-img convert)

**--disk-check**
:   Check the disk image for errors (qemu-img check)

**--disk-repair**
:   Repair the disk image (qemu-img check --repair)

**--luks-rekey**
:   Rotate the LUKS master key on an encrypted disk (requires the VM
    stopped; keeps a recovery copy until verified)

**--export \\<file.tar.gz\\>**
:   Export the VM (conf + files) to an archive for moving between hosts

**--import \\<file.tar.gz\\>**
:   Import a VM exported with '--export'

**--ova-export \\<file.ova\\>**
:   Export the VM as an OVA appliance (OVF manifest + VMDK stream)

**--ova-import \\<file.ova\\>**
:   Import an OVA appliance into a quickemu VM

**--rename \\<newname\\>**
:   Rename this VM (conf file and directory)

**--send-keys \\<combo\\>**
:   Send keys to the VM via the monitor (e.g. ctrl-alt-delete)

**--type \\<text\\>**
:   Type text into the VM via monitor sendkey

**--list-vms**
:   List VM configurations in the current directory with their state

**--doctor**
:   Check the VM configuration against host capabilities

**--autostart**
:   Create a systemd user unit to autostart this VM at login

**--usb-passthrough \\<vid:pid\\>**
:   Pass a host USB device to the guest (e.g. 046d:c52b)

**--dry-run**, **--echo**
:   `--echo` is the long-standing alias for `--dry-run`. Print the QEMU
    command line without starting the VM. Port and vsock-CID
    choices in that launch plan are probes only: no reservations, VM/socket
    scaffolding, SPICE TLS material, managed-network TAPs or derivative CLI
    override configuration is written. When combined with a supported
    filesystem operation, validate the operation and print its plan without
    modifying files, locks, journals or VM state: `--delete-vm`, bare
    `--trash`, `--delete-disk`, `--disk-resize`, `--resize-commit`,
    `--compact`, `--luks-rekey`, `--export`, `--clone`, `--linked-clone`,
    `--rename`, `--move`, `--backup`/`--backup-restore`/`--backup-prune`,
    `--import`, `--ova-import`/`--ova-export`, `--autostart`,
    `--shortcut`/`--delete-shortcut`, `--trash-empty`/`--trash-restore`,
    `--wol`, `--snapshot-policy`, `--migrate-conf` and the `--snapshot`
    family (create/apply/delete/rename/fork/export/desc/consolidate,
    including `--memory` vmstate operations). Mutating operations without a
    dry-run plan — live-guest operations such as device hotplug, monitor
    commands and incremental backup, plus `config set` — fail closed with
    DRY_RUN_UNSUPPORTED.

**--offline**
:   Override all network settings and start the VM offline

**--shortcut**
:   Create a desktop shortcut

**--snapshot apply \<tag\>**
:   Apply/restore a snapshot. External-branch applies pre-verify the
    target backing chain (a broken chain refuses with rc 1 instead of
    corrupting the next boot), mutate the conf atomically and re-read
    the post-state — the JSON envelope carries verified: true.

**--snapshot create \<tag\>**
:   Create a snapshot.

**--snapshot delete \<tag\>**
:   Delete a snapshot.

**--snapshot fork \<parent\> \<new\>**
:   Branch a new external snapshot off an existing external snapshot
    and switch onto it. Internal qcow2 snapshots cannot be fork
    parents — apply one first, then 'snapshot create --external'.

**--snapshot info**
:   Show disk/snapshot info.

**--snapshot list**
:   List snapshots ('--format json' emits the schema v1 contract).

**--snapshot export \<tag\> \<dir\> \[--linked\]**
:   Materialise a snapshot as a standalone VM directory: fresh
    'disk.qcow2' plus a copy of the conf with 'disk_img' repointed.
    The VM must be stopped. '--linked' keeps an external snapshot's
    file as the qcow2 backing (fast, depends on the source file
    staying put); internal snapshots cannot be linked and are refused.

**--snapshot rename \<old\> \<new\>**
:   Rename a snapshot tag.

**--snapshot desc \<tag\> \<text\>**
:   Set or clear a snapshot's stored description.

**--status-quo**
:   Do not commit any changes to disk/snapshot.

**--stop**
:   Stop the VM via the QMP 'quit' command

**--restart**
:   Shutdown then start the VM again

**--linked-clone \<dir\>**
:   Clone to another directory, sharing the source disk as a backing file

**--into \<dir\>**
:   Destination directory for '--clone' (defaults to the current directory)

**--move \<dir\>**
:   Move the entire VM directory to a new location

**--backup**
:   Write a timestamped copy of the disk image next to the VM

**--backup-list**
:   List available backups for this VM

**--backup-verify \<file\>**
:   Verify a backup archive's manifest and checksums

**--backup-restore \<file\>**
:   Restore the disk image from a backup

**--backup-prune \[n\]**
:   Keep only the newest n backups

**--trash**
:   With '--delete-vm', move the VM to trash instead of deleting

**--trash-list**
:   List trashed VMs

**--trash-restore \<vm\>**
:   Restore a trashed VM to its origin directory

**--trash-empty**
:   Permanently delete all trashed VMs

**--snapshot tree**
:   Show the snapshot backing-file tree

**--snapshot verify**
:   Verify snapshot backing-file chain integrity

**--hotplug-usb \<vid:pid\>**
:   Hotplug a USB device into the running VM

**--hotplug-disk \<file\>**
:   Hotplug a disk image into the running VM

**--hotunplug \<id\>**
:   Remove a hotplugged device from the running VM

**--persist**
:   With hotplug actions, also write the device to the conf/TOML

**--spice-console**
:   Attach a SPICE viewer to the running VM

**--vnc**
:   Launch a VNC client attached to the VM's vnc_listen

**--publicdir**
:   Open the configured public_dir with the file manager

**--serial-console**
:   Attach to the VM serial console (telnet)

**--monitor-console**
:   Attach to the QEMU monitor console (telnet)

**--events \[n\]**
:   Stream VM lifecycle events (JSONL), last n entries

**--op-list**
:   List recorded async operations for this VM

**--op-watch \<id\>**
:   Follow an async operation's progress stream

**--op-cancel \<id\>**
:   Request cancellation of a running operation. The worker registered
    in the journal receives SIGTERM and aborts promptly: in-flight
    converter subprocesses are killed, partial output (truncated
    archives, half-imported VM directories) is removed and the journal
    is confirmed `cancelled` — a cancelled operation never completes
    silently behind the user's back. Cancellation is best-effort before
    the operation's commit point; an operation that finished first
    reports completion, and terminal journal states never flip back

**--inventory**
:   List all VM directories on the host

**--vfio-scan**
:   Scan host GPUs/IOMMU groups for VFIO passthrough candidates

**--usb-list**
:   List host USB devices with the vid:pid spellings `usb_devices=(...)`
    consumes. Reads Linux sysfs directly (no lsusb dependency); hosts
    without USB visibility (WSL without usbipd, macOS) fail closed with
    `USB_ENUM_UNAVAILABLE` and a reason

**--stats**
:   Print VM resource-usage statistics

**--plugins / --plugin \<n\>**
:   List/invoke conf-template marketplace plugins

**--profile \<name\>**
:   Apply a hardware profile preset to the conf. Resolution: a user profile in $XDG_CONFIG_HOME/quickemu/profiles/<name>.conf shadows the built-in of the same name; conf keys always win over profile keys

**--profile-list**
:   List every resolvable hardware profile with its origin (user or built-in) and keys

**--profile-save \<name\>**
:   Save the current VM's hardware keys (ram, cpu_cores, video, network, tpm, ...) as a reusable user profile — disk/iso paths and runtime knobs are never captured

**--profile-export** *name*
:   Print the hardware profile as a re-importable conf fragment
    (built-ins export as customization templates).

**--profile-import** *file*
:   Validate and install a conf-format profile file; the profile
    name derives from the file base name. Invalid profiles are
    refused before touching the profile directory.


**--profile-delete \<name\>**
:   Delete a user profile. Built-ins are immutable — shadow one by saving a user profile of the same name

**--profile-diff**
:   Compare the VM hardware keys against its registered profile —
    drift rows (conf overrides profile), customizations and inherited
    defaults, with --format json for the vm.profile-diff envelope.

**--profile-restore**
:   Remove drifted hardware keys from the conf so profile defaults
    apply again (conf-wins merge). Honors --dry-run; style-preserving.


**--viewer \<viewer\>**
:   Choose an alternative SPICE viewer. @Options: 'spicy' (default),
    'remote-viewer', 'none'

**--width \<width\>**
:   Set VM screen width; requires '--height'

**--height \<height\>**
:   Set VM screen height; requires '--width'

**--ssh-access**
:   Enable remote ssh access support. 'local' (default), 'remote',
    'clientipaddress'

**--ssh-port \<port\>**
:   Set SSH port manually

**--spice-port \<port\>**
:   Set SPICE port manually

**--public-dir \<path\>**
:   Expose share directory. @Options: '' (default: xdg-user-dir
    PUBLICSHARE), '<directory>', 'none'

**--monitor \<type\>**
:   Set monitor connection type. @Options: 'socket' (default), 'telnet',
    'none'

**--monitor-telnet-host \<ip/host\>**
:   Set telnet host for monitor. (default: 'localhost')

**--monitor-telnet-port \<port\>**
:   Set telnet port for monitor. (default: '4440')

**--monitor-cmd \<cmd\>**
:   Send command to monitor if available. (Example: system_powerdown)

**--reconnect-disks**
:   Re-open every block device whose io-status is failed/nospace
    (`blockdev-reopen` per node) — retries dead remote-disk transports
    (nbd/iscsi/rbd). Exit 0 when all failed devices reopened.

**--serial \<type\>**
:   Set serial connection type. @Options: 'socket' (default), 'telnet',
    'none'

**--serial-telnet-host \<ip/host\>**
:   Set telnet host for serial. (default: 'localhost')

**--serial-telnet-port \<port\>**
:   Set telnet port for serial. (default: '6660')

**--keyboard \<type\>**
:   Set keyboard. @Options: 'usb' (default), 'ps2', 'virtio'

**--keyboard_layout \<layout\>**
:   Set keyboard layout: 'en-us' (default)

**--mouse \<type\>**
:   Set mouse. @Options: 'tablet' (default), 'ps2', 'usb', 'virtio'

**--usb-controller \<type\>**
:   Set usb-controller. @Options: 'ehci' (default), 'xhci', 'none'

**--sound-card \<type\>**
:   Set sound card. @Options: 'intel-hda' (default), 'ac97', 'es1370',
    'sb16', 'usb-audio', 'virtio-sound-pci', 'none'

**--sound-duplex \<type\>**
:   Set sound card duplex. @Options: 'hda-micro' (default: speaker/mic),
    'hda-duplex' (line-in/line-out), 'hda-output' (output-only)

**--extra_args \<arguments\>**
:   Pass additional arguments to qemu

**--version**
:   Print version. With '--format json' (either argument order) emits the v1 envelope 'cli.version' carrying version/schemaVersion/tool; human mode keeps the bare version string

# EXAMPLES

**quickemu --vm ubuntu-mate-22.04.conf**
:   Launches the VM specified in the file *ubuntu-mate-22.04.conf*

# Introduction

**Quickemu** is a wrapper for the excellent
[QEMU](https://www.qemu.org/) that automatically *"does the right
thing"* when creating virtual machines. No requirement for exhaustive
configuration options. You decide what operating system you want to run
and Quickemu takes care of the rest 🤖

- `quickget` **automatically downloads the upstream OS** and creates the
  configuration 📀
- `quickemu` enumerates your hardware and launches the virtual machine
  with the **optimum configuration best suited to your computer** ⚡️

The original objective of the project was to [enable quick testing of
Linux
distributions](https://github.com/quickemu-project/quickemu/wiki/02-Create-Linux-virtual-machines)
where the virtual machines and their configuration can be stored
anywhere (such as external USB storage or your home directory) and no
elevated permissions are required to run the virtual machines.

**Today, Quickemu includes comprehensive support for
[macOS](https://github.com/quickemu-project/quickemu/wiki/03-Create-macOS-virtual-machines),
[Windows](https://github.com/quickemu-project/quickemu/wiki/04-Create-Windows-virtual-machines)**,
most of the BSDs, novel non-Linux operating systems such as FreeDOS,
Haiku, KolibriOS, OpenIndiana, ReactOS, and more.

# Features

- Host support for **Linux and macOS**
- **macOS** Sequoia, Sonoma, Ventura, Monterey, Big Sur, Catalina &
  Mojave
- **Windows** 10 and 11 including TPM 2.0
- **Windows Server** 2022 2019 2016
- **ARM64 guest support** for running aarch64 VMs (native on ARM hosts,
  emulated on x86_64)
- [Ubuntu](https://ubuntu.com/desktop) and all the **[official Ubuntu
  flavours](https://ubuntu.com/download/flavours)**
- **Over 2500 operating system editions** across ~370 OS families!
- Full SPICE support including host/guest clipboard sharing
- VirtIO-webdavd file sharing for Linux and Windows guests
- VirtIO-9p file sharing for Linux and macOS guests
- [QEMU Guest Agent support](https://wiki.qemu.org/Features/GuestAgent);
  provides access to a system-level agent via standard QMP commands
- Samba file sharing for Linux, macOS and Windows guests (*if `smbd` is
  installed on the host*)
- VirGL acceleration
- USB device pass-through
- Smartcard pass-through
- Automatic SSH port forwarding to guests
- Network port forwarding
- Full duplex audio
- Braille support
- EFI (with or without SecureBoot) and Legacy BIOS boot

## As featured on [Linux Matters](https://linuxmatters.sh) podcast!

The presenters of Linux Matters 🐧🎙️ are the creators of each of the
principal Quickemu projects. We discussed Quickemu's 2024 reboot in
[Episode 30 - Quickemu Rising From the
Bashes](https://linuxmatters.sh/30).
<!-- and in [Episode 32 - Quick, quicker, quickest](https://linuxmatters.sh/32) [Martin](https://github.com/flexiondotorg) unveils macOS host support for [**Quickemu**](https://github.com/quickemu-project/quickemu), [Mark](https://github.com/marxjohnson) explains the origins of the [**Quickgui**](https://github.com/quickemu-project/quickgui) desktop app and upcoming improvements, and [Alan](https://github.com/popey) debuts [**Quicktest**](https://github.com/quickemu-project/quicktest); a framework for automatically testing operating systems via Quickemu -->

<div align="center">

<a href="https://linuxmatters.sh" target="_blank"><img src="https://github.com/wimpysworld/nix-config/raw/main/.github/screenshots/linuxmatters.png" alt="Linux Matters Podcast"/></a>
<br /> <em>Linux Matters Podcast</em>

</div>

Quickemu is a compiled Go binary — it has **no interpreter or shell
requirements** (no bash, jq, curl, python3 or socat). When installing
from source, you only need the QEMU ecosystem it orchestrates:

- [QEMU](https://www.qemu.org/) (*6.0.0 or newer*) **with GTK, SDL,
  SPICE & VirtFS support**, plus `qemu-img` (`qemu-utils`)
- [EDK II](https://github.com/tianocore/edk2) — UEFI/OVMF firmware
- [swtpm](https://github.com/stefanberger/swtpm) — TPM 2.0 emulation
- [zsync](http://zsync.moria.org.uk/) — delta-synced downloads
- [virtiofsd](https://gitlab.com/virtio-fs/virtiofsd) — VirtFS directory sharing
- [samba](https://www.samba.org/) — SMB-based file sharing (`-net user,smb`)
- [spicy](https://gitlab.freedesktop.org/spice/spice-gtk) / `remote-viewer` — SPICE viewer
- `qemu-bridge-helper` — bridged networking (usually shipped with QEMU)
- [xdg-user-dirs](https://www.freedesktop.org/wiki/Software/xdg-user-dirs/) — default download dirs
- `ssh` client — `--ssh-access` attach

For Ubuntu, Debian, Fedora, Arch and NixOS hosts the native packaging or
[ppa](https://launchpad.net/~flexiondotorg/+archive/ubuntu/quickemu),
[AUR](https://aur.archlinux.org/packages/quickemu) or
[nix](https://github.com/NixOS/nixpkgs/tree/master/pkgs/development/quickemu)
packaging will take care of the dependencies. For other host
distributions or operating systems it will be necessary to install the
above requirements or their equivalents.

These examples may save a little typing:

#### Install requirements on Debian hosts

These should be handled by dependencies in Trixie and later. For earlier
versions (and their derivatives):

``` shell
sudo apt-get install ovmf qemu-utils qemu-system-x86 qemu-system-gui samba spice-client-gtk swtpm-tools virtiofsd xdg-user-dirs zsync
```

#### Install requirements on Fedora hosts

These are handled natively for Fedora 41 on. For earlier versions:

``` shell
sudo dnf install edk2-tools qemu samba spice-gtk-tools swtpm virtiofsd xdg-user-dirs zsync
```

### Install requirements on Gentoo

Please note that you may have to use `sys-firmware/edk2-ovmf` instead of
`sys-firmware/edk2-ovmf-bin` - depending on how your system is
configured.

``` shell
sudo emerge --ask --noreplace app-emulation/qemu \
 sys-firmware/edk2-ovmf-bin \
 net-fs/samba \
 app-emulation/spice \
 app-crypt/swtpm \
 app-emulation/virtiofsd \
 x11-misc/xdg-user-dirs \
 net-misc/zsync
```

#### Install requirements on macOS hosts

Install the Quickemu requirements using brew:

``` shell
brew install qemu samba swtpm zsync
```

Now clone the project:

``` shell
git clone https://github.com/quickemu-project/quickemu
cd quickemu
```

## [Alternative Frontends](https://github.com/quickemu-project/quickemu/wiki/07-Alternative-frontends)

### Quickgui

While `quickemu` and `quickget` are designed for the terminal, a
graphical user interface is also available:

- **[Quickgui](https://github.com/quickemu-project/quickgui)** by [Mark
  Johnson](https://github.com/marxjohnson) and [Yannick
  Mauray](https://github.com/ymauray).

To install Quickgui on Ubuntu:

``` shell
sudo add-apt-repository ppa:yannick-mauray/quickgui
sudo apt update
sudo apt install quickgui
```

Many thanks to [Luke Wesley-Holley](https://github.com/Lukewh) and
[Philipp Kiemle](https://github.com/daPhipz) for creating the
**[Quickemu icons](https://github.com/Lukewh/quickemu-icons)** 🎨

## Creating Linux guests 🐧

### Ubuntu

`quickget` will automatically download an Ubuntu release and create the
virtual machine configuration.

``` shell
quickget ubuntu 22.04
quickemu --vm ubuntu-22.04.conf
```

- Complete the installation as normal.
- Post-install:
  - Install the SPICE agent (`spice-vdagent`) in the guest to enable
    copy/paste and USB redirection
    - `sudo apt install spice-vdagent`
  - Install the SPICE WebDAV agent (`spice-webdavd`) in the guest to
    enable file sharing.
    - `sudo apt install spice-webdavd`

### Ubuntu daily-live images

`quickget` can also download/refresh daily-live images via `zsync` for
Ubuntu developers and testers.

``` shell
quickget ubuntu daily-live
quickemu --vm ubuntu-daily-live.conf
```

You can run `quickget ubuntu daily-live` to refresh your daily
development image as often as you like, it will even automatically
switch to a new series.

### Ubuntu Flavours

All the official Ubuntu flavours are supported, just replace `ubuntu`
with your preferred flavour.

The project
[wiki](https://github.com/quickemu-project/quickemu/wiki/02-Create-Linux-virtual-machines)
may have further information.

- `edubuntu` (Edubuntu)
- `kubuntu` (Kubuntu)
- `lubuntu` (Lubuntu)
- `ubuntu-budgie` (Ubuntu Budgie)
- `ubuntucinnamon` (Ubuntu Cinnamon)
- `ubuntukylin` (Ubuntu Kylin)
- `ubuntu-mate` (Ubuntu MATE)
- `ubuntu-server` (Ubuntu Server)
- `ubuntustudio` (Ubuntu Studio)
- `ubuntu` (Ubuntu)
- `ubuntu-unity` (Ubuntu Unity)
- `xubuntu` (Xubuntu)

You can also use `quickget` with advanced options :

``` text
   --arch           <arch>                    : Set architecture (arm64, aarch64, amd64, x86_64)
   --download       <os> <release> [edition]  : Download image; no VM configuration
   --create-config  <os> [path/url] [flags]   : Create VM config for an OS image
   --open-homepage  <os>                      : Open homepage for the OS
   --show           [os]                      : Show OS information
   --version                                  : Show version
   --help                                     : Show this help message
------------------------------------ Flags -------------------------------------
--create-config:
  --disable-unattended                        : Force quickget not to set up an unattended installation
-------------------------- For testing & development ---------------------------
   --url            [os] [release] [edition]  : Show image URL(s)
   --check          [os] [release] [edition]  : Check image URL(s)
   --check-all-arch [os] [release] [edition]  : Check downloads for all architectures (amd64 and arm64)
   --list                                     : List all supported systems
   --list-csv                                 : List everything in csv format
   --list-json                                : List everything in json format
```

Here are some typical uses

``` shell
    # show an OS ISO download URL for {os} {release} [edition]
    quickget --url fedora 38 Silverblue
    # test if an OS ISO is available for {os} {release} [edition]
    quickget --check nixos unstable plasma5
    # open an OS distribution homepage in a browser
    quickget --open-homepage  ubuntu-mate
    # Only download image file into current directory, without creating VM
    quickget --download elementary 7.1
```

The `--url`, `--check`, and `--download` options are fully functional
for all operating systems, including Windows and macOS.

Further information is available from the project
[wiki](https://github.com/quickemu-project/quickemu/wiki/06-Advanced-quickget-features)

### Other Operating Systems

`quickget` also supports:

- `alma` (AlmaLinux)
- `alpine` (Alpine Linux)
- `android` (Android x86)
- `antix` (Antix)
- `archcraft` (Archcraft)
- `archlinux` (Arch Linux)
- `artixlinux` (Artix Linux)
- `azurelinux` (Azure Linux)
- `batocera` (Batocera)
- `bazzite` (Bazzite)
- `biglinux` (BigLinux)
- `blendos` (BlendOS)
- `bodhi` (Bodhi)
- `bunsenlabs` (BunsenLabs)
- `cachyos` (CachyOS)
- `centos-stream` (CentOS Stream)
- `chimeralinux` (Chimera Linux)
- `crunchbang++` (Crunchbangplusplus)
- `debian` (Debian)
- `deepin` (Deepin)
- `devuan` (Devuan)
- `dragonflybsd` (DragonFlyBSD)
- `easyos` (EasyOS)
- `elementary` (elementary OS)
- `endeavouros` (EndeavourOS)
- `endless` (Endless OS)
- `fedora` (Fedora)
- `freebsd` (FreeBSD)
- `freedos` (FreeDOS)
- `garuda` (Garuda Linux)
- `gentoo` (Gentoo)
- `ghostbsd` (GhostBSD)
- `gnomeos` (GNOME OS)
- `guix` (Guix)
- `haiku` (Haiku)
- `kali` (Kali)
- `kdeneon` (KDE Neon)
- `kolibrios` (KolibriOS)
- `linuxlite` (Linux Lite)
- `linuxmint` (Linux Mint)
- `lmde` (Linux Mint Debian Edition)
- `maboxlinux` (Mabox Linux)
- `mageia` (Mageia)
- `manjaro` (Manjaro)
- `mxlinux` (MX Linux)
- `netboot` (netboot.xyz)
- `netbsd` (NetBSD)
- `nitrux` (Nitrux)
- `nixos` (NixOS)
- `nwg-shell` (nwg-shell)
- `openbsd` (OpenBSD)
- `openindiana` (OpenIndiana)
- `opensuse` (openSUSE)
- `oraclelinux` (Oracle Linux)
- `parrotsec` (Parrot Security)
- `pclinuxos` (PCLinuxOS)
- `peppermint` (PeppermintOS)
- `popos` (Pop!\_OS)
- `porteus` (Porteus)
- `primtux` (PrimTux)
- `proxmox-ve` (Proxmox VE)
- `pureos` (PureOS)
- `reactos` (ReactOS)
- `rebornos` (RebornOS)
- `rockylinux` (Rocky Linux)
- `siduction` (Siduction)
- `slackware` (Slackware)
- `slax` (Slax)
- `slint` (Slint)
- `slitaz` (SliTaz)
- `solus` (Solus)
- `sparkylinux` (SparkyLinux)
- `spirallinux` (SpiralLinux)
- `tails` (Tails)
- `tinycore` (Tiny Core Linux)
- `trisquel` (Trisquel)
- `tuxedo-os` (Tuxedo OS)
- `vanillaos` (Vanilla OS)
- `void` (Void Linux)
- `zorin` (Zorin OS)

### [Custom Linux guests](https://github.com/quickemu-project/quickemu/wiki/02-Create-Linux-virtual-machines#manually-create-linux-guests)

Or you can download a Linux image and manually create a VM
configuration.

- Download a .iso image of a Linux distribution
- Create a VM configuration file; for example `debian-bullseye.conf`

``` shell
guest_os="linux"
disk_img="debian-bullseye/disk.qcow2"
iso="debian-bullseye/firmware-11.0.0-amd64-DVD-1.iso"
```

- Use `quickemu` to start the virtual machine:

``` shell
quickemu --vm debian-bullseye.conf
```

- Complete the installation as normal.
- Post-install:
  - Install the SPICE agent (`spice-vdagent`) in the guest to enable
    copy/paste and USB redirection.
  - Install the SPICE WebDAV agent (`spice-webdavd`) in the guest to
    enable file sharing.

## Supporting old Linux distros

If you want to run an old Linux , from 2016 or earlier, change the
`guest_os` to `linux_old`. This will enable the `vmware-svga` graphics
driver which is better supported on older distros.

## [Creating macOS Guests](https://github.com/quickemu-project/quickemu/wiki/03-Create-macOS-virtual-machines#automatically-create-macos-guests) 🍏

**Installing macOS in a VM can be a bit finicky, if you encounter
problems, [check the
Discussions](https://github.com/quickemu-project/quickemu/discussions)
for solutions or ask for help there** 🛟

`quickget` automatically downloads a macOS recovery image and creates a
virtual machine configuration.

Note: Some VPN users may need to [turn off their
VPN](https://github.com/quickemu-project/quickemu/issues/1391#issuecomment-3506845235)
in order to download a recovery image. Some other users may find [using
a
VPN](https://github.com/quickemu-project/quickemu/issues/1391#issuecomment-2429146013)
necessary in order to download a recovery image.

``` shell
quickget macos big-sur
quickemu --vm macos-big-sur.conf
```

macOS `mojave`, `catalina`, `big-sur`, `monterey`, `ventura` and
`sonoma` are supported.

- Use cursor keys and enter key to select the **macOS Base System**
- From **macOS Utilities**
  - Click **Disk Utility** and **Continue**
    - Select `QEMU HARDDISK Media` (~103.08GB) from the list (on Big Sur
      and above use `Apple Inc. VirtIO Block Device`) and click
      **Erase**.
    - Enter a `Name:` for the disk
    - If you are installing macOS Mojave or later (Catalina, Big Sur,
      Monterey, Ventura and Sonoma), choose any of the APFS options as
      the filesystem. MacOS Extended may not work.
  - Click **Erase**.
  - Click **Done**.
  - Close Disk Utility
- From **macOS Utilities**
  - Click **Reinstall macOS** and **Continue**
- Complete the installation as you normally would.
  - On the first reboot use cursor keys and enter key to select **macOS
    Installer**
  - On the subsequent reboots use cursor keys and enter key to select
    the disk you named
- Once you have finished installing macOS you will be presented with an
  the out-of-the-box first-start wizard to configure various options and
  set up your username and password
- OPTIONAL: After you have concluded the out-of-the-box wizard, you may
  want to enable the TRIM feature that the computer industry created for
  SSD disks. This feature in our macOS installation will allow QuickEmu
  to compact (shrink) your macOS disk image whenever you delete files
  inside the Virtual Machine. Without this step your macOS disk image
  will only ever get larger and will not shrink even when you delete
  lots of data inside macOS.
  - To enable TRIM, open the Terminal application and type the following
    command followed by pressing <kbd>enter</kbd> to tell macos to use
    the TRIM command on the hard disk when files are deleted:

``` shell
sudo trimforce enable
```

You will be prompted to enter your account's password to gain the
privilege needed. Once you've entered your password and pressed
<kbd>enter</kbd> the command will request confirmation in the form of
two questions that require you to type <kbd>y</kbd> (for a "yes"
response) followed by <kbd>enter</kbd> to confirm.

If you press <kbd>enter</kbd> without first typing <kbd>y</kbd> the
system will consider that a negative response as though you said "no":

``` plain
IMPORTANT NOTICE: This tool force-enables TRIM for all relevant attached devices, even though such devices may not have been validated for data integrity while using TRIM. Use of this tool to enable TRIM may result in unintended data loss or data corruption. It should not be used in a commercial operating environment or with important data. Before using this tool, you should back up all of your data and regularly back up data while TRIM is enabled. This tool is provided on an "as is" basis. APPLE MAKES NO WARRANTIES, EXPRESS OR IMPLIED, INCLUDING WITHOUT LIMITATION THE IMPLIED WARRANTIES OF NON-INFRINGEMENT, MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE, REGARDING THIS TOOL OR ITS USE ALONE OR IN COMBINATION WITH YOUR DEVICES, SYSTEMS, OR SERVICES. BY USING THIS TOOL TO ENABLE TRIM, YOU AGREE THAT, TO THE EXTENT PERMITTED BY APPLICABLE LAW, USE OF THE TOOL IS AT YOUR SOLE RISK AND THAT THE ENTIRE RISK AS TO SATISFACTORY QUALITY, PERFORMANCE, ACCURACY AND EFFORT IS WITH YOU.
Are you sure you with to proceed (y/N)?
```

And a second confirmation once you've confirmed the previous one:

``` plain
Your system will immediately reboot when this is complete.
Is this OK (y/N)?
```

As the last message states, your system will automatically reboot as
soon as the command completes.

The default macOS configuration looks like this:

``` shell
guest_os="macos"
img="macos-big-sur/RecoveryImage.img"
disk_img="macos-big-sur/disk.qcow2"
macos_release="big-sur"
```

- `guest_os="macos"` instructs Quickemu to optimise for macOS.
- `macos_release="big-sur"` instructs Quickemu to optimise for a
  particular macOS release.
  - For example VirtIO Network and Memory Ballooning are available in
    Big Sur and newer, but not previous releases.
  - And VirtIO Block Media (disks) are supported/stable in Catalina and
    newer.

# macOS compatibility

There are some considerations when running macOS via Quickemu.

- Supported macOS releases:
  - Mojave
  - Catalina
  - Big Sur
  - Monterey
  - Ventura
  - Sonoma
- `quickemu` will automatically download the required
  [OpenCore](https://github.com/acidanthera/OpenCorePkg) bootloader and
  OVMF firmware from [OSX-KVM](https://github.com/kholia/OSX-KVM).
- Optimised by default, but no GPU acceleration is available.
  - Host CPU vendor is detected and guest CPU is optimised accordingly.
  - [VirtIO Block
    Media](https://www.kraxel.org/blog/2019/06/macos-qemu-guest/) is
    used for the system disk where supported.
  - [VirtIO `usb-tablet`](http://philjordan.eu/osx-virt/) is used for
    the mouse.
  - VirtIO Network (`virtio-net`) is supported and enabled on macOS Big
    Sur and newer, but earlier releases use `vmxnet3`.
  - VirtIO Memory Ballooning is supported and enabled on macOS Big Sur
    and newer but disabled for other support macOS releases.
- USB host and SPICE pass-through is:
  - UHCI (USB 2.0) on macOS Catalina and earlier.
  - XHCI (USB 3.0) on macOS Big Sur and newer.
- Display resolution can be changed via `quickemu` using `--width` and
  `--height` command line arguments.
- **Full Duplex audio requires [VoodooHDA
  OC](https://github.com/chris1111/VoodooHDA-OC) or pass-through a USB
  audio-device to the macOS guest VM**.
  - NOTE! [Gatekeeper](https://disable-gatekeeper.github.io/) and
    [System Integrity Protection
    (SIP)](https://developer.apple.com/documentation/security/disabling_and_enabling_system_integrity_protection)
    need to be disabled to install VoodooHDA OC
- File sharing between guest and host is available via
  [virtio-9p](https://wiki.qemu.org/Documentation/9psetup) and [SPICE
  webdavd](https://gitlab.gnome.org/GNOME/phodav/-/merge_requests/24).
- Copy/paste via SPICE agent is **not available on macOS**.

# macOS App Store

If you see *"Your device or computer could not be verified"* when you
try to login to the App Store, make sure that your wired ethernet device
is `en0`. Use `ifconfig` in a terminal to verify this.

If the wired ethernet device is not `en0`, then then go to *System
Preferences* -\> *Network*, delete all the network devices and apply the
changes. Next, open a terminal and run the following:

``` shell
sudo rm /Library/Preferences/SystemConfiguration/NetworkInterfaces.plist
```

Now reboot, and the App Store should work.

There may be further advice and information about macOS guests in the
project
[wiki](https://github.com/quickemu-project/quickemu/wiki/03-Create-macOS-virtual-machines#automatically-create-macos-guests).

## [Creating Windows guests](https://github.com/quickemu-project/quickemu/wiki/04-Create-Windows-virtual-machines) 🪟

`quickget` can download [**Windows
10**](https://www.microsoft.com/software-download/windows10) and
[**Windows 11**](https://www.microsoft.com/software-download/windows11)
automatically and create an optimised virtual machine configuration.
This configuration also includes the [VirtIO drivers for
Windows](https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/).

**Windows 8.1** is also supported but doesn't feature any automated
installation or driver optimisation.

`quickget` can also download [Windows 10
LTSC](https://www.microsoft.com/en-us/evalcenter/download-windows-10-enterprise)
and Windows Server
[2012-r2](https://www.microsoft.com/en-us/evalcenter/download-windows-server-2012-r2),
[2016](https://www.microsoft.com/en-us/evalcenter/download-windows-server-2016),
[2019](https://www.microsoft.com/en-us/evalcenter/download-windows-server-2019),
and
[2022](https://www.microsoft.com/en-us/evalcenter/download-windows-server-2022).
No automated installation is supported for these releases.

``` shell
quickget windows 11
quickemu --vm windows-11.conf
```

- Complete the installation as you normally would.
- All relevant drivers and services should be installed automatically.
- A local administrator user account is automatically created, with
  these credentials:
  - Username: `Quickemu`
  - Password: `quickemu`

Further information is available from the project
[wiki](https://github.com/quickemu-project/quickemu/wiki/04-Create-Windows-virtual-machines)

## Configuration

Here are the usage instructions:

``` text
Usage
  quickemu --vm ubuntu.conf <arguments>

Arguments
  --access                          : Enable remote spice access support. 'local' (default), 'remote', 'clientipaddress'
  --braille                         : Enable braille support. Requires SDL.
  --cpu-pinning                     : Choose which host cores correspond to which guest cores.
  --delete-disk                     : Delete the disk image and EFI variables
  --delete-vm                       : Delete the entire VM and its configuration
  --display                         : Select display backend. 'gtk' (default), 'sdl', 'cocoa', 'none', 'spice' or 'spice-app'
  --fullscreen                      : Starts VM in full screen mode (Ctl+Alt+f to exit)
  --ignore-msrs-always              : Configure KVM to always ignore unhandled machine-specific registers
  --ignore-tsc-warning              : Skip TSC stability warning for macOS VMs on AMD
  --kill                            : Kill the VM process if it is running
  --status                          : Show whether the VM is running or stopped
  --pause                           : Pause the running VM
  --resume                          : Resume a paused VM
  --screenshot [out.ppm|out.png]    : Save a screenshot via the QEMU monitor
  --clone <newname>                 : Clone this VM config and disk
  --full                            : With --clone, copy the disk instead of using a backing file
  --disk-resize <size>              : Resize the VM disk (e.g. 32G)
  --resize-commit                   : Commit disk changes into the backing file
  --disk-compact                    : Reclaim unused space in the disk image
  --export <file.tar.gz>            : Export the VM to an archive
  --import <file.tar.gz>            : Import an exported VM archive
  --rename <newname>                : Rename this VM (conf + directory)
  --send-keys <combo>               : Send keys to the VM via monitor
  --type <text>                     : Type text into the VM via monitor
  --list-vms                        : List VM configs in this directory with state
  --doctor                          : Check the VM config against host capabilities
  --autostart                       : Create a systemd user unit to autostart this VM
  --usb-passthrough <vid:pid>       : Pass a USB device to the guest
  --dry-run, --echo                 : Print the QEMU/operation plan without changing state
  --offline                         : Override all network settings and start the VM offline
  --shortcut                        : Create a desktop shortcut
  --snapshot apply <tag>            : Apply/restore a snapshot.
  --snapshot create <tag>           : Create a snapshot.
  --snapshot delete <tag>           : Delete a snapshot.
  --snapshot info                   : Show disk/snapshot info.
  --status-quo                      : Do not commit any changes to disk/snapshot.
  --viewer <viewer>                 : Choose an alternative SPICE viewer. @Options: 'spicy' (default), 'remote-viewer', 'none'
  --width <width>                   : Set VM screen width; requires '--height'
  --height <height>                 : Set VM screen height; requires '--width'
  --ssh-port <port>                 : Set SSH port manually
  --spice-port <port>               : Set SPICE port manually
  --public-dir <path>               : Expose share directory. @Options: '' (default: xdg-user-dir PUBLICSHARE), '<directory>', 'none'
  --monitor <type>                  : Set monitor connection type. @Options: 'socket' (default), 'telnet', 'none'
  --monitor-telnet-host <ip/host>   : Set telnet host for monitor. (default: 'localhost')
  --monitor-telnet-port <port>      : Set telnet port for monitor. (default: '4440')
  --monitor-cmd <cmd>               : Send command to monitor if available. (Example: system_powerdown)
  --reconnect-disks                 : Re-open failed block devices (blockdev-reopen) — retries dead remote-disk transports
  --serial <type>                   : Set serial connection type. @Options: 'socket' (default), 'telnet', 'none'
  --serial-telnet-host <ip/host>    : Set telnet host for serial. (default: 'localhost')
  --serial-telnet-port <port>       : Set telnet port for serial. (default: '6660')
  --keyboard <type>                 : Set keyboard. @Options: 'usb' (default), 'ps2', 'virtio'
  --keyboard_layout <layout>        : Set keyboard layout: 'en-us' (default)
  --mouse <type>                    : Set mouse. @Options: 'tablet' (default), 'ps2', 'usb', 'virtio'
  --usb-controller <type>           : Set usb-controller. @Options: 'ehci' (default), 'xhci', 'none'
  --sound-card <type>               : Set sound card. @Options: 'intel-hda' (default), 'ac97', 'es1370', 'sb16', 'usb-audio', 'virtio-sound-pci', 'none'
  --sound-duplex <type>             : Set sound card duplex. @Options: 'hda-micro' (default: speaker/mic), 'hda-duplex' (line-in/line-out), 'hda-output' (output-only)
  --extra_args <arguments>          : Pass additional arguments to qemu
  --version                         : Print version
```

## Desktop shortcuts

Desktop shortcuts can be created for a VM, the shortcuts are saved in
`~/.local/share/applications`. Here is an example of how to create a
shortcut.

``` shell
quickemu --vm ubuntu-22.04-desktop.conf --shortcut
```

## References

Useful reference that assisted the development of Quickemu.

- General
  - [QEMU's documentation!](https://qemu.readthedocs.io/en/latest/)
  - <https://pve.proxmox.com/wiki/Qemu/KVM_Virtual_Machines>
  - <https://www.kraxel.org/blog/2020/01/qemu-sound-audiodev/>
- macOS
  - <https://www.nicksherlock.com/2020/06/installing-macos-big-sur-on-proxmox/>
  - <https://passthroughpo.st/mac-os-adds-early-support-for-virtio-qemu/>
  - <https://github.com/kholia/OSX-KVM>
  - <https://github.com/thenickdude/KVM-Opencore>
  - <https://gist.github.com/MCJack123/943eaca762730ca4b7ae460b731b68e7>
  - <https://github.com/acidanthera/OpenCorePkg/tree/master/Utilities/macrecovery>
  - <https://www.kraxel.org/blog/2017/09/running-macos-as-guest-in-kvm/>
  - <https://www.nicksherlock.com/2017/10/passthrough-of-advanced-cpu-features-for-macos-high-sierra-guests/>
  - <http://philjordan.eu/osx-virt/>
  - <https://github.com/Dids/clover-builder>
  - [OpenCore Configurator](https://mackie100projects.altervista.org)
- Windows
  - <https://www.heiko-sieger.info/running-windows-10-on-linux-using-kvm-with-vga-passthrough/>
  - <https://leduccc.medium.com/improving-the-performance-of-a-windows-10-guest-on-qemu-a5b3f54d9cf5>
  - <https://frontpagelinux.com/tutorials/how-to-use-linux-kvm-to-optimize-your-windows-10-virtual-machine/>
  - <https://turlucode.com/qemu-command-line-args/>
  - <https://github.com/pbatard/Fido>
  - <https://www.catapultsystems.com/blogs/create-zero-touch-windows-10-iso/>
- TPM
  - <https://qemu-project.gitlab.io/qemu/specs/tpm.html>
  - <https://www.tecklyfe.com/how-to-create-a-windows-11-virtual-machine-in-qemu/>
- 9p & virtiofs
  - <https://wiki.qemu.org/Documentation/9p>
  - <https://wiki.qemu.org/Documentation/9psetup>
  - <https://www.kraxel.org/blog/2019/06/macos-qemu-guest/>
  - <https://superuser.com/questions/628169/how-to-share-a-directory-with-the-host-without-networking-in-qemu>
  - <https://virtio-fs.gitlab.io/>

# AUTHORS

Written by Martin Wimpress.

# BUGS

Submit bug reports online at:
<https://github.com/quickemu-project/quickemu/issues>

# SEE ALSO

Full sources at: <https://github.com/quickemu-project/quickemu>

quickemu_conf(5), quickget(1), quickgui(1)
