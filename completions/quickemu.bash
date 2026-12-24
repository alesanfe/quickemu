# Bash completion for quickemu — source or install to /etc/bash_completion.d/
_quickemu() {
    local cur prev opts
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    opts="--access --autostart --batch --backup --backup-incr --backup-incr-list \
--backup-list --backup-prune --backup-restore --backup-verify --braille \
--capabilities --check --check-host --clone --cpu-pinning --delete --delete-disk \
--delete-plan --delete-shortcut --delete-vm --disk --disk-audit --disk-compact --disk-check \
--disk-convert \
--disk-repair --disk-resize \
--disk-resize-commit --display --doctor --dry-run --echo --events --export \
--external --extra-args --extra_args --fix --format --full --full-screen \
--fullscreen --height --help --host-info --hotplug-disk --hotplug-usb \
--hotunplug --ignore-msrs --ignore-msrs-always --ignore-tsc-warning \
--import --inspect-conf --into --inventory --keyboard --keyboard-layout \
--keyboard_layout --kill --linked-clone --list --list-vms --luks-rekey \
--memory \
--migrate-conf --monitor --monitor-cmd --monitor-console \
--monitor-telnet-host --monitor-telnet-port --mouse --move --offline \
--op-cancel --op-list --op-status --op-watch --operation-cancel \
--operation-list --operation-status --operation-watch --ova-export \
--ova-import --pause --persist \
--plan-id --plugin --plugins --powerdown --profile --profile-delete --profile-diff --profile-export --profile-import --profile-list --profile-restore --profile-save --check-ports --create-disk --attach-disk --detach-disk --port-forward-add --port-forward-list --port-forward-remove --public-dir \
--publicdir --quiesce --reconnect-disks --rename --reset --resize-commit \
--restart --resume \
--screenshot --send-keys --serial --serial-console --serial-telnet-host \
--serial-telnet-port --shortcut --shutdown --snapshot --snapshot-apply \
--snapshot-create --snapshot-delete --snapshot-desc --snapshot-list \
--snapshot-policy --snapshot-tree --snapshot-verify --sound-card \
--sound-duplex --spice-console --spice-port --ssh-access --ssh-port \
--start --stats --status --status-quo --stop --suspend --trash \
--incoming --migrate --migrate-blk --migrate-status \
--trash-empty --trash-list --trash-restore --type --usb-controller \
--usb-list --usb-passthrough --version --vfio-scan --viewer --vm --vnc --width --wol"

    case "${prev}" in
        --vm)             COMPREPLY=($(compgen -f -X '!*.@(conf|toml)' -- "${cur}")); return 0;;
        --display)        COMPREPLY=($(compgen -W "gtk sdl spice spice-app cocoa vnc none" -- "${cur}")); return 0;;
        --snapshot)       COMPREPLY=($(compgen -W "apply consolidate create delete desc export fork info list rename tree verify" -- "${cur}")); return 0;;
        --monitor|--serial) COMPREPLY=($(compgen -W "socket telnet none" -- "${cur}")); return 0;;
        --usb-controller) COMPREPLY=($(compgen -W "ehci xhci none" -- "${cur}")); return 0;;
        --keyboard)       COMPREPLY=($(compgen -W "usb virtio ps2" -- "${cur}")); return 0;;
        --keyboard-layout) COMPREPLY=($(compgen -W "en-us en-gb es de fr it pt" -- "${cur}")); return 0;;
        --mouse)          COMPREPLY=($(compgen -W "tablet virtio ps2 usb" -- "${cur}")); return 0;;
        --format)         COMPREPLY=($(compgen -W "human json text" -- "${cur}")); return 0;;
        --export|--import|--backup-verify|--backup-restore)
                          COMPREPLY=($(compgen -f -X '!*.tar.gz' -- "${cur}")); return 0;;
        --ova-export|--ova-import)
                          COMPREPLY=($(compgen -f -X '!*.ova' -- "${cur}")); return 0;;
        --access|--ssh-access) COMPREPLY=($(compgen -W "local remote" -- "${cur}")); return 0;;
        --sound-card)     COMPREPLY=($(compgen -W "intel-hda ac97 es1370 ich9-intel-hda sb16 usb-audio virtio-sound-pci none" -- "${cur}")); return 0;;
        --sound-duplex)   COMPREPLY=($(compgen -W "hda-micro hda-duplex hda-output" -- "${cur}")); return 0;;
        --viewer)         COMPREPLY=($(compgen -W "spicy remote-viewer none" -- "${cur}")); return 0;;
        --profile)        COMPREPLY=($(compgen -W "windows-gaming linux-desktop server minimal ci" -- "${cur}")); return 0;;
        --disk)           COMPREPLY=($(compgen -W "compact convert resize resize-commit check repair" -- "${cur}")); return 0;;
        --trash-restore|--op-status|--op-watch|--op-cancel|--plan-id)
                          COMPREPLY=($(compgen -f -- "${cur}")); return 0;;
        --move|--linked-clone|--into|--public-dir)
                          COMPREPLY=($(compgen -d -- "${cur}")); return 0;;
        --clone|--rename|--disk-resize|--hotplug-usb|--hotunplug|--monitor-cmd|--send-keys|--type|--plugin|--events)
                          return 0;;
        *) ;;
    esac
    if [[ "${cur}" == -* ]]; then
        COMPREPLY=($(compgen -W "${opts}" -- "${cur}"))
    else
        COMPREPLY=($(compgen -f -X '!*.@(conf|toml)' -- "${cur}"))
    fi
    return 0
}
complete -F _quickemu quickemu
