#compdef quickemu
# Zsh completion for quickemu — install to a directory in $fpath
_quickemu() {
    _arguments \
        '--vm[VM config file]:conf:_files -g "*.(conf|toml)"' \
        '--start[start VM]' '--stop[stop VM via QMP quit]' '--restart[restart VM]' \
        '--status[VM status]' '--status-quo[do not commit disk changes]' \
        '--pause[pause VM]' '--resume[resume VM]' \
        '--shutdown[ACPI shutdown]' '--powerdown[ACPI powerdown]' \
        '--wol[Wake-on-LAN magic packet]' \
        '--suspend[suspend VM state to disk]' '--reset[hard reset]' '--kill[kill VM]' \
        '--migrate[live-migrate to an -incoming peer QEMU]' '--migrate-blk[copy disk during migration]' \
        '--migrate-status[show live-migration progress]' '--incoming[listen for an incoming migration URI]' \
        '--list[alias of list-vms]' '--list-vms[list VMs in directory]' '--inventory[list all VM dirs]' \
        '--delete[alias of delete-disk]' '--delete-vm[delete VM]' '--delete-disk[delete disk image]' \
        '--delete-plan[show delete plan]' '--plan-id[plan id]:id:' \
        '--delete-shortcut[delete desktop shortcut]' \
        '--clone[clone VM]:name:' '--full[copy disk fully with --clone]' \
        '--linked-clone[clone to another dir]:dir:_files -/' \
        '--into[clone destination dir]:dir:_files -/' \
        '--rename[rename VM]:name:' '--move[move VM dir]:dir:_files -/' \
        '--batch[apply one lifecycle op to several VMs]:op:(start shutdown stop kill pause resume reset restart status)' \
        '--backup[write disk backup]' '--backup-list[list backups]' \
        '--backup-incr[incremental backup via dirty bitmap]' \
        '--backup-incr-list[list incremental backups]' \
        '--backup-verify[verify backup]:file:_files -g "*.tar.gz"' \
        '--backup-restore[restore backup]:file:_files -g "*.tar.gz"' \
        '--backup-prune[keep newest n backups]:n:' \
        '--export[export VM]:file:_files -g "*.tar.gz"' \
        '--import[import VM]:file:_files -g "*.tar.gz"' \
        '--ova-export[export VM as OVA]:file:_files -g "*.ova"' \
        '--ova-import[import OVA appliance]:file:_files -g "*.ova"' \
        '--trash[delete to trash]' '--trash-list[list trashed VMs]' \
        '--trash-restore[restore trashed VM]:vm:' '--trash-empty[empty trash]' \
        '--snapshot[snapshot action]:action:(apply consolidate create delete desc export fork info list rename tree verify)' \
        '--snapshot-create[create snapshot]:tag:' '--snapshot-apply[apply snapshot]:tag:' \
        '--snapshot-delete[delete snapshot]:tag:' '--snapshot-list[list snapshots]' \
        '--snapshot-desc[snapshot description]:text:' '--snapshot-policy[retention policy]:spec:' \
        '--memory[snapshot RAM state]' '--quiesce[quiesce guest fs]' \
        '--snapshot-tree[snapshot tree]' '--snapshot-verify[verify snapshots]' \
        '--external[external snapshot]' \
        '--monitor-cmd[send monitor command]:cmd:' \
        '--send-keys[send keys]:combo:' '--type[type text]:text:' \
        '--screenshot[save screenshot]:file:_files' \
        '--disk-audit[inventory-wide disk analysis]' \
        '--disk-compact[reclaim disk space]' '--disk-resize[resize disk]:size:' \
        '--disk-convert[convert disk to another format]:fmt:(qcow2 raw vmdk vdi vhdx qed)' \
        '--disk-resize-commit[commit overlay into backing]' '--resize-commit[alias]' \
        '--disk-check[check disk image health]' '--disk-repair[repair disk image]' \
        '--luks-rekey[rotate LUKS disk key]' \
        '--reconnect-disks[reopen failed remote disks]' \
        '--spice-console[attach SPICE viewer]' '--vnc[launch VNC client]' \
        '--publicdir[open public dir]' \
        '--serial-console[attach serial console]' '--monitor-console[attach monitor console]' \
        '--hotplug-usb[hotplug USB vid:pid]:id:' '--hotplug-disk[hotplug disk]:file:_files' \
        '--hotunplug[remove hotplugged device]:id:' '--persist[write hotplug to conf]' \
        '--autostart[create systemd user unit]' '--shortcut[create desktop shortcut]' \
        '--doctor[check VM vs host]' '--check[alias of doctor]' '--fix[fix doctor findings]' \
        '--inspect-conf[print conf values]' '--migrate-conf[write .toml from .conf]' \
        '--check-host[check host capability for this VM]' '--migrate-conf[write .toml from .conf]' \
        '--capabilities[capability descriptor]' '--host-info[host inventory]' \
        '--vfio-scan[scan VFIO candidates]' '--usb-list[list host USB devices for passthrough]' '--events[stream events]:n:' '--stats[resource stats]' \
        '--op-list[list journal operations]' '--op-status[operation status]:id:' \
        '--op-cancel[cancel operation]:id:' '--op-watch[watch operation]' \
        '--operation-list[alias of op-list]' '--operation-status[alias]:id:' \
        '--operation-cancel[alias]:id:' '--operation-watch[alias]' \
        '--plugins[list marketplace plugins]' '--plugin[run plugin]:name:' \
        '--profile[apply hardware profile]:profile:(windows-gaming linux-desktop server minimal ci)' \
        '--profile-list[list hardware profiles]' \
        '--profile-save[save VM hardware as profile]:name:' \
        '--profile-export[export profile to stdout]:name:' \
        '--profile-diff[show hardware drift vs profile]' \
        '--port-forward-list[list persistent port forwards]' \
        '--check-ports[diagnose broken port-forward rules]' \
        '--create-disk[create secondary disk name:size[:format]]:spec:' \
        '--attach-disk[attach disk to VM path[:format]]:spec:' \
        '--detach-disk[detach disk from VM]:path:' \
        '--port-forward-add[add persistent port forward host:guest/proto]:rule:' \
        '--port-forward-remove[remove persistent port forward]:rule:' \
        '--profile-restore[restore hardware keys to profile defaults]' \
        '--profile-import[import profile file]:file:_files' \
        '--profile-delete[delete a user profile]:name:' \
        '--disk[unified disk operation]:op:(compact convert resize resize-commit check repair)' \
        '--display[display backend]:display:(gtk sdl spice spice-app cocoa vnc none)' \
        '--viewer[SPICE viewer]:viewer:(spicy remote-viewer none)' \
        '--monitor[monitor type]:type:(socket telnet none)' \
        '--monitor-telnet-host[telnet host]:host:' '--monitor-telnet-port[telnet port]:port:' \
        '--serial[serial type]:type:(socket telnet none)' \
        '--serial-telnet-host[telnet host]:host:' '--serial-telnet-port[telnet port]:port:' \
        '--usb-controller[usb controller]:type:(ehci xhci none)' \
        '--usb-passthrough[USB vid:pid]:id:' \
        '--keyboard[keyboard]:type:(usb virtio ps2)' \
        '--keyboard-layout[keyboard layout]:layout:' '--keyboard_layout[alias]:layout:' \
        '--mouse[mouse]:type:(tablet virtio ps2 usb)' \
        '--sound-card[sound card]:type:(intel-hda ac97 es1370 ich9-intel-hda sb16 usb-audio virtio-sound-pci none)' \
        '--sound-duplex[sound duplex]:type:(hda-micro hda-duplex hda-output)' \
        '--public-dir[share directory]:dir:_files -/' \
        '--access[remote spice access]:mode:(local remote)' \
        '--ssh-access[remote ssh access]:mode:(local remote)' \
        '--ssh-port[ssh port]:port:' '--spice-port[spice port]:port:' \
        '--width[screen width]:px:' '--height[screen height]:px:' \
        '--cpu-pinning[host core mapping]:cores:' '--braille[braille support]' \
        '--fullscreen[start fullscreen]' '--full-screen[alias]' '--offline[start offline]' \
        '--ignore-msrs[ignore KVM msrs]' '--ignore-msrs-always[always ignore msrs]' \
        '--ignore-tsc-warning[skip TSC warning]' \
        '--extra-args[extra qemu args]:args:' '--extra_args[alias]:args:' \
        '--echo[print args without running]' '--dry-run[print QEMU command only]' \
        '--format[output format]:fmt:(human json text)' \
        '--version[version]' '--help[help]'
}
_quickemu
