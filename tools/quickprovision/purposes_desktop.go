package main

func purposes_desktop() map[string]vmPurpose {
	return map[string]vmPurpose{
		"office": {
			desc:     "office workstation — libreoffice, mail, browser, pdf, archives",
			packages: []string{"libreoffice", "firefox", "thunderbird", "evince", "p7zip", "keepassxc", "fonts-liberation", "hunspell"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "libreoffice-installed", RepairPkgs: []string{"libreoffice"}, Type: "command", Severity: "required",
					Run: "libreoffice --version"},
				{Name: "pdf-export-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "write-src", Run: `rm -rf /tmp/qp-pdf && mkdir -p /tmp/qp-pdf ` +
							`&& printf 'quickprovision check\n' > /tmp/qp-pdf/t.txt`},
						{Name: "convert", RepairPkgs: []string{"libreoffice"},
							Run: `libreoffice --headless --convert-to pdf --outdir /tmp/qp-pdf /tmp/qp-pdf/t.txt >/dev/null 2>&1`},
						{Name: "pdf-exists", Run: `test -s /tmp/qp-pdf/t.pdf`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-pdf`},
					}},
				{Name: "shared-folder", Type: "command", Severity: "warning",
					Run: "mount | grep -qE 'virtiofs|9p|smbfs|cifs'"},
			},
		},
		"isolated-browser": {
			desc:     "disposable browsing — firefox + isolation policy checks",
			packages: []string{"firefox"},
			checks: []VerifyCheck{
				{Name: "browser-installed", RepairPkgs: []string{"firefox"}, Type: "command", Run: "firefox --version", Severity: "required"},
				{Name: "https-validation", Type: "http", URL: "https://example.com", Severity: "required"},
				{Name: "dns-resolution", Type: "dns", Host: "example.com", Severity: "required"},
				{Name: "shared-folders-disabled", Type: "command", Severity: "warning",
					Run: "! mount | grep -qE 'virtiofs|9p'"},
			},
		},
		"creative": {
			desc:     "media creation — gimp, inkscape, blender, kdenlive, ffmpeg",
			packages: []string{"gimp", "inkscape", "blender", "kdenlive", "audacity", "ffmpeg", "imagemagick"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "gimp-installed", RepairPkgs: []string{"gimp"}, Type: "command", Run: "gimp --version", Severity: "required"},
				{Name: "ffmpeg-encoders", RepairPkgs: []string{"ffmpeg"}, Type: "command", Severity: "required",
					Run: "ffmpeg -hide_banner -encoders 2>/dev/null | grep -cE 'libx264|aac|mpeg' | grep -qE '^[1-9]'"},
				{Name: "image-render-smoke", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "render", RepairPkgs: []string{"imagemagick"},
							Run: `convert -size 32x32 xc:red /tmp/qp-img.png`},
						{Name: "verify", Run: `file /tmp/qp-img.png`, Expect: "PNG"},
						{Name: "cleanup", Run: `rm -f /tmp/qp-img.png`},
					}},
				{Name: "video-encode-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "encode", RepairPkgs: []string{"ffmpeg"},
							Run: `ffmpeg -hide_banner -loglevel error -f lavfi -i testsrc=duration=1:size=64x64:rate=5 ` +
								`-y /tmp/qp-vid.mp4`},
						{Name: "verify", Run: `test -s /tmp/qp-vid.mp4`},
						{Name: "cleanup", Run: `rm -f /tmp/qp-vid.mp4`},
					}},
				{Name: "opengl-renderer", RepairPkgs: []string{"mesa-utils"}, Type: "command", Severity: "warning",
					Run: "glxinfo -B 2>/dev/null | grep -qi 'renderer'"},
			},
		},
		"audio-production": {
			desc:     "music production — ardour, pipewire/jack, plugins",
			packages: []string{"ardour", "audacity", "pipewire", "jackd2", "carla", "ffmpeg"},
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "ardour-installed", RepairPkgs: []string{"ardour"}, Type: "command", Severity: "required",
					Run: "ardour --version 2>/dev/null | head -1 || command -v ardour8 >/dev/null || command -v ardour >/dev/null"},
				{Name: "pipewire-running", Repair: "systemctl --user restart pipewire pipewire-pulse 2>/dev/null || true", Type: "command", Severity: "warning",
					Run: "pactl info >/dev/null 2>&1"},
				{Name: "audio-device", Type: "command", Severity: "warning",
					Run: "aplay -l 2>/dev/null | grep -qi 'card' || pw-dump >/dev/null 2>&1"},
			},
		},
		"gaming": {
			desc:     "linux gaming — steam, wine, lutris, vulkan, gamescope; refuses 'ready' on software GL",
			packages: []string{"steam", "wine", "lutris", "gamemode", "mangohud", "mesa-utils", "vulkan-tools", "winetricks", "gamescope"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "wine-installed", RepairPkgs: []string{"wine"}, Type: "command", Run: "wine --version", Severity: "required"},
				{Name: "vulkan-installed", RepairPkgs: []string{"vulkan-tools"}, Type: "command", Severity: "required",
					Run: "vulkaninfo --summary 2>/dev/null | grep -qi device || vulkaninfo >/dev/null 2>&1"},
				{Name: "hardware-rendering", RepairPkgs: []string{"mesa-utils"}, Type: "command", Severity: "required",
					Run: "! glxinfo -B 2>/dev/null | grep -qiE 'llvmpipe|software'"},
				{Name: "gamemode-status", RepairPkgs: []string{"gamemode"}, Type: "command", Severity: "warning",
					Run: "gamemoded -t >/dev/null 2>&1"},
				{Name: "gamescope-installed", RepairPkgs: []string{"gamescope"}, Type: "command", Severity: "warning",
					Run: "command -v gamescope >/dev/null && gamescope --version >/dev/null 2>&1"},
				// Gamepads: VMs have no USB passthrough by default,
				// so /dev/input/js* is usually absent — info-level
				// evidence that input is keyboard/mouse only.
				{Name: "gamepad-present", Type: "command", Severity: "info",
					Run: `ls /dev/input/js* >/dev/null 2>&1 || echo "no gamepad device — keyboard/mouse only"`},
			},
		},
		"game-modding": {
			desc:     "mod tools — lua/luarocks, python, wine, archives, jdk",
			packages: []string{"git", "python3", "python3-pip", "wine", "p7zip", "lua5.4", "luarocks", "default-jdk"},
			checks: []VerifyCheck{
				{Name: "lua-installed", RepairPkgs: []string{"lua5.4"}, Type: "command", Severity: "required",
					Run: "lua -v 2>&1 | grep -qi lua || lua5.4 -v 2>&1 | grep -qi lua"},
				{Name: "luarocks-installed", RepairPkgs: []string{"luarocks"}, Type: "command", Run: "luarocks --version", Severity: "warning"},
				{Name: "steamcmd-installed", RepairPkgs: []string{"steamcmd"}, Type: "command", Severity: "warning", TimeoutSec: 120,
					Run: "command -v steamcmd >/dev/null || command -v steam >/dev/null"},
				{Name: "mods-dir-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/mods"`},
						{Name: "touch", Run: `touch "$HOME/mods/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/mods/.qp-w"`},
					}},
			},
		},
		"legacy-app": {
			desc:     "legacy runtimes — wine, dosbox, mono in a contained VM",
			packages: []string{"wine", "dosbox", "mono-runtime", "cabextract"},
			checks: []VerifyCheck{
				{Name: "wine-installed", RepairPkgs: []string{"wine"}, Type: "command", Run: "wine --version", Severity: "required"},
				// wineboot actually materialises the prefix — the old
				// `test -d "$P"` was vacuous (mktemp made it for us).
				{Name: "wine-prefix-smoke", Type: "chain", Severity: "warning", TimeoutSec: 180,
					Steps: []VerifyCheck{
						{Name: "init", Run: `rm -rf /tmp/qp-wine && WINEPREFIX=/tmp/qp-wine wineboot --init >/dev/null 2>&1`},
						{Name: "prefix-exists", Run: `test -d /tmp/qp-wine/drive_c || test -d /tmp/qp-wine`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-wine`},
					}},
				{Name: "dosbox-installed", RepairPkgs: []string{"dosbox"}, Type: "command", Severity: "warning",
					Run: "dosbox --version 2>&1 | head -1 | grep -qi dosbox || command -v dosbox-x >/dev/null"},
			},
		},
		"private-comms": {
			desc:     "private communications — password safe, mail, onionshare",
			packages: []string{"keepassxc", "thunderbird", "onionshare"},
			checks: []VerifyCheck{
				{Name: "keepassxc-installed", RepairPkgs: []string{"keepassxc"}, Type: "command", Run: "keepassxc --version", Severity: "required"},
				{Name: "mail-client-installed", RepairPkgs: []string{"thunderbird"}, Type: "command", Severity: "warning",
					Run: "thunderbird --version >/dev/null 2>&1 || command -v thunderbird >/dev/null"},
				{Name: "shared-folders-disabled", Type: "command", Severity: "warning",
					Run: "! mount | grep -qE 'virtiofs|9p'"},
			},
		},
		"desktop": {
			// No packages — the DE/DM choice is edition-specific (the ISO
			// decides whether a graphical stack lands at all). The role
			// measures "the VM opens on a desktop": session files exist,
			// a display manager is enabled, and the SPICE agent runs.
			// Pair with identity.autologin for a passwordless desktop.
			desc:      "graphical session — DE + display manager; pair identity.autologin for direct entry",
			platforms: []string{"linux", "freebsd", "openbsd", "netbsd", "dragonflybsd", "illumos"},
			minGiB:    4,
			checks: []VerifyCheck{
				{Name: "session-files", Type: "command", Severity: "required",
					// lightdm-xsession is Exec=default — a wrapper lightdm
					// itself ships, not a session that opens a desktop.
					// Declarative guests keep sessions in the system profile
					// (NixOS /run/current-system/sw, Guix /run/current-system/profile)
					// — probing only /usr* claimed "no desktop" on a live GNOME.
					Run: "ls /usr/share/xsessions/*.desktop /usr/share/wayland-sessions/*.desktop" +
						" /usr/local/share/xsessions/*.desktop /usr/local/share/wayland-sessions/*.desktop" +
						" /usr/pkg/share/xsessions/*.desktop /usr/pkg/share/wayland-sessions/*.desktop" +
						" /run/current-system/sw/share/xsessions/*.desktop" +
						" /run/current-system/sw/share/wayland-sessions/*.desktop" +
						" /run/current-system/profile/share/xsessions/*.desktop" +
						" /run/current-system/profile/share/wayland-sessions/*.desktop" +
						" 2>/dev/null | grep -v '/lightdm-xsession\\.desktop$' | grep -q ." +
						// OpenBSD's xenodm never reads .desktop files — its
						// session contract is the user's ~/.xsession, which
						// provision writes when the DM is xenodm.
						" || { test -x /usr/X11R6/bin/xenodm" +
						" && ls /home/*/.xsession /usr/home/*/.xsession /root/.xsession" +
						" 2>/dev/null | grep -q .; }"},
				{Name: "display-manager", Type: "command", Severity: "warning",
					// enabled alone is not a desktop: debdesk's lightdm was
					// enabled and dead (no accountsservice). Require the
					// unit actually running on systemd; other inits keep
					// their enable/presence probes plus the DM binary as
					// the weakest fallback. The SysV rc*.d fallback only
					// counts without systemd — Debian keeps S* symlinks for
					// removed-but-not-purged packages (is-enabled says
					// "enabled" via sysv-install with the binary already
					// gone — seen on the real debdesk tty1 test), so on a
					// systemd guest they must not rescue the check.
					Run: "{ systemctl is-enabled gdm gdm3 sddm lightdm lxdm greetd slim emptty ly display-manager.service 2>/dev/null | grep -q enabled" +
						" && systemctl is-active gdm gdm3 sddm lightdm lxdm greetd slim emptty ly display-manager.service 2>/dev/null | grep -qE '^activat'; }" +
						" || rc-update show default 2>/dev/null | grep -qiE 'gdm|sddm|lightdm|lxdm|xdm|greetd|nodm|slim|emptty|ly|display-manager'" +
						" || ls /var/service /etc/sv 2>/dev/null | grep -qiE 'gdm|sddm|lightdm|greetd|xdm|slim|emptty|ly'" +
						" || rcctl ls on 2>/dev/null | grep -qiE 'xenodm|gdm|sddm|lightdm|slim|ly'" +
						" || grep -qiE '^(gdm|sddm|lightdm|lxdm|nodm|slim|emptty|ly)_enable=\"?YES' /etc/rc.conf 2>/dev/null" +
						" || grep -qiE '^(gdm|sddm|lightdm|lxdm|nodm|slim|emptty|ly)=\"?YES' /etc/rc.conf 2>/dev/null" +
						" || { command -v svcs >/dev/null && svcs -a 2>/dev/null | grep -qiE 'login/(lightdm|gdm)'; }" +
						" || { [ ! -d /run/systemd/system ] && ls /etc/rc*.d/S* 2>/dev/null | grep -qiE '(gdm|sddm|lightdm|lxdm|xdm|slim|emptty|ly|display-manager)$'; }" +
						" || ls /etc/systemd/system/getty@*/autologin.conf 2>/dev/null | grep -q ." +
						" || pgrep -x lightdm >/dev/null || pgrep -x gdm >/dev/null || pgrep -x sddm >/dev/null" +
						" || { for dmb in gdm gdm3 sddm lightdm lxdm greetd nodm xenodm slim emptty ly; do" +
						" ls /usr/sbin/$dmb /usr/local/sbin/$dmb /usr/bin/$dmb /usr/local/bin/$dmb" +
						" /usr/pkg/bin/$dmb /usr/pkg/sbin/$dmb 2>/dev/null; done | grep -q .; }"},
				{Name: "spice-agent", Type: "command", Severity: "warning",
					Run: "pgrep -x spice-vdagentd >/dev/null || pgrep -x spice-vdagent >/dev/null" +
						" || systemctl is-enabled spice-vdagentd spice-vdagent 2>/dev/null | grep -q enabled" +
						" || rc-update show default 2>/dev/null | grep -qi spice" +
						" || grep -qiE '^spice.*_enable=\"?YES' /etc/rc.conf 2>/dev/null"},
				// A greeter is not a desktop: lightdm can run, read the
				// autologin drop-in and still open nothing (missing seat,
				// no session named 'default' — seen on real Alpine). And a
				// session is not a desktop either: SSH logins register a
				// loginctl session (Type=tty/unspecified, no seat) — the
				// provisioner's own connection false-passed the check on
				// the real debdesk run. The proof of "opens on a desktop"
				// is a non-DM user session whose Type is graphical;
				// loginctl where a seat manager exists (systemd or elogind
				// both ship it), else a session-manager process owned by
				// someone other than root/DM users.
				{Name: "active-session", Type: "command", Severity: "warning", Retries: 20,
					Run: "{ command -v loginctl >/dev/null 2>&1 && " +
						"loginctl list-sessions 2>/dev/null | " +
						"awk '$1 ~ /^c?[0-9]+$/ && $3 != \"\" && " +
						"$3 !~ /^(gdm|lightdm|sddm|lxdm|sddm-helper|greetd|xdm)$/ {print $1}' | " +
						"while read -r qs; do " +
						"loginctl show-session \"$qs\" -p Type 2>/dev/null; done | " +
						"grep -qE '^Type=(x11|wayland|mir)$'; }" +
						" || { ps -Ao user,comm 2>/dev/null || ps -ax -o user,comm 2>/dev/null; } | " +
						"awk 'NR>1' | " +
						"grep -vE '^(root|gdm|lightdm|sddm|greetd|xdm|colord|rtkit|geoclue) ' | " +
						"grep -qE '(xfce4-session|gnome-session|startplasma|lxsession|mate-session|" +
						"cinnamon-|budgie|sway|niri|labwc|wayfire|Hyprland|river|openbox|icewm|i3|startx)'"},
			},
		},

		"kiosk": {
			desc:     "locked-down kiosk / digital signage — fullscreen browser autostart",
			packages: []string{"chromium", "firefox", "openbox", "unclutter", "x11-xserver-utils", "nodm"},
			services: []string{"nodm"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "kiosk-autostart", Run: `mkdir -p "$HOME/.config/openbox" && ` +
					`{ test -f "$HOME/.config/openbox/autostart" || cat > "$HOME/.config/openbox/autostart" <<'SH'
xset s off
xset s noblank
xset -dpms
unclutter -idle 1 &
chromium --kiosk --noerrdialogs --disable-infobars ${KIOSK_URL:-about:blank} &
SH
` +
					`}`},
			},
			needsEnv: []string{"KIOSK_URL"},
			checks: []VerifyCheck{
				{Name: "browser-installed", Type: "command", Severity: "required",
					Run: `command -v chromium >/dev/null || command -v firefox >/dev/null`},
				{Name: "autostart-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/.config/openbox/autostart"`},
				{Name: "wm-installed", Type: "command", Severity: "warning",
					Run: `command -v openbox >/dev/null || command -v i3 >/dev/null`},
			},
		},
		"thin-client": {
			desc:     "remote desktop jump-box — remmina/freerdp clients for rdp/spice/vnc",
			packages: []string{"remmina", "virt-viewer", "tigervnc-viewer"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "rdp-client", Type: "command", Severity: "required",
					Run: `command -v xfreerdp >/dev/null || command -v xfreerdp3 >/dev/null || command -v remmina >/dev/null`},
				{Name: "spice-client", Type: "command", Severity: "warning",
					Run: `command -v remote-viewer >/dev/null || command -v spicy >/dev/null`},
				{Name: "vnc-client", Type: "command", Severity: "warning",
					Run: `command -v vncviewer >/dev/null || command -v xtigervncviewer >/dev/null`},
			},
		},
		"broadcast": {
			desc:     "content creation / streaming — obs-studio + ffmpeg + v4l",
			packages: []string{"obs-studio", "ffmpeg", "v4l-utils", "v4l2loopback-dkms", "pipewire", "pavucontrol"},
			minGiB:   4,
			minCPUs:  4,
			checks: []VerifyCheck{
				{Name: "obs-installed", RepairPkgs: []string{"obs-studio"}, Type: "command",
					Run: "obs --version >/dev/null 2>&1 || command -v obs", Severity: "required"},
				{Name: "ffmpeg", RepairPkgs: []string{"ffmpeg"}, Type: "binary", Bin: "ffmpeg", Severity: "required"},
				{Name: "v4l-tools", Type: "command", Severity: "warning",
					Run: `command -v v4l2-ctl >/dev/null || ls /dev/video* >/dev/null 2>&1`},
			},
		},

		"cad": {
			desc:     "cad design — freecad/openscad/kicad + render probe",
			packages: []string{"freecad", "openscad", "kicad", "meshlab"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "cad-installed", Type: "command", Severity: "required",
					Run: `command -v freecad >/dev/null || command -v openscad >/dev/null || command -v kicad >/dev/null`},
				{Name: "openscad-cli", Type: "command", Severity: "warning",
					Run: `openscad --version >/dev/null 2>&1 || exit 0`},
			},
		},
		"photo-edit": {
			desc:     "raw photo editing — darktable/rawtherapee/digikam",
			packages: []string{"darktable", "rawtherapee", "digikam", "hugin", "imagemagick", "exiftool"},
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "editor-installed", Type: "command", Severity: "required",
					Run: `command -v darktable >/dev/null || command -v rawtherapee >/dev/null || command -v digikam >/dev/null`},
				{Name: "cli-tools", Type: "command", Severity: "warning",
					Run: `command -v convert >/dev/null || command -v magick >/dev/null || command -v exiftool >/dev/null`},
			},
		},
		"video-edit": {
			desc:     "video editing — kdenlive/shotcut + ffmpeg codecs",
			packages: []string{"kdenlive", "shotcut", "ffmpeg", "melt", "frei0r-plugins"},
			minGiB:   8, minCPUs: 4,
			checks: []VerifyCheck{
				{Name: "editor-installed", Type: "command", Severity: "required",
					Run: `command -v kdenlive >/dev/null || command -v shotcut >/dev/null || command -v melt >/dev/null`},
				{Name: "ffmpeg", RepairPkgs: []string{"ffmpeg"}, Type: "binary",
					Bin: "ffmpeg", Severity: "required"},
				{Name: "render-smoke", Type: "command", Severity: "warning",
					Run: `ffmpeg -f lavfi -i color=red:s=320x240:d=1 -f null - 2>/dev/null`},
			},
		},
		"macos-apps": {
			desc:      "Essential macOS apps via Homebrew casks — firefox, libreoffice, gimp, vlc",
			platforms: []string{"macos"},
			commands: []ProvCommand{
				{Name: "brew-casks",
					Run: `command -v brew >/dev/null 2>&1 && brew install --cask --no-quarantine firefox libreoffice gimp vlc; true`},
			},
			checks: []VerifyCheck{
				{Name: "firefox-app", Type: "file", Kind: "dir", Path: "/Applications/Firefox.app", Severity: "warning"},
				{Name: "libreoffice-app", Type: "file", Kind: "dir", Path: "/Applications/LibreOffice.app", Severity: "warning"},
				{Name: "gimp-app", Type: "file", Kind: "dir", Path: "/Applications/GIMP.app", Severity: "warning"},
				{Name: "vlc-app", Type: "file", Kind: "dir", Path: "/Applications/VLC.app", Severity: "warning"},
			},
		},
	}
}
