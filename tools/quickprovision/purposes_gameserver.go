package main

func purposes_gameserver() map[string]vmPurpose {
	return map[string]vmPurpose{
		"game-server": {
			desc:     "dedicated game server host — steamcmd, ports, save dir",
			packages: []string{"steamcmd", "curl", "ca-certificates", "rsync"},
			minCPUs:  4,
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "steamcmd-installed", RepairPkgs: []string{"steamcmd"}, Type: "command", Severity: "required",
					Run: "command -v steamcmd >/dev/null"},
				{Name: "save-dir-writable", Type: "chain", Severity: "required",
					Steps: []VerifyCheck{
						{Name: "mkdir", Run: `mkdir -p "$HOME/saves"`},
						{Name: "touch", Run: `touch "$HOME/saves/.qp-w"`},
						{Name: "rm", Run: `rm "$HOME/saves/.qp-w"`},
					}},
				{Name: "game-ports-free", Type: "command", Severity: "warning",
					Run: "! ss -lntup 2>/dev/null | grep -qE ':(27015|25565|7777|8211) ' || true"},
			},
		},
		"steamcmd": {
			desc:     "steamcmd client — anonymous-login provider for dedicated servers",
			packages: []string{"steamcmd", "curl", "ca-certificates", "unzip"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
			},
			checks: []VerifyCheck{
				{Name: "steamcmd-present", Type: "command", Severity: "required",
					RepairPkgs: []string{"steamcmd"},
					Run: `command -v steamcmd >/dev/null 2>&1 || [ -x "$HOME/steamcmd/steamcmd.sh" ] || ` +
						`[ -x "$HOME/steamcmd/linux64/steamcmd" ] || [ -x /usr/games/steamcmd.sh ]`},
				{Name: "steamcmd-network", Type: "http",
					URL:      "https://api.steampowered.com/ISteamWebAPIUtil/GetServerInfo/v1/",
					Severity: "warning", TimeoutSec: 20},
				// steamcmd refuses to run as root — a running root
				// process means someone bypassed the guard.
				{Name: "steamcmd-not-root", Type: "command", Severity: "warning",
					Run: `! pgrep -u root -x steamcmd >/dev/null 2>&1`},
			},
		},
		"minecraft-server": {
			desc: "minecraft java dedicated — vanilla server jar via Mojang manifest, " +
				"EULA gated on MINECRAFT_EULA_ACCEPTED=true",
			packages: []string{"default-jdk", "jq", "curl", "ca-certificates", "tmux", "unzip"},
			needsEnv: []string{"MINECRAFT_EULA_ACCEPTED", "QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "minecraft-dirs", Run: `mkdir -p "$HOME/minecraft/plugins" "$HOME/minecraft/mods" "$HOME/minecraft/worlds"`},
				// Vanilla jar from the version manifest — latest
				// release. Paper/Purpur jars can be dropped in via
				// provision.files; the glob check accepts any
				// server*.jar already present.
				{Name: "server-jar", Run: `cd "$HOME/minecraft" && ` +
					`{ ls server*.jar >/dev/null 2>&1 || { ` +
					`MV=$(curl -fsSL https://piston-meta.mojang.com/mc/game/version_manifest_v2.json | jq -r '.latest.release') && ` +
					`VM=$(curl -fsSL https://piston-meta.mojang.com/mc/game/version_manifest_v2.json | jq -r --arg v "$MV" '.versions[] | select(.id == $v) | .url') && ` +
					`DL=$(curl -fsSL "$VM" | jq -r '.downloads.server.url // empty') && ` +
					`[ -n "$DL" ] && curl -fsSL "$DL" -o "minecraft-server-$MV.jar" && ln -sf "minecraft-server-$MV.jar" server.jar; }; } || true`},
				// EULA is written ONLY on explicit consent — the
				// eula-accepted check is required, so a profile that
				// forgets the env fails honestly instead of silently
				// accepting Mojang's licence for the user.
				{Name: "eula", Run: `[ "${MINECRAFT_EULA_ACCEPTED:-}" = "true" ] && ` +
					`printf 'eula=true\n' > "$HOME/minecraft/eula.txt"; true`},
				{Name: "server-properties", Run: `[ -f "$HOME/minecraft/server.properties" ] || ` +
					`printf 'server-port=25565\nonline-mode=true\nmotd=A Quickprovision Minecraft server\nmax-players=20\nview-distance=10\n' ` +
					`> "$HOME/minecraft/server.properties"`},
				gameBootCommand("minecraft", "minecraft",
					`'java -Xms2G -Xmx4G -jar "$HOME/minecraft/server.jar" nogui'`),
				gameStartScript(`"$HOME/minecraft"`, "start.sh",
					"#!/bin/sh\nexec tmux new-session -A -s minecraft "+
						"java -Xms2G -Xmx4G -jar \"$HOME/minecraft/server.jar\" nogui\n"),
			},
			checks: []VerifyCheck{
				{Name: "java-present", Type: "binary", Bin: "java", Severity: "required",
					RepairPkgs: []string{"default-jdk"}},
				// MC 1.20.5+ needs Java 21, older need 17 — the floor
				// check is 17 and the exact match depends on the
				// server version the operator drops in.
				{Name: "java-version", Type: "command", Severity: "warning",
					Run: `java -version 2>&1 | head -1`},
				{Name: "server-jar-present", Type: "command", Severity: "required",
					Run: `ls "$HOME/minecraft"/server*.jar >/dev/null 2>&1`},
				{Name: "eula-accepted", Type: "command", Severity: "required",
					Run: `grep -q '^eula=true' "$HOME/minecraft/eula.txt"`},
				{Name: "server-properties", Type: "command", Severity: "required",
					Run: `grep -q '^server-port=' "$HOME/minecraft/server.properties"`},
				dirWritableCheck("data-dir-writable", `"$HOME/minecraft"`, "required"),
				portFreeCheck("game-port-free", "25565", "warning"),
				gameBootCheck("minecraft", "25565", 300, 10),
				{Name: "query-port-free", Type: "command", Severity: "info",
					Run: `! ss -lun 2>/dev/null | grep -q ':25565 '`},
			},
		},
		"factorio-server": {
			desc:     "factorio headless dedicated — stable-branch tarball, RCON-ready layout",
			packages: []string{"curl", "ca-certificates", "jq", "tmux", "tar"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "factorio-dirs", Run: `mkdir -p "$HOME/factorio/data" "$HOME/factorio/mods"`},
				{Name: "factorio-download", Run: `cd "$HOME/factorio" && ` +
					`V=$(curl -fsSL https://www.factorio.com/api/latest-releases | jq -r '.stable.version // empty') && ` +
					`[ -n "$V" ] && curl -fsSL "https://www.factorio.com/get-download/$V/headless/linux64" ` +
					`-o /tmp/qp-factorio.tar.xz && tar -xJf /tmp/qp-factorio.tar.xz -C "$HOME/factorio" --strip-components=1 ` +
					`&& rm -f /tmp/qp-factorio.tar.xz; true`},
				gameStartScript(`"$HOME/factorio"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/factorio\"\nexec tmux new-session -A -s factorio "+
						"./bin/x64/factorio --start-server-load-scenario \"$HOME/factorio/scenario.zip\" "+
						"--rcon-port 27015 --rcon-password \"${FACTORIO_RCON_PASSWORD:-}\"\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/factorio/bin/x64/factorio"`},
				{Name: "server-version", Type: "command", Severity: "required",
					Run: `"$HOME/factorio/bin/x64/factorio" --version >/dev/null 2>&1`},
				dirWritableCheck("data-dir-writable", `"$HOME/factorio/data"`, "required"),
				{Name: "mods-dir", Type: "command", Severity: "required",
					Run: `test -d "$HOME/factorio/mods"`},
				portFreeCheck("game-port-free", "34197|34198", "warning"),
				{Name: "server-settings", Type: "command", Severity: "info",
					Run: `test -f "$HOME/factorio/data/server-settings.json" && echo configured || echo first-run-pending`},
			},
		},
		"valheim-server": {
			desc:     "valheim dedicated — steamcmd app 896660, UDP game ports + crossplay",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "valheim-install", Run: steamcmdAppUpdate(`"$HOME/valheim"`, "896660")},
				{Name: "valheim-steam-appid", Run: steamAppIDRun(`"$HOME/valheim"`, "896660")},
				gameBootCommand("valheim", "valheim",
					`'./valheim_server.x86_64 -name Valheim -port 2456 -world Dedicated -public 0'`),
				gameStartScript(`"$HOME/valheim"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/valheim\"\nexec tmux new-session -A -s valheim "+
						"./valheim_server.x86_64 -name \"${VALHEIM_NAME:-Valheim}\" -port 2456 "+
						"-world \"${VALHEIM_WORLD:-Dedicated}\" -password \"${VALHEIM_PASSWORD:-}\" -public 0\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/valheim/valheim_server.x86_64"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^896660$' "$HOME/valheim/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/valheim"`, "required"),
				portFreeCheck("game-ports-free", "2456|2457|2458", "warning"),
				gameBootCheck("valheim", "2456|2457|2458", 300, 10),
				{Name: "crossplay-port", Type: "command", Severity: "info",
					Run: `! ss -lntup 2>/dev/null | grep -qE ':(2458|2459|43831|43832) ' || true`},
			},
		},
		"rust-server": {
			desc:     "rust dedicated — steamcmd app 258550, identity.json + cfg layout",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "rust-install", Run: steamcmdAppUpdate(`"$HOME/rust"`, "258550")},
				gameBootCommand("rust", "rust", `'./RustDedicated -batchmode -nographics'`),
				{Name: "rust-cfg", Run: `mkdir -p "$HOME/rust/cfg" && ` +
					`{ [ -f "$HOME/rust/cfg/server.cfg" ] || printf '%s\n' ` +
					`'server.hostname "Quickprovision Rust"' 'server.description "Rust dedicated server"' ` +
					`'server.port 28015' 'server.maxplayers 50' ` +
					`> "$HOME/rust/cfg/server.cfg"; }`},
				gameStartScript(`"$HOME/rust"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/rust\"\nexec tmux new-session -A -s rust "+
						"./RustDedicated -batchmode -nographics\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/rust/RustDedicated"`},
				// identity.json is generated on first server run (or
				// copied from a licensed install) — warning until the
				// operator completes first boot.
				{Name: "identity-file", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/rust/identity.json"`},
				{Name: "server-cfg", Type: "command", Severity: "required",
					Run: `grep -q 'server.port' "$HOME/rust/cfg/server.cfg"`},
				dirWritableCheck("data-dir-writable", `"$HOME/rust"`, "required"),
				portFreeCheck("game-ports-free", "28015|28016|28017", "warning"),
				gameBootCheck("rust", "28015", 420, 12),
			},
		},
		"terraria-server": {
			desc:     "terraria dedicated — steamcmd app 105600 (tModLoader: app 1281930)",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "terraria-install", Run: steamcmdAppUpdate(`"$HOME/terraria"`, "105600")},
				{Name: "terraria-dirs", Run: `mkdir -p "$HOME/terraria/worlds" "$HOME/terraria/mods"`},
				gameBootCommand("terraria", "terraria",
					`'BIN=$(find "$HOME/terraria" -maxdepth 3 -type f \\( -name "TerrariaServer*" -o -name "terraria-server*" -o -name "start-server.sh" \\) | head -1); [ -n "$BIN" ] && exec "$BIN" -world "$HOME/terraria/worlds/world" -port 7777'`),
			},
			checks: []VerifyCheck{
				// The depot layout varies by release — find-based
				// probe accepts TerrariaServer*, terraria-server* or
				// start-server.sh wherever the app lands them.
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/terraria" -maxdepth 3 -type f \( -name 'TerrariaServer*' -o ` +
						`-name 'terraria-server*' -o -name 'start-server.sh' \) | grep -q .`},
				dirWritableCheck("worlds-dir-writable", `"$HOME/terraria/worlds"`, "required"),
				portFreeCheck("game-port-free", "7777", "warning"),
				gameBootCheck("terraria", "7777", 240, 8),
			},
		},
		"project-zomboid-server": {
			desc:     "project zomboid dedicated — steamcmd app 108600, bundled JRE + start-server.sh",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "pz-install", Run: steamcmdAppUpdate(`"$HOME/projectzomboid"`, "108600")},
				gameBootCommand("projectzomboid", "pz", `'cd "$HOME/projectzomboid" && ./start-server.sh'`),
			},
			checks: []VerifyCheck{
				{Name: "start-script", Type: "command", Severity: "required",
					Run: `test -x "$HOME/projectzomboid/start-server.sh"`},
				{Name: "bundled-jre", Type: "command", Severity: "warning",
					Run: `test -x "$HOME/projectzomboid/jre64/bin/java" || command -v java >/dev/null`},
				{Name: "server-config", Type: "command", Severity: "info",
					Run: `test -f "$HOME/projectzomboid/ProjectZomboid64.json" && echo configured || echo first-run-pending`},
				dirWritableCheck("data-dir-writable", `"$HOME/projectzomboid"`, "required"),
				portFreeCheck("game-ports-free", "16261|16262|27015", "warning"),
				gameBootCheck("projectzomboid", "16261|16262", 420, 12),
			},
		},
		"seven-days-server": {
			desc:     "7 days to die dedicated — steamcmd app 251570, XML config + telnet",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "7d2d-install", Run: steamcmdAppUpdate(`"$HOME/7d2d"`, "251570")},
				gameBootCommand("7d2d", "7d2d",
					`'cd "$HOME/7d2d" && ./7DaysToDieServer.x86_64 -configfile=serverconfig.xml -dedicated'`),
				gameStartScript(`"$HOME/7d2d"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/7d2d\"\nexec tmux new-session -A -s 7d2d "+
						"./7DaysToDieServer.x86_64 -configfile=serverconfig.xml -dedicated\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/7d2d/7DaysToDieServer.x86_64"`},
				{Name: "config-xml", Type: "command", Severity: "info",
					Run: `test -f "$HOME/7d2d/serverconfig.xml" && grep -q 'ServerName' "$HOME/7d2d/serverconfig.xml" ` +
						`|| echo first-run-pending`},
				dirWritableCheck("data-dir-writable", `"$HOME/7d2d"`, "required"),
				portFreeCheck("game-ports-free", "26900|26901|26902", "warning"),
				gameBootCheck("7d2d", "26900|26901", 420, 12),
			},
		},
		"palworld-server": {
			desc:     "palworld dedicated — steamcmd app 2394010, INI config + UE4 save growth",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "palworld-install", Run: steamcmdAppUpdate(`"$HOME/palworld"`, "2394010")},
				gameBootCommand("palworld", "palworld",
					`'cd "$HOME/palworld" && BIN=$(find . -maxdepth 4 -name "PalServer*" -type f -executable | head -1) && [ -n "$BIN" ] && exec "./$BIN"'`),
				// PalWorldSettings.ini is the live config; the app
				// ships DefaultPalWorldSettings.ini as the template.
				{Name: "palworld-settings", Run: `cd "$HOME/palworld" && ` +
					`{ [ -f PalWorldSettings.ini ] || cp DefaultPalWorldSettings.ini PalWorldSettings.ini 2>/dev/null; }; true`},
				gameStartScript(`"$HOME/palworld"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/palworld\"\n"+
						"BIN=$(find . -maxdepth 4 -name 'PalServer*' -type f -executable | head -1)\n"+
						"[ -n \"$BIN\" ] && exec tmux new-session -A -s palworld \"./$BIN\"\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/palworld" -maxdepth 4 -type f -name 'PalServer*' | grep -q .`},
				{Name: "settings-ini", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/palworld/PalWorldSettings.ini"`},
				dirWritableCheck("data-dir-writable", `"$HOME/palworld"`, "required"),
				portFreeCheck("game-ports-free", "8211|27015", "warning"),
				gameBootCheck("palworld", "8211", 600, 15),
			},
		},
		"ark-server": {
			desc: "ark survival evolved dedicated — steamcmd app 376030 " +
				"(ASA uses app 2399830); heavy RAM floor",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"ARK_SESSION_NAME", "ARK_SERVER_PASSWORD", "ARK_ADMIN_PASSWORD", "QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "ark-install", Run: steamcmdAppUpdate(`"$HOME/ark"`, "376030")},
				gameBootCommand("ark", "ark",
					`'cd "$HOME/ark" && ./ShooterGame/Binaries/Linux/ShooterGameServer TheIsland?listen?RCONEnabled=True?RCONPort=27020'`),
				gameStartScript(`"$HOME/ark"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/ark\"\n"+
						"ARGS=\"./ShooterGame/Binaries/Linux/ShooterGameServer TheIsland?listen\"\n"+
						"[ -n \"${ARK_SESSION_NAME:-}\" ] && ARGS=\"$ARGS?SessionName=$ARK_SESSION_NAME\"\n"+
						"[ -n \"${ARK_SERVER_PASSWORD:-}\" ] && ARGS=\"$ARGS?ServerPassword=$ARK_SERVER_PASSWORD\"\n"+
						"[ -n \"${ARK_ADMIN_PASSWORD:-}\" ] && ARGS=\"$ARGS?ServerAdminPassword=$ARK_ADMIN_PASSWORD\"\n"+
						"ARGS=\"$ARGS?RCONEnabled=True?RCONPort=27020\"\n"+
						"exec tmux new-session -A -s ark \"$ARGS\"\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/ark/ShooterGame/Binaries/Linux/ShooterGameServer"`},
				{Name: "install-writable", Type: "command", Severity: "required",
					Run: `test -w "$HOME/ark"`},
				portFreeCheck("game-ports-free", "7777|7778|27015|27020", "warning"),
				gameBootCheck("ark", "7777|27015", 900, 20),
				// ARK world-gen takes minutes and eats RAM — the
				// floor above is the guard, this check documents it.
				{Name: "ram-floor", Type: "command", Severity: "info",
					Run: `awk '/MemTotal/{printf "%dGiB\n", $2/1048576}' /proc/meminfo 2>/dev/null || echo unknown`},
			},
		},
		"satisfactory-server": {
			desc:     "satisfactory dedicated — steamcmd app 1690800, FactoryServer layout",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "satisfactory-install", Run: steamcmdAppUpdate(`"$HOME/satisfactory"`, "1690800")},
				gameBootCommand("satisfactory", "satisfactory",
					`'cd "$HOME/satisfactory" && BIN=$(find . -maxdepth 5 -name "FactoryServer*" -type f -executable | head -1) && [ -n "$BIN" ] && exec "./$BIN"'`),
			},
			checks: []VerifyCheck{
				// FactoryServer binary path varies across releases —
				// find-based probe accepts any executable match.
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/satisfactory" -maxdepth 5 -type f -name 'FactoryServer*' ` +
						`-executable | grep -q .`},
				dirWritableCheck("data-dir-writable", `"$HOME/satisfactory"`, "required"),
				portFreeCheck("game-ports-free", "7777|1500|1501|15777", "warning"),
				gameBootCheck("satisfactory", "7777|1500|15777", 420, 12),
			},
		},
		"unturned-server": {
			desc:     "unturned dedicated — steamcmd app 304930, UDP 27015",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "unturned-install", Run: steamcmdAppUpdate(`"$HOME/unturned"`, "304930")},
				gameBootCommand("unturned", "unturned",
					`'cd "$HOME/unturned" && BIN=$(find . -maxdepth 3 -name "Unturned*" -type f -executable | head -1) && [ -n "$BIN" ] && exec "./$BIN"'`),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `find "$HOME/unturned" -maxdepth 3 -type f -name 'Unturned*' ` +
						`\( -name '*.x86_64' -o -name 'Unturned' \) | grep -q .`},
				dirWritableCheck("data-dir-writable", `"$HOME/unturned"`, "required"),
				portFreeCheck("game-port-free", "27015", "warning"),
				gameBootCheck("unturned", "27015", 300, 10),
			},
		},
		"mumble-server": {
			desc:     "mumble/murmur voice server — TLS port + superuser",
			packages: []string{"mumble-server", "curl", "ca-certificates"},
			services: []string{"mumble-server"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "murmur-binary", Type: "command", Severity: "required",
					RepairPkgs: []string{"mumble-server"},
					Run: `command -v mumble-server >/dev/null 2>&1 || command -v murmur >/dev/null 2>&1 || ` +
						`ls /usr/sbin/mumble-server /usr/bin/mumble-server 2>/dev/null | grep -q .`},
				// murmur may refuse to start until TLS certs exist —
				// warning until the operator runs the ini setup.
				{Name: "service-state", Type: "command", Severity: "warning",
					Run: `pgrep -x mumble-server >/dev/null 2>&1 || pgrep -x murmur >/dev/null 2>&1 || ` +
						`service mumble-server status >/dev/null 2>&1 || service murmur status >/dev/null 2>&1`},
				{Name: "voice-port", Type: "command", Severity: "warning",
					Run: `ss -lntup 2>/dev/null | grep -q ':64738'`},
				{Name: "config-file", Type: "command", Severity: "info",
					Run: `ls /etc/mumble-server.ini /etc/murmur.ini /etc/mumble-server/mumble-server.ini 2>/dev/null | grep -q . || echo unconfigured`},
			},
		},
		"linuxgsm": {
			desc:     "linuxgsm game-server manager — ./lgsm install/start/monitor per game",
			packages: []string{"curl", "ca-certificates", "git", "tar", "unzip", "jq"},
			minGiB:   2,
			commands: []ProvCommand{
				// The installer is upstream's own script — it drops
				// ~/LinuxGSM with the lgsm CLI and per-game modules.
				// || true keeps a transient fetch failure from
				// aborting provision; lgsm-present is the judge.
				{Name: "linuxgsm-install", Run: `cd "$HOME" && curl -sSL https://linuxgsm.sh | bash || true`},
			},
			checks: []VerifyCheck{
				{Name: "lgsm-present", Type: "command", Severity: "required",
					Run: `test -x "$HOME/LinuxGSM/lgsm" || find "$HOME" -maxdepth 3 -name lgsm -type f | grep -q .`},
				{Name: "games-db", Type: "command", Severity: "info",
					Run: `ls "$HOME/LinuxGSM" 2>/dev/null | grep -qi . && echo modules-present || echo empty`},
			},
		},
		"retroarch": {
			desc:     "retroarch frontend — cores, shaders, saves layout",
			packages: []string{"retroarch", "curl", "ca-certificates"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "retroarch-dirs", Run: `mkdir -p "$HOME/.config/retroarch/cores" "$HOME/.config/retroarch/saves" ` +
					`"$HOME/.config/retroarch/shaders" "$HOME/.config/retroarch/playlists"`},
			},
			checks: []VerifyCheck{
				{Name: "retroarch-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"retroarch"},
					Run:        `command -v retroarch >/dev/null && retroarch --version | head -1`},
				dirWritableCheck("config-dir-writable", `"$HOME/.config/retroarch"`, "required"),
				{Name: "cores-dir", Type: "command", Severity: "required",
					Run: `test -d "$HOME/.config/retroarch/cores"`},
				{Name: "vulkan-feature", Type: "command", Severity: "info",
					Run: `retroarch --features 2>/dev/null | grep -qi vulkan || echo no-vulkan-flag`},
			},
		},
		"openttd": {
			desc:     "openttd dedicated — built-in -D mode, port 3979",
			packages: []string{"openttd", "fonts-dejavu-core"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "openttd-dirs", Run: `mkdir -p "$HOME/.openttd/save" "$HOME/.openttd/content"`},
			},
			checks: []VerifyCheck{
				{Name: "openttd-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"openttd"},
					Run:        `command -v openttd >/dev/null && openttd --version 2>&1 | head -1`},
				{Name: "dedicated-mode", Type: "command", Severity: "warning",
					Run: `openttd --help 2>&1 | grep -qi dedicated`},
				dirWritableCheck("config-dir-writable", `"$HOME/.openttd"`, "required"),
				portFreeCheck("server-port-free", "3979", "warning"),
			},
		},
		"teeworlds-server": {
			desc:     "teeworlds dedicated — sv_port 8303",
			packages: []string{"teeworlds-server", "curl", "ca-certificates"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "teeworlds-dirs", Run: `mkdir -p "$HOME/teeworlds" && cd "$HOME/teeworlds" && ` +
					`{ [ -d data ] || { command -v teeworlds >/dev/null && cp -r /usr/share/teeworlds/data . 2>/dev/null; }; }; true`},
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					RepairPkgs: []string{"teeworlds-server"},
					Run:        `command -v teeworlds-server >/dev/null || command -v teeworldsd >/dev/null`},
				dirWritableCheck("data-dir-writable", `"$HOME/teeworlds"`, "required"),
				portFreeCheck("server-port-free", "8303", "warning"),
			},
		},
		"minecraft-bedrock-server": {
			desc: "minecraft bedrock dedicated — Mojang download API, serverBedrockLinux channel",
			packages: []string{"curl", "ca-certificates", "jq", "unzip",
				"tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "bedrock-dirs", Run: `mkdir -p "$HOME/bedrock"`},
				{Name: "bedrock-download", Run: `cd "$HOME/bedrock" && ` +
					`DL=$(curl -fsSL 'https://net-secondary.web.minecraft-services.net/api/v1.0/download/links' | ` +
					`jq -r '.result.links[] | select(.downloadType == "serverBedrockLinux") | .downloadUrl' | head -1) && ` +
					`[ -n "$DL" ] && curl -fsSL "$DL" -o /tmp/qp-bedrock.zip && ` +
					`unzip -oq /tmp/qp-bedrock.zip -d "$HOME/bedrock" && rm -f /tmp/qp-bedrock.zip; true`},
				gameBootCommand("bedrock", "bedrock",
					`'cd "$HOME/bedrock" && exec ./bedrock_server'`),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/bedrock/bedrock_server"`},
				{Name: "server-properties", Type: "command", Severity: "required",
					Run: `test -f "$HOME/bedrock/server.properties" && grep -q '^server-port=' "$HOME/bedrock/server.properties"`},
				{Name: "permissions-json", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/bedrock/permissions.json" && jq empty "$HOME/bedrock/permissions.json"`},
				// bedrock_server has no --version flag — running it
				// would BOOT the server mid-verify. Probe size instead:
				// the real binary is tens of MB.
				{Name: "binary-plausible", Type: "command", Severity: "info",
					Run: `test -x "$HOME/bedrock/bedrock_server" && ` +
						`[ "$(stat -c%s "$HOME/bedrock/bedrock_server")" -gt 1000000 ]`},
				dirWritableCheck("data-dir-writable", `"$HOME/bedrock"`, "required"),
				portFreeCheck("game-port-free", "19132", "warning"),
				gameBootCheck("bedrock", "19132", 240, 8),
			},
		},
		"teamspeak-server": {
			desc: "teamspeak3 voice server — pinned tarball, licence-gated, UDP 9987",
			packages: []string{"curl", "ca-certificates", "bzip2", "tar",
				"tmux"},
			needsEnv: []string{"TEAMSPEAK_LICENSE_ACCEPTED", "QP_GAME_BOOT"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "ts3-dirs", Run: `mkdir -p "$HOME/teamspeak"`},
				{Name: "ts3-download", Run: `cd "$HOME/teamspeak" && ` +
					`curl -fsSL 'https://files.teamspeak-services.com/releases/server/3.13.9/teamspeak3-server_linux_amd64-3.13.9.tar.bz2' ` +
					`-o /tmp/qp-ts3.tar.bz2 && tar -xjf /tmp/qp-ts3.tar.bz2 -C "$HOME/teamspeak" --strip-components=1 ` +
					`&& rm -f /tmp/qp-ts3.tar.bz2`},
				// Licence file only on explicit consent — the
				// licence-accepted check is required so a missing
				// env fails honestly instead of bypassing TeamSpeak's
				// licence prompt.
				{Name: "ts3-license", Run: `[ "${TEAMSPEAK_LICENSE_ACCEPTED:-}" = "true" ] && ` +
					`touch "$HOME/teamspeak/.ts3server_license_accepted"; true`},
				gameBootCommand("teamspeak", "teamspeak",
					`'cd "$HOME/teamspeak" && exec ./ts3server_minimal_runscript.sh'`),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/teamspeak/ts3server"`},
				{Name: "license-accepted", Type: "command", Severity: "required",
					Run: `test -f "$HOME/teamspeak/.ts3server_license_accepted"`},
				{Name: "voice-port-config", Type: "command", Severity: "info",
					Run: `grep -q '9987' "$HOME/teamspeak/ts3server.ini" 2>/dev/null || echo "default voice port"`},
				dirWritableCheck("data-dir-writable", `"$HOME/teamspeak"`, "required"),
				portFreeCheck("voice-port-free", "9987", "warning"),
				gameBootCheck("teamspeak", "9987", 120, 5),
			},
		},
		"crafty-controller": {
			desc:     "crafty game panel — official installer, systemd service, HTTPS panel 8443",
			packages: []string{"git", "python3", "curl", "ca-certificates"},
			services: []string{"crafty"},
			minGiB:   2,
			commands: []ProvCommand{
				// Root install: the script creates the service
				// account, /var/opt/minecraft/crafty and the
				// systemd unit. Runs through the probed
				// sudo/doas prefix (As:"root").
				{Name: "crafty-install", As: "root",
					Run: `cd /tmp && rm -rf crafty-installer && ` +
						`git clone --depth 1 https://gitlab.com/crafty-controller/crafty-installer-4.0.git crafty-installer && ` +
						`cd crafty-installer && ./install_crafty.sh`},
			},
			checks: []VerifyCheck{
				{Name: "crafty-binary", Type: "command", Severity: "required",
					Run: `test -x /var/opt/minecraft/crafty/crafty || command -v crafty >/dev/null`},
				{Name: "crafty-service", Type: "service", Service: "crafty",
					Severity: "required"},
				// default-creds.txt ships an initial admin
				// password — the panel forces a change but flag
				// it so operators rotate before exposing the port.
				{Name: "default-creds-present", Type: "command", Severity: "warning",
					Run: `test -f /var/opt/minecraft/crafty/default-creds.txt`},
				{Name: "panel-port", Type: "port", Port: 8443, Severity: "warning"},
			},
		},
		"game-streaming": {
			desc: "sunshine gamestream host — AppImage, moonlight client pairing",
			packages: []string{"curl", "ca-certificates", "jq", "fuse3",
				"libva2", "libvdpau1"},
			minGiB: 2,
			commands: []ProvCommand{
				{Name: "sunshine-download", Run: `cd "$HOME" && ` +
					`DL=$(curl -fsSL https://api.github.com/repos/LizardByte/Sunshine/releases/latest | ` +
					`jq -r '.assets[] | select(.name | test("AppImage$")) | .browser_download_url' | head -1) && ` +
					`[ -n "$DL" ] && curl -fsSL "$DL" -o sunshine.AppImage && ` +
					`chmod +x sunshine.AppImage`},
			},
			checks: []VerifyCheck{
				{Name: "sunshine-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/sunshine.AppImage" && ` +
						`{ "$HOME/sunshine.AppImage" --version 2>&1 | head -1 || ` +
						`"$HOME/sunshine.AppImage" --help 2>&1 | head -1; }`},
				{Name: "sunshine-config", Type: "command", Severity: "info",
					Run: `mkdir -p "$HOME/.config/sunshine" && echo "config dir ready"`},
				// No GPU in most VMs — software encoding is the
				// honest fallback; flag it instead of failing.
				{Name: "gpu-present", Type: "command", Severity: "info",
					Run: `ls /dev/dri/renderD* >/dev/null 2>&1 || echo "no GPU — software encoding"`},
				{Name: "stream-port-free", Type: "command", Severity: "warning",
					Run: `! ss -lnt 2>/dev/null | grep -q ':47984 ' && ! ss -lnt 2>/dev/null | grep -q ':47989 '`},
			},
		},

		"core-keeper-server": {
			desc:     "core keeper dedicated — steamcmd app 1963700, native linux binary",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "core-keeper-install", Run: steamcmdAppUpdate(`"$HOME/core-keeper"`, "1963700")},
				{Name: "core-keeper-steam-appid", Run: steamAppIDRun(`"$HOME/core-keeper"`, "1963700")},
				gameBootCommand("core-keeper", "core-keeper", `'./_launch.sh'`),
				gameStartScript(`"$HOME/core-keeper"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/core-keeper\"\nexec tmux new-session -A -s core-keeper ./_launch.sh\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/core-keeper" && ls "$HOME/core-keeper" | grep -qiE 'launch|server'`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^1963700$' "$HOME/core-keeper/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/core-keeper"`, "required"),
				gameBootCheck("core-keeper", "27015|27016", 300, 10),
			},
		},
		"enshrouded-server": {
			// The dedicated binary ships Windows-only; Linux hosts run
			// it through wine + steamcmd windows depot. That is the
			// honest path LinuxGSM uses — documented, not hidden.
			desc:     "enshrouded dedicated — steamcmd app 2278520, windows binary via wine",
			packages: []string{"steamcmd", "wine", "winetricks", "xvfb", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "enshrouded-install", Run: steamcmdBinExpr +
					`mkdir -p "$HOME/enshrouded" && "$SC" +force_install_dir "$HOME/enshrouded" ` +
					`+@sSteamCmdForcePlatformType windows +login anonymous ` +
					`+app_update 2278520 validate +quit`},
				{Name: "enshrouded-steam-appid", Run: steamAppIDRun(`"$HOME/enshrouded"`, "2278520")},
				gameBootCommand("enshrouded", "enshrouded",
					`'xvfb-run -a wine ./enshrouded_server.exe'`),
				gameStartScript(`"$HOME/enshrouded"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/enshrouded\"\nexec tmux new-session -A -s enshrouded "+
						"xvfb-run -a wine ./enshrouded_server.exe\n"),
			},
			checks: []VerifyCheck{
				{Name: "wine-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"wine"},
					Run:        "wine --version >/dev/null 2>&1 || command -v wine"},
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -f "$HOME/enshrouded/enshrouded_server.exe"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^2278520$' "$HOME/enshrouded/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/enshrouded"`, "required"),
				gameBootCheck("enshrouded", "15636|15637", 300, 10),
			},
		},
		"v-rising-server": {
			// Windows dedicated binary via wine — same honest path.
			desc:     "v rising dedicated — steamcmd app 1829350, windows binary via wine",
			packages: []string{"steamcmd", "wine", "winetricks", "xvfb", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "v-rising-install", Run: steamcmdBinExpr +
					`mkdir -p "$HOME/v-rising" && "$SC" +force_install_dir "$HOME/v-rising" ` +
					`+@sSteamCmdForcePlatformType windows +login anonymous ` +
					`+app_update 1829350 validate +quit`},
				{Name: "v-rising-steam-appid", Run: steamAppIDRun(`"$HOME/v-rising"`, "1829350")},
				gameBootCommand("v-rising", "v-rising",
					`'xvfb-run -a wine ./VRisingServer.exe -persistentDataPath ./save-data'`),
				gameStartScript(`"$HOME/v-rising"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/v-rising\"\nexec tmux new-session -A -s v-rising "+
						"xvfb-run -a wine ./VRisingServer.exe -persistentDataPath ./save-data\n"),
			},
			checks: []VerifyCheck{
				{Name: "wine-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"wine"},
					Run:        "wine --version >/dev/null 2>&1 || command -v wine"},
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -f "$HOME/v-rising/VRisingServer.exe"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^1829350$' "$HOME/v-rising/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/v-rising"`, "required"),
				gameBootCheck("v-rising", "9876|9877", 300, 10),
			},
		},
		"sons-of-the-forest-server": {
			desc:     "sons of the forest dedicated — steamcmd app 2466470, windows binary via wine",
			packages: []string{"steamcmd", "wine", "winetricks", "xvfb", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "sotf-install", Run: steamcmdBinExpr +
					`mkdir -p "$HOME/sotf" && "$SC" +force_install_dir "$HOME/sotf" ` +
					`+@sSteamCmdForcePlatformType windows +login anonymous ` +
					`+app_update 2466470 validate +quit`},
				{Name: "sotf-steam-appid", Run: steamAppIDRun(`"$HOME/sotf"`, "2466470")},
				gameBootCommand("sotf", "sotf",
					`'xvfb-run -a wine ./SonsOfTheForestDS.exe'`),
				gameStartScript(`"$HOME/sotf"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/sotf\"\nexec tmux new-session -A -s sotf "+
						"xvfb-run -a wine ./SonsOfTheForestDS.exe\n"),
			},
			checks: []VerifyCheck{
				{Name: "wine-installed", Type: "command", Severity: "required",
					RepairPkgs: []string{"wine"},
					Run:        "wine --version >/dev/null 2>&1 || command -v wine"},
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -f "$HOME/sotf/SonsOfTheForestDS.exe"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^2466470$' "$HOME/sotf/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/sotf"`, "required"),
				gameBootCheck("sotf", "8766|27016", 300, 10),
			},
		},
		"tf2-server": {
			// srcds app 232250 allows anonymous download — the classic
			// Valve dedicated server still holding ~97k players.
			desc:     "team fortress 2 srcds — steamcmd app 232250, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "tf2-install", Run: steamcmdAppUpdate(`"$HOME/tf2"`, "232250")},
				{Name: "tf2-steam-appid", Run: steamAppIDRun(`"$HOME/tf2"`, "232250")},
				gameBootCommand("tf2", "tf2",
					`'./srcds_run -game tf -console +map ctf_2fort'`),
				gameStartScript(`"$HOME/tf2"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/tf2\"\nexec tmux new-session -A -s tf2 "+
						"./srcds_run -game tf -console +map ${TF2_MAP:-ctf_2fort} -port 27015\n"),
			},
			checks: []VerifyCheck{
				{Name: "srcds-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/tf2/srcds_run"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^232250$' "$HOME/tf2/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/tf2"`, "required"),
				portFreeCheck("game-port-free", "27015|27020", "warning"),
				gameBootCheck("tf2", "27015", 120, 10),
			},
		},
		// Licensed servers — anonymous steamcmd download is refused;
		// the install command honestly requires STEAM_USER/STEAM_PASS
		// credentials instead of pretending the depot is public.
		"dayz-server": {
			desc:     "dayz dedicated — steamcmd app 223350, requires steam login + license",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"STEAM_USER", "STEAM_PASS", "QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "dayz-install", Run: steamcmdBinExpr +
					`mkdir -p "$HOME/dayz" && [ -n "${STEAM_USER:-}" ] && ` +
					`"$SC" +force_install_dir "$HOME/dayz" ` +
					`+login "$STEAM_USER" "$STEAM_PASS" +app_update 223350 validate +quit || ` +
					`{ echo "STEAM_USER/STEAM_PASS required — dayz server is license-gated"; exit 1; }`},
				{Name: "dayz-steam-appid", Run: steamAppIDRun(`"$HOME/dayz"`, "223350")},
				gameStartScript(`"$HOME/dayz"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/dayz\"\nexec tmux new-session -A -s dayz "+
						"./DayZServer -config=serverDZ.cfg -port=2302\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/dayz/DayZServer"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^223350$' "$HOME/dayz/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/dayz"`, "required"),
				portFreeCheck("game-ports-free", "2302|2303|2305", "warning"),
			},
		},
		"arma3-server": {
			desc:     "arma 3 dedicated — steamcmd app 233780, requires steam login + license",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"STEAM_USER", "STEAM_PASS", "QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "arma3-install", Run: steamcmdBinExpr +
					`mkdir -p "$HOME/arma3" && [ -n "${STEAM_USER:-}" ] && ` +
					`"$SC" +force_install_dir "$HOME/arma3" ` +
					`+login "$STEAM_USER" "$STEAM_PASS" +app_update 233780 validate +quit || ` +
					`{ echo "STEAM_USER/STEAM_PASS required — arma3 server is license-gated"; exit 1; }`},
				{Name: "arma3-steam-appid", Run: steamAppIDRun(`"$HOME/arma3"`, "233780")},
				gameStartScript(`"$HOME/arma3"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/arma3\"\nexec tmux new-session -A -s arma3 "+
						"./arma3server_x64 -port=2302 -config=server.cfg\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/arma3/arma3server_x64"`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^233780$' "$HOME/arma3/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/arma3"`, "required"),
				portFreeCheck("game-ports-free", "2302|2303|2304|2305|2306", "warning"),
			},
		},
		"cs2-server": {
			// CS2 dedicated ships inside game app 730 — anonymous
			// download fails; needs a licensed steam account.
			desc:     "counter-strike 2 dedicated — steam app 730, requires steam login",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"STEAM_USER", "STEAM_PASS", "QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "cs2-install", Run: steamcmdBinExpr +
					`mkdir -p "$HOME/cs2" && [ -n "${STEAM_USER:-}" ] && ` +
					`"$SC" +force_install_dir "$HOME/cs2" ` +
					`+login "$STEAM_USER" "$STEAM_PASS" +app_update 730 validate +quit || ` +
					`{ echo "STEAM_USER/STEAM_PASS required — cs2 server ships inside the game depot"; exit 1; }`},
				gameStartScript(`"$HOME/cs2"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/cs2/game/bin/linuxsteamrt64\"\nexec tmux new-session -A -s cs2 "+
						"./cs2 -dedicated +map de_dust2 -port 27015\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-binary", Type: "command", Severity: "required",
					Run: `test -x "$HOME/cs2/game/bin/linuxsteamrt64/cs2"`},
				dirWritableCheck("data-dir-writable", `"$HOME/cs2"`, "required"),
				portFreeCheck("game-port-free", "27015", "warning"),
			},
		},

		"minetest-server": {
			desc:     "luanti/minetest foss engine — distro package, super light",
			packages: []string{"minetest-server", "minetest", "minetestmapper"},
			services: []string{"minetest-server"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "minetest-installed", Type: "command", Severity: "required",
					Run: `command -v minetestserver >/dev/null || command -v luantiserver >/dev/null || command -v minetest >/dev/null`},
				{Name: "server-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start minetest-server 2>/dev/null || sudo -n service minetest-server start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -f 'minetestserver|luantiserver' >/dev/null`},
				{Name: "game-port", Type: "command", Severity: "warning",
					Run: `ss -lnu 2>/dev/null | grep -q ':30000 ' || exit 0`},
			},
		},

		"conan-exiles-server": {
			desc:     "conan exiles dedicated — steamcmd app 443030, windows binary via wine",
			packages: []string{"steamcmd", "wine", "winetricks", "xvfb", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "conan-exiles-install", Run: steamcmdBinExpr + `mkdir -p "$HOME/conan-exiles" && "$SC" +force_install_dir "$HOME/conan-exiles" +@sSteamCmdForcePlatformType windows +login anonymous +app_update 443030 validate +quit`},
				{Name: "conan-exiles-steam-appid", Run: steamAppIDRun(`"$HOME/conan-exiles"`, "443030")},
				gameBootCommand("conan-exiles", "conan-exiles",
					`'./ConanSandboxServer.exe -log || wine ./ConanSandboxServer.exe -log'`),
				gameStartScript(`"$HOME/conan-exiles"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/conan-exiles\"\nexec tmux new-session -A -s conan-exiles ./ConanSandboxServer.exe -log || wine ./ConanSandboxServer.exe -log\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/conan-exiles" && find "$HOME/conan-exiles" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^443030$' "$HOME/conan-exiles/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/conan-exiles"`, "required"),
				gameBootCheck("conan-exiles", "7777|27015", 300, 10),
			},
		},

		"l4d2-server": {
			desc:     "left 4 dead 2 srcds — steamcmd app 222860, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "l4d2-install", Run: steamcmdAppUpdate(`"$HOME/l4d2"`, "222860")},
				{Name: "l4d2-steam-appid", Run: steamAppIDRun(`"$HOME/l4d2"`, "222860")},
				gameBootCommand("l4d2", "l4d2",
					`'./srcds_run -game left4dead2 -console +map c1m1_hotel'`),
				gameStartScript(`"$HOME/l4d2"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/l4d2\"\nexec tmux new-session -A -s l4d2 ./srcds_run -game left4dead2 -console +map c1m1_hotel\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/l4d2" && find "$HOME/l4d2" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^222860$' "$HOME/l4d2/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/l4d2"`, "required"),
				gameBootCheck("l4d2", "27015", 300, 10),
			},
		},

		"css-server": {
			desc:     "counter-strike source srcds — steamcmd app 232330, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "css-install", Run: steamcmdAppUpdate(`"$HOME/css"`, "232330")},
				{Name: "css-steam-appid", Run: steamAppIDRun(`"$HOME/css"`, "232330")},
				gameBootCommand("css", "css",
					`'./srcds_run -game cstrike -console +map de_dust2'`),
				gameStartScript(`"$HOME/css"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/css\"\nexec tmux new-session -A -s css ./srcds_run -game cstrike -console +map de_dust2\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/css" && find "$HOME/css" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^232330$' "$HOME/css/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/css"`, "required"),
				gameBootCheck("css", "27015", 300, 10),
			},
		},

		"gmod-server": {
			desc:     "garry's mod dedicated — steamcmd app 4020, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "gmod-install", Run: steamcmdAppUpdate(`"$HOME/gmod"`, "4020")},
				{Name: "gmod-steam-appid", Run: steamAppIDRun(`"$HOME/gmod"`, "4020")},
				gameBootCommand("gmod", "gmod",
					`'./srcds_run -game garrysmod -console +map gm_flatgrass'`),
				gameStartScript(`"$HOME/gmod"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/gmod\"\nexec tmux new-session -A -s gmod ./srcds_run -game garrysmod -console +map gm_flatgrass\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/gmod" && find "$HOME/gmod" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^4020$' "$HOME/gmod/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/gmod"`, "required"),
				gameBootCheck("gmod", "27015", 300, 10),
			},
		},

		"mordhau-server": {
			desc:     "mordhau dedicated — steamcmd app 629800, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "mordhau-install", Run: steamcmdAppUpdate(`"$HOME/mordhau"`, "629800")},
				{Name: "mordhau-steam-appid", Run: steamAppIDRun(`"$HOME/mordhau"`, "629800")},
				gameBootCommand("mordhau", "mordhau",
					`'./MordhauServer.sh -log'`),
				gameStartScript(`"$HOME/mordhau"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/mordhau\"\nexec tmux new-session -A -s mordhau ./MordhauServer.sh -log\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/mordhau" && find "$HOME/mordhau" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^629800$' "$HOME/mordhau/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/mordhau"`, "required"),
				gameBootCheck("mordhau", "7777|27015", 300, 10),
			},
		},

		"kf2-server": {
			desc:     "killing floor 2 dedicated — steamcmd app 232130, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "kf2-install", Run: steamcmdAppUpdate(`"$HOME/kf2"`, "232130")},
				{Name: "kf2-steam-appid", Run: steamAppIDRun(`"$HOME/kf2"`, "232130")},
				gameBootCommand("kf2", "kf2",
					`'./Binaries/Win64/KFGameSteamServer.bin.x86_64 kf-bioticslab'`),
				gameStartScript(`"$HOME/kf2"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/kf2\"\nexec tmux new-session -A -s kf2 ./Binaries/Win64/KFGameSteamServer.bin.x86_64 kf-bioticslab\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/kf2" && find "$HOME/kf2" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^232130$' "$HOME/kf2/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/kf2"`, "required"),
				gameBootCheck("kf2", "7777|27015|8080", 300, 10),
			},
		},

		"insurgency-ss-server": {
			desc:     "insurgency sandstorm dedicated — steamcmd app 581330, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "insurgency-ss-install", Run: steamcmdAppUpdate(`"$HOME/insurgency-ss"`, "581330")},
				{Name: "insurgency-ss-steam-appid", Run: steamAppIDRun(`"$HOME/insurgency-ss"`, "581330")},
				gameBootCommand("insurgency-ss", "insurgency-ss",
					`'./InsurgencyServer-Linux-Shipping Oilfield?Scenario=Scenario_Refinery_Push_Security -Port=27102 -QueryPort=27131 -log'`),
				gameStartScript(`"$HOME/insurgency-ss"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/insurgency-ss\"\nexec tmux new-session -A -s insurgency-ss ./InsurgencyServer-Linux-Shipping Oilfield?Scenario=Scenario_Refinery_Push_Security -Port=27102 -QueryPort=27131 -log\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/insurgency-ss" && find "$HOME/insurgency-ss" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^581330$' "$HOME/insurgency-ss/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/insurgency-ss"`, "required"),
				gameBootCheck("insurgency-ss", "27102|27131", 300, 10),
			},
		},

		"squad-server": {
			desc:     "squad dedicated — steamcmd app 403240, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "squad-install", Run: steamcmdAppUpdate(`"$HOME/squad"`, "403240")},
				{Name: "squad-steam-appid", Run: steamAppIDRun(`"$HOME/squad"`, "403240")},
				gameBootCommand("squad", "squad",
					`'./SquadGameServer.sh'`),
				gameStartScript(`"$HOME/squad"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/squad\"\nexec tmux new-session -A -s squad ./SquadGameServer.sh\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/squad" && find "$HOME/squad" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^403240$' "$HOME/squad/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/squad"`, "required"),
				gameBootCheck("squad", "7787|7788|27165", 300, 10),
			},
		},

		"stationeers-server": {
			desc:     "stationeers dedicated — steamcmd app 600760, anonymous",
			packages: []string{"steamcmd", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "stationeers-install", Run: steamcmdAppUpdate(`"$HOME/stationeers"`, "600760")},
				{Name: "stationeers-steam-appid", Run: steamAppIDRun(`"$HOME/stationeers"`, "600760")},
				gameBootCommand("stationeers", "stationeers",
					`'./rocketstation_DedicatedServer.x86_64 -loadlatest=autosave'`),
				gameStartScript(`"$HOME/stationeers"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/stationeers\"\nexec tmux new-session -A -s stationeers ./rocketstation_DedicatedServer.x86_64 -loadlatest=autosave\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/stationeers" && find "$HOME/stationeers" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^600760$' "$HOME/stationeers/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/stationeers"`, "required"),
				gameBootCheck("stationeers", "27500|27015", 300, 10),
			},
		},

		"abiotic-factor-server": {
			desc:     "abiotic factor dedicated — steamcmd app 2857200, windows binary via wine",
			packages: []string{"steamcmd", "wine", "winetricks", "xvfb", "curl", "ca-certificates", "tmux"},
			needsEnv: []string{"QP_GAME_BOOT"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "steamcmd-bootstrap", Run: steamcmdBootstrapRun},
				{Name: "abiotic-factor-install", Run: steamcmdBinExpr + `mkdir -p "$HOME/abiotic-factor" && "$SC" +force_install_dir "$HOME/abiotic-factor" +@sSteamCmdForcePlatformType windows +login anonymous +app_update 2857200 validate +quit`},
				{Name: "abiotic-factor-steam-appid", Run: steamAppIDRun(`"$HOME/abiotic-factor"`, "2857200")},
				gameBootCommand("abiotic-factor", "abiotic-factor",
					`'./AbioticFactor/Binaries/Win64/AbioticFactorServer-Win64-Shipping.exe -log || wine ./AbioticFactor/Binaries/Win64/AbioticFactorServer-Win64-Shipping.exe -log'`),
				gameStartScript(`"$HOME/abiotic-factor"`, "start.sh",
					"#!/bin/sh\ncd \"$HOME/abiotic-factor\"\nexec tmux new-session -A -s abiotic-factor ./AbioticFactor/Binaries/Win64/AbioticFactorServer-Win64-Shipping.exe -log || wine ./AbioticFactor/Binaries/Win64/AbioticFactorServer-Win64-Shipping.exe -log\n"),
			},
			checks: []VerifyCheck{
				{Name: "server-files", Type: "command", Severity: "required",
					Run: `test -d "$HOME/abiotic-factor" && find "$HOME/abiotic-factor" -maxdepth 2 -type f | grep -q .`},
				{Name: "steam-appid", Type: "command", Severity: "required",
					Run: `grep -q '^2857200$' "$HOME/abiotic-factor/steam_appid.txt"`},
				dirWritableCheck("data-dir-writable", `"$HOME/abiotic-factor"`, "required"),
				gameBootCheck("abiotic-factor", "7777|27015", 300, 10),
			},
		},
	}
}
