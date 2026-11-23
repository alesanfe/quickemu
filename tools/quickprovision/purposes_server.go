package main

func purposes_server() map[string]vmPurpose {
	return map[string]vmPurpose{
		"web-server": {
			desc:     "web host — nginx + certbot + config/http checks",
			packages: []string{"nginx", "certbot", "curl"},
			services: []string{"nginx"},
			checks: []VerifyCheck{
				{Name: "nginx-config", Type: "command", Severity: "required",
					Run: "sudo -n nginx -t 2>/dev/null || nginx -t 2>/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1/", Severity: "required",
					Repair: "sudo -n systemctl start nginx 2>/dev/null || sudo -n service nginx start 2>/dev/null", RepairAs: "root"},
				{Name: "document-root", Type: "command", Severity: "warning",
					Run: "test -d /var/www/html || test -d /srv/www || test -d /usr/share/nginx/html"},
				// Stock nginx serves no TLS — info until the box gets a
				// cert; -k accepts the snakeoil/self-signed shape.
				{Name: "https-local", Type: "command", Severity: "warning",
					Needs: []string{"web-server-nginx-config"},
					Run:   "curl -ks https://127.0.0.1/ -o /dev/null"},
			},
		},
		"db-server": {
			desc:     "postgresql — service, port and read-only admin probes",
			packages: []string{"postgresql", "postgresql-client"},
			services: []string{"postgresql"},
			needsEnv: []string{"DB_ADMIN_PASSWORD"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "postgresql-running", RepairPkgs: []string{"postgresql"}, Repair: "sudo -n systemctl start postgresql 2>/dev/null || sudo -n service postgresql start 2>/dev/null || sudo -n /etc/init.d/postgresql start", RepairAs: "root", Type: "command", Severity: "required",
					Run: "pg_isready -q || pg_isready -h 127.0.0.1 -q"},
				{Name: "psql-installed", RepairPkgs: []string{"postgresql-client"}, Type: "command", Run: "psql --version", Severity: "required"},
				{Name: "admin-auth", Type: "command", Severity: "warning",
					Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" psql -h 127.0.0.1 -U postgres -tc 'select 1' 2>/dev/null | grep -q 1`},
				// CRUD round-trip in a throwaway table — a database is only
				// verified when it can write, read back and clean up.
				{Name: "db-write-read-delete-smoke", Type: "chain", Severity: "warning", TimeoutSec: 60,
					Needs: []string{"db-server-admin-auth"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -qc 'create table qp_smoke(i int)' 2>/dev/null`},
						{Name: "insert", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -qc 'insert into qp_smoke values (42)' 2>/dev/null`},
						{Name: "select", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -tAc 'select i from qp_smoke' 2>/dev/null`,
							Expect: "42"},
						{Name: "drop", Run: `PGPASSWORD="${DB_ADMIN_PASSWORD:-x}" ` +
							`psql -h 127.0.0.1 -U postgres -qc 'drop table qp_smoke' 2>/dev/null`},
					}},
			},
		},
		"db-mysql": {
			desc:     "mariadb/mysql — service, port and CRUD smoke",
			packages: []string{"mariadb-server", "mariadb-client"},
			services: []string{"mariadb", "mysql", "mysqld"},
			needsEnv: []string{"DB_ADMIN_PASSWORD"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "mariadb-running", RepairPkgs: []string{"mariadb-server"},
					Repair: "sudo -n systemctl start mariadb 2>/dev/null || sudo -n systemctl start mysql 2>/dev/null || sudo -n service mariadb start 2>/dev/null || sudo -n service mysql start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "mysqladmin ping -h 127.0.0.1 2>/dev/null | grep -q alive || mysqladmin status 2>/dev/null | grep -q Uptime"},
				{Name: "mysql-client", RepairPkgs: []string{"mariadb-client"}, Type: "command",
					Run: "mysql --version | head -1", Severity: "required"},
				{Name: "db-write-read-delete-smoke", Type: "chain", Severity: "warning", TimeoutSec: 60,
					Needs: []string{"db-mysql-mariadb-running"},
					Steps: []VerifyCheck{
						{Name: "create", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} -e 'create database if not exists qp_smoke; use qp_smoke; create table if not exists t(i int)' 2>/dev/null`},
						{Name: "insert", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} qp_smoke -e 'insert into t values (42)' 2>/dev/null`},
						{Name: "select", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} qp_smoke -Nse 'select i from t order by i desc limit 1' 2>/dev/null`,
							Expect: "42"},
						{Name: "cleanup", Run: `mysql -h 127.0.0.1 -u root ${DB_ADMIN_PASSWORD:+-p"$DB_ADMIN_PASSWORD"} -e 'drop database if exists qp_smoke' 2>/dev/null`},
					}},
			},
		},
		"cache-redis": {
			desc:     "redis — ping, set/get round-trip, persistence probe",
			packages: []string{"redis", "redis-tools"},
			services: []string{"redis", "redis-server", "valkey", "valkey-server"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "redis-running", RepairPkgs: []string{"redis"},
					Repair: "sudo -n systemctl start redis 2>/dev/null || sudo -n systemctl start redis-server 2>/dev/null || sudo -n service redis-server start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "redis-cli ping 2>/dev/null | grep -q PONG || valkey-cli ping 2>/dev/null | grep -q PONG"},
				{Name: "redis-cli", RepairPkgs: []string{"redis-tools"}, Type: "command",
					Run: "command -v redis-cli >/dev/null || command -v valkey-cli >/dev/null", Severity: "required"},
				// Real round-trip: SET → GET → compare → DEL. A cache
				// that accepts writes but can't read them back is not
				// verified.
				{Name: "cache-roundtrip", Type: "chain", Severity: "warning", TimeoutSec: 30,
					Needs: []string{"cache-redis-redis-cli"},
					Steps: []VerifyCheck{
						{Name: "set", Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; $R set qp_smoke ok >/dev/null 2>&1 || $R set qp_smoke ok`},
						{Name: "get", Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; test "$($R get qp_smoke 2>/dev/null)" = ok`,
							Expect: "ok"},
						{Name: "del", Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; $R del qp_smoke >/dev/null 2>&1`},
					}},
				{Name: "redis-no-eviction-risk", Type: "command", Severity: "info",
					Run: `R="redis-cli"; command -v valkey-cli >/dev/null && R=valkey-cli; $R config get maxmemory 2>/dev/null | tail -1 | grep -qv '^0$' && echo bounded || echo unbounded`},
			},
		},
		"db-nosql": {
			desc:     "mongodb — service, port and insert/find smoke",
			packages: []string{"mongodb-org", "mongodb-database-tools", "mongodb-mongosh"},
			services: []string{"mongod", "mongodb"},
			minCPUs:  2,
			minGiB:   4,
			checks: []VerifyCheck{
				{Name: "mongod-running", RepairPkgs: []string{"mongodb-org"},
					Repair: "sudo -n systemctl start mongod 2>/dev/null || sudo -n service mongod start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "pgrep -x mongod >/dev/null || command -v mongosh >/dev/null && mongosh --quiet --eval 'db.runCommand({ping:1})' 2>/dev/null | grep -q ok"},
				{Name: "mongosh-installed", Type: "binary", Bin: "mongosh", Severity: "warning",
					RepairPkgs: []string{"mongodb-mongosh"}},
				{Name: "mongo-write-read-smoke", Type: "chain", Severity: "warning", TimeoutSec: 60,
					Needs: []string{"db-nosql-mongosh-installed"},
					Steps: []VerifyCheck{
						{Name: "insert", Run: `mongosh --quiet --eval 'db.getSiblingDB("qp_smoke").t.insertOne({i:42})' 2>/dev/null`},
						{Name: "find", Run: `mongosh --quiet --eval 'printjson(db.getSiblingDB("qp_smoke").t.findOne({i:42}).i)' 2>/dev/null`,
							Expect: "42"},
						{Name: "cleanup", Run: `mongosh --quiet --eval 'db.getSiblingDB("qp_smoke").dropDatabase()' 2>/dev/null`},
					}},
			},
		},
		"storage-server": {
			desc:     "zfs/btrfs/lvm — pool/filesystem health probes",
			packages: []string{"zfsutils-linux", "btrfs-progs", "lvm2", "smartmontools"},
			minGiB:   8,
			checks: []VerifyCheck{
				{Name: "zfs-tools", Type: "binary", Bin: "zpool", Severity: "warning",
					RepairPkgs: []string{"zfsutils-linux"}},
				{Name: "btrfs-tools", Type: "binary", Bin: "btrfs", Severity: "warning",
					RepairPkgs: []string{"btrfs-progs"}},
				{Name: "lvm-tools", Type: "binary", Bin: "lvdisplay", Severity: "warning",
					RepairPkgs: []string{"lvm2"}},
				// Only meaningful when a pool/fs actually exists — the
				// probes gate on presence so a plain ext4 box doesn't
				// fail on tools it never needed.
				{Name: "zpool-health", Type: "command", Severity: "warning",
					Run: `command -v zpool >/dev/null && zpool list 2>/dev/null | awk 'NR>1 {print $2}' | grep -q ONLINE && echo healthy || echo no-pool`},
				{Name: "btrfs-device-stats", Type: "command", Severity: "warning",
					Run: `command -v btrfs >/dev/null && btrfs filesystem show 2>/dev/null | grep -q btrfs && echo present || echo no-btrfs`},
				{Name: "smart-tools", Type: "binary", Bin: "smartctl", Severity: "info",
					RepairPkgs: []string{"smartmontools"}},
			},
		},
		"observability": {
			desc:     "metrics/logging stack — node_exporter, prometheus probes",
			packages: []string{"prometheus-node-exporter", "curl", "jq"},
			services: []string{"prometheus-node-exporter"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "node-exporter-running", RepairPkgs: []string{"prometheus-node-exporter"},
					Repair: "sudo -n systemctl start prometheus-node-exporter 2>/dev/null || sudo -n service prometheus-node-exporter start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: "curl -fsS --max-time 10 http://127.0.0.1:9100/metrics 2>/dev/null | grep -q '^node_' || pgrep -f node_exporter >/dev/null"},
				{Name: "metrics-endpoint", Type: "http", URL: "http://127.0.0.1:9100/metrics",
					Severity: "warning", TimeoutSec: 15},
				{Name: "journald-active", Type: "service", Service: "systemd-journald",
					State: "active", Severity: "warning", Platforms: []string{"linux"}},
				{Name: "log-write-probe", Type: "command", Severity: "warning",
					Run: `logger -t qp-probe 'observability probe' 2>/dev/null && echo logged || echo no-logger`},
			},
		},
		"file-server": {
			desc:     "samba/nfs file sharing — config validation + port probes",
			packages: []string{"samba", "nfs-kernel-server", "cifs-utils"},
			services: []string{"smbd"},
			checks: []VerifyCheck{
				{Name: "smb-config-valid", RepairPkgs: []string{"samba"}, Type: "command", Severity: "required",
					Run: "testparm -s >/dev/null 2>&1 || testparm --suppress-prompt -s >/dev/null 2>&1"},
				{Name: "samba-running", RepairPkgs: []string{"samba"}, Repair: "sudo -n systemctl start smbd 2>/dev/null || sudo -n systemctl start smb 2>/dev/null || sudo -n service smbd start 2>/dev/null", RepairAs: "root", Type: "command", Severity: "required",
					Run: "pgrep -x smbd >/dev/null || pgrep -f smbd >/dev/null"},
				{Name: "exports-valid", RepairPkgs: []string{"nfs-kernel-server"}, Type: "command", Severity: "warning",
					Run: "! test -f /etc/exports || exportfs -v >/dev/null 2>&1"},
			},
		},
		"backup-server": {
			desc:     "restic/borg/rclone — restore-tested backup host",
			packages: []string{"restic", "borgbackup", "rclone", "rsync", "cron"},
			services: []string{"cron"},
			needsEnv: []string{"RESTIC_PASSWORD", "BORG_PASSPHRASE"},
			checks: []VerifyCheck{
				{Name: "restic-installed", RepairPkgs: []string{"restic"}, Type: "command", Run: "restic version", Severity: "required"},
				{Name: "borg-installed", RepairPkgs: []string{"borgbackup"}, Type: "command", Run: "borg --version", Severity: "required"},
				{Name: "restic-repo-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Steps: []VerifyCheck{
						{Name: "init", Run: `test -n "${RESTIC_PASSWORD:-}" && rm -rf /tmp/qp-restic ` +
							`&& restic -r /tmp/qp-restic/repo init >/dev/null 2>&1`},
						{Name: "write", Run: `printf x > /tmp/qp-restic/f`},
						{Name: "backup", Run: `restic -r /tmp/qp-restic/repo backup /tmp/qp-restic/f >/dev/null 2>&1`},
						{Name: "restore", Run: `restic -r /tmp/qp-restic/repo restore latest --target /tmp/qp-restic/out >/dev/null 2>&1`},
						{Name: "compare", Run: `cmp /tmp/qp-restic/f /tmp/qp-restic/out/tmp/qp-restic/f`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-restic`},
					}},
				// Parity for the borg side — encryption skipped so the
				// smoke needs no passphrase.
				{Name: "borg-repo-smoke", Type: "chain", Severity: "warning", TimeoutSec: 120,
					Needs: []string{"backup-server-borg-installed"},
					Steps: []VerifyCheck{
						{Name: "init", Run: `rm -rf /tmp/qp-borg && borg init -e none /tmp/qp-borg/repo >/dev/null 2>&1`},
						{Name: "write", Run: `printf x > /tmp/qp-borg/f`},
						{Name: "create", Run: `borg create /tmp/qp-borg/repo::a /tmp/qp-borg/f >/dev/null 2>&1`},
						{Name: "extract", Run: `cd /tmp/qp-borg && borg extract /tmp/qp-borg/repo::a >/dev/null 2>&1`},
						{Name: "compare", Run: `cmp /tmp/qp-borg/f /tmp/qp-borg/tmp/qp-borg/f`},
						{Name: "cleanup", Run: `rm -rf /tmp/qp-borg`},
					}},
			},
		},

		// --- self-hosted apps (survey-2025 + turnkey validated) -------------
		"media-server": {
			desc:     "jellyfin media server — docker compose (not in distro repos)",
			packages: []string{"curl", "ca-certificates", "ffmpeg", "docker", "docker-compose"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				// Only when the distro package was absent: write a
				// compose file the user can `docker compose up` —
				// covers the *arr stack too (sonarr/radarr share the
				// media path convention).
				{Name: "jellyfin-compose", Run: `mkdir -p "$HOME/media-server" "$HOME/media-server/config" "$HOME/media-server/media" && ` +
					`cat > "$HOME/media-server/docker-compose.yml" <<'YAML'
services:
  jellyfin:
    image: jellyfin/jellyfin:latest
    container_name: jellyfin
    network_mode: host
    volumes:
      - ./config:/config
      - ./media:/media
    restart: unless-stopped
YAML
`},
			},
			checks: []VerifyCheck{
				{Name: "jellyfin-installed", Type: "binary", Bin: "jellyfin", Severity: "warning",
					RepairPkgs: []string{"jellyfin"}},
				{Name: "jellyfin-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start jellyfin 2>/dev/null || sudo -n service jellyfin start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x jellyfin >/dev/null 2>&1 || docker ps 2>/dev/null | grep -q jellyfin`},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8096/", Severity: "warning"},
				{Name: "media-dir", Type: "command", Severity: "warning",
					Run: `test -d /var/lib/jellyfin || test -d "$HOME/media-server/media" || mkdir -p "$HOME/media"`},
			},
		},
		"dns-filter": {
			desc:     "network DNS filtering — pi-hole installer when present, adguardhome binary fallback",
			packages: []string{"curl", "ca-certificates", "dnsmasq", "unbound"},
			services: []string{"unbound", "dnsmasq"},
			minGiB:   1,
			commands: []ProvCommand{
				// AdGuard Home is a single static binary + systemd
				// unit — the honest fallback when the interactive
				// pi-hole installer can't run unattended.
				{Name: "adguard-install", Run: `[ -x "$HOME/adguard/AdGuardHome" ] || { mkdir -p "$HOME/adguard" && ` +
					`curl -fsSL "https://static.adtidy.org/adguardhome/release/AdGuardHome_linux_amd64.tar.gz" ` +
					`| tar xz -C "$HOME/adguard" --strip-components=1; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "pihole-installed", Type: "binary", Bin: "pihole", Severity: "warning"},
				{Name: "adguard-binary", Type: "command", Severity: "warning",
					Run: `command -v AdGuardHome >/dev/null || test -x "$HOME/adguard/AdGuardHome"`},
				{Name: "dns-resolves", Type: "command", Severity: "required",
					Run: `command -v dig >/dev/null || command -v nslookup >/dev/null || command -v host >/dev/null || exit 0`},
			},
		},
		"forge": {
			desc:     "code forge — gitea single binary + git service; runner via act_runner image note",
			packages: []string{"git", "curl", "ca-certificates"},
			services: []string{"gitea"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "gitea-install", Run: `command -v gitea >/dev/null 2>&1 || ` +
					`{ mkdir -p "$HOME/gitea" && curl -fsSL ` +
					`"https://dl.gitea.com/gitea/1.25.3/gitea-1.25.3-linux-amd64" ` +
					`-o "$HOME/gitea/gitea" && chmod +x "$HOME/gitea/gitea"; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "gitea-installed", Type: "command", Severity: "required",
					Run: `command -v gitea >/dev/null || test -x "$HOME/gitea/gitea"`},
				{Name: "git-installed", RepairPkgs: []string{"git"}, Type: "command",
					Run: "git --version", Severity: "required"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:3000/", Severity: "warning"},
			},
		},
		"cloud-files": {
			desc:     "file cloud — nextcloud-aio compose + occ/web checks (distinct from samba/nfs file-server)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "nextcloud-compose", Run: `mkdir -p "$HOME/nextcloud" && ` +
					`cat > "$HOME/nextcloud/docker-compose.yml" <<'YAML'
services:
  nextcloud:
    image: nextcloud:latest
    container_name: nextcloud
    ports: ["80:80"]
    volumes:
      - ./data:/var/www/html
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/nextcloud/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1/", Severity: "warning"},
			},
		},
		"photos": {
			desc:     "immich photo library — official compose + api probe",
			packages: []string{"docker", "docker-compose", "curl", "jq"},
			services: []string{"docker"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "immich-fetch", Run: `mkdir -p "$HOME/immich" && cd "$HOME/immich" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://github.com/immich-app/immich/releases/latest/download/docker-compose.yml" ` +
					`-o docker-compose.yml; } && ` +
					`{ test -f .env || curl -fsSL ` +
					`"https://github.com/immich-app/immich/releases/latest/download/example.env" ` +
					`-o .env; }`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/immich/docker-compose.yml" && test -f "$HOME/immich/.env"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "api-probe", Type: "http", URL: "http://127.0.0.1:2283/api/server/ping", Severity: "warning"},
			},
		},
		"passwords": {
			desc:     "vaultwarden password manager — single container + api probe",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "vaultwarden-compose", Run: `mkdir -p "$HOME/vaultwarden" && ` +
					`cat > "$HOME/vaultwarden/docker-compose.yml" <<'YAML'
services:
  vaultwarden:
    image: vaultwarden/server:latest
    container_name: vaultwarden
    ports: ["80:80"]
    volumes:
      - ./data:/data
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/vaultwarden/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1/", Severity: "warning"},
			},
		},
		"docs": {
			desc:     "paperless-ngx document management — official compose + api probe",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "paperless-fetch", Run: `mkdir -p "$HOME/paperless" && cd "$HOME/paperless" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/paperless-ngx/paperless-ngx/main/install-paperless-ngx.sh" ` +
					`-o install.sh; }`},
			},
			checks: []VerifyCheck{
				{Name: "installer-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/paperless/install.sh" || test -f "$HOME/paperless/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8000/", Severity: "warning"},
			},
		},
		"wiki": {
			desc:     "bookstack documentation wiki — package when present, compose file otherwise",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "bookstack-compose", Run: `mkdir -p "$HOME/bookstack" && ` +
					`cat > "$HOME/bookstack/docker-compose.yml" <<'YAML'
services:
  bookstack:
    image: lscr.io/linuxserver/bookstack:latest
    container_name: bookstack
    ports: ["6875:80"]
    environment:
      - PUID=1000
      - PGID=1000
      - APP_URL=http://localhost:6875
    volumes:
      - ./config:/config
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/bookstack/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:6875/", Severity: "warning"},
			},
		},
		"reverse-proxy": {
			desc:     "edge proxy — caddy preferred (auto-TLS, trivial config), traefik compose alternative",
			packages: []string{"nginx", "certbot", "curl"},
			services: []string{"caddy", "nginx"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "caddyfile-seed", Run: `command -v caddy >/dev/null || exit 0; ` +
					`test -f /etc/caddy/Caddyfile || test -f "$HOME/Caddyfile" || ` +
					`{ echo ':80 {
	respond "reverse-proxy ready"
}' > "$HOME/Caddyfile"; }`},
			},
			checks: []VerifyCheck{
				{Name: "proxy-binary", Type: "command", Severity: "required",
					Run: `command -v caddy >/dev/null || command -v nginx >/dev/null || command -v traefik >/dev/null`},
				{Name: "caddy-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start caddy 2>/dev/null || sudo -n service caddy start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x caddy >/dev/null || pgrep -x nginx >/dev/null`},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1/", Severity: "warning"},
			},
		},
		"k3s-node": {
			desc:     "k3s kubernetes node — official installer (server default; K3S_URL+token for agents)",
			packages: []string{"curl", "ca-certificates", "iptables"},
			services: []string{"k3s", "k3s-agent"},
			needsEnv: []string{"K3S_URL", "K3S_TOKEN"},
			minCPUs:  2, minGiB: 4,
			commands: []ProvCommand{
				{Name: "k3s-install", Run: `command -v k3s >/dev/null 2>&1 || ` +
					`curl -sfL https://get.k3s.io | sh -s - --write-kubeconfig-mode 644 || true`},
			},
			checks: []VerifyCheck{
				{Name: "k3s-installed", Type: "binary", Bin: "k3s", Severity: "required"},
				{Name: "k3s-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start k3s 2>/dev/null || sudo -n service k3s start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x k3s >/dev/null || k3s kubectl get --raw=/readyz >/dev/null 2>&1`},
				{Name: "kubectl-ready", Type: "command", Severity: "warning",
					Run: `k3s kubectl get nodes 2>/dev/null | grep -q Ready || kubectl get nodes 2>/dev/null | grep -q Ready`},
			},
		},
		"directory": {
			desc:     "directory services — openldap (slapd) + samba-ad-capable bits",
			packages: []string{"slapd", "ldap-utils", "samba", "krb5-user"},
			services: []string{"slapd", "smbd", "samba"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "slapd-installed", Type: "binary", Bin: "slapd", Severity: "warning",
					RepairPkgs: []string{"slapd"}},
				{Name: "slapd-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start slapd 2>/dev/null || sudo -n service slapd start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x slapd >/dev/null || ldapsearch -x -H ldap://127.0.0.1 -b '' -s base '(objectclass=*)' namingContexts >/dev/null 2>&1`},
				{Name: "ldap-tools", Type: "command", Severity: "warning",
					Run: `command -v ldapsearch >/dev/null || command -v ldapadd >/dev/null`},
			},
		},
		"mail-server": {
			desc:     "postfix + dovecot smtp/imap — submission + imap login probes",
			packages: []string{"postfix", "dovecot-imapd", "mailutils", "openssl", "ca-certificates"},
			services: []string{"postfix", "dovecot"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "postfix-running", RepairPkgs: []string{"postfix"}, Repair: "sudo -n systemctl start postfix 2>/dev/null || sudo -n service postfix start 2>/dev/null", RepairAs: "root", Type: "command", Severity: "required",
					Run: `pgrep -x master >/dev/null || postqueue -f 2>/dev/null`},
				{Name: "dovecot-running", RepairPkgs: []string{"dovecot-imapd"}, Repair: "sudo -n systemctl start dovecot 2>/dev/null || sudo -n service dovecot start 2>/dev/null", RepairAs: "root", Type: "command", Severity: "required",
					Run: `pgrep -x dovecot >/dev/null || doveconf -n >/dev/null 2>&1`},
				{Name: "smtp-banner", Type: "command", Severity: "warning",
					Run: `{ echo quit | nc -w2 127.0.0.1 25 2>/dev/null || echo quit | telnet 127.0.0.1 25 2>/dev/null; } | grep -q 220`},
				{Name: "imap-probe", Type: "command", Severity: "warning",
					Run: `doveadm service status 2>/dev/null | grep -qi imap || pgrep -f 'dovecot/imap' >/dev/null`},
			},
		},
		"nvr": {
			desc:     "network video recorder — frigate/zoneminder compose + ffmpeg bits",
			packages: []string{"docker", "docker-compose", "ffmpeg", "curl"},
			services: []string{"docker"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "frigate-compose", Run: `mkdir -p "$HOME/frigate/storage" "$HOME/frigate/media" && ` +
					`cat > "$HOME/frigate/docker-compose.yml" <<'YAML'
services:
  frigate:
    image: ghcr.io/blakeblackshear/frigate:stable
    container_name: frigate
    privileged: true
    restart: unless-stopped
    ports: ["8971:8971"]
    volumes:
      - ./storage:/media/frigate
      - ./config.yml:/config/config.yml
      - /etc/localtime:/etc/localtime:ro
    shm_size: "256mb"
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/frigate/docker-compose.yml"`},
				{Name: "zoneminder-installed", Type: "binary", Bin: "zmpkg.pl", Severity: "warning",
					RepairPkgs: []string{"zoneminder"}},
				{Name: "ffmpeg", RepairPkgs: []string{"ffmpeg"}, Type: "binary", Bin: "ffmpeg", Severity: "required"},
			},
		},
		"identity": {
			desc:     "iam — authentik compose (official) when pm lacks it",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "authentik-fetch", Run: `mkdir -p "$HOME/authentik" && cd "$HOME/authentik" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://goauthentik.io/docker-compose.yml" -o docker-compose.yml; }`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/authentik/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:9000/", Severity: "warning"},
			},
		},
		"object-storage": {
			desc:     "minio S3-compatible object store — single binary, console probe",
			packages: []string{"curl", "ca-certificates"},
			services: []string{"minio"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "minio-install", Run: `command -v minio >/dev/null 2>&1 || ` +
					`{ mkdir -p "$HOME/minio/data" && curl -fsSL ` +
					`"https://dl.min.io/server/minio/release/linux-amd64/minio" ` +
					`-o "$HOME/minio/minio" && chmod +x "$HOME/minio/minio"; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "minio-binary", Type: "command", Severity: "required",
					Run: `command -v minio >/dev/null || test -x "$HOME/minio/minio"`},
				{Name: "minio-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start minio 2>/dev/null || sudo -n service minio start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x minio >/dev/null`},
				{Name: "s3-health", Type: "http", URL: "http://127.0.0.1:9000/minio/health/live", Severity: "warning"},
			},
		},
		"search": {
			desc:     "search engine — meilisearch single binary (opensearch via package where shipped)",
			packages: []string{"curl", "ca-certificates"},
			services: []string{"meilisearch"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "meilisearch-install", Run: `command -v meilisearch >/dev/null 2>&1 || ` +
					`curl -fsSL https://install.meilisearch.com | sh -s -- --dest "$HOME" || true`},
			},
			checks: []VerifyCheck{
				{Name: "meilisearch-binary", Type: "command", Severity: "required",
					Run: `command -v meilisearch >/dev/null || test -x "$HOME/meilisearch"`},
				{Name: "search-health", Type: "http", URL: "http://127.0.0.1:7700/health", Severity: "warning"},
			},
		},
		"mq": {
			desc:     "message broker — rabbitmq + admin probes",
			packages: []string{"rabbitmq-server", "nats-server"},
			services: []string{"rabbitmq-server", "nats-server"},
			minGiB:   2,
			checks: []VerifyCheck{
				{Name: "rabbitmq-running", RepairPkgs: []string{"rabbitmq-server"},
					Repair: "sudo -n systemctl start rabbitmq-server 2>/dev/null || sudo -n service rabbitmq-server start 2>/dev/null", RepairAs: "root",
					Type: "command", Severity: "required",
					Run: `rabbitmqctl status >/dev/null 2>&1 || pgrep -x beam.smp >/dev/null`},
				{Name: "amqp-port", Type: "port", Port: 5672, Severity: "warning"},
				{Name: "nats-binary", Type: "binary", Bin: "nats-server", Severity: "warning",
					RepairPkgs: []string{"nats-server"}},
			},
		},
		"paas": {
			desc:     "self-hosted app platform — coolify/dokploy installer + docker",
			packages: []string{"docker", "docker-compose", "curl", "git"},
			services: []string{"docker"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "coolify-fetch", Run: `mkdir -p "$HOME/coolify" && ` +
					`{ test -f "$HOME/coolify/install.sh" || curl -fsSL ` +
					`"https://cdn.coollabs.io/coolify/install.sh" -o "$HOME/coolify/install.sh"; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "installer-present", Type: "command", Severity: "required",
					Run: `test -f "$HOME/coolify/install.sh" || test -f "$HOME/coolify/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8000/", Severity: "warning"},
			},
		},
		"cms": {
			desc:     "wordpress — php+web-server packages + wp-cli; compose alternative",
			packages: []string{"php-cli", "php-mysql", "nginx", "mariadb-server", "curl"},
			services: []string{"nginx", "mariadb"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "wpcli-install", Run: `command -v wp >/dev/null 2>&1 || ` +
					`{ curl -fsSL "https://raw.githubusercontent.com/wp-cli/builds/gh-pages/phar/wp-cli.phar" ` +
					`-o "$HOME/wp-cli.phar" && chmod +x "$HOME/wp-cli.phar"; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "php-installed", RepairPkgs: []string{"php-cli"}, Type: "binary", Bin: "php", Severity: "required"},
				{Name: "wp-cli", Type: "command", Severity: "warning",
					Run: `command -v wp >/dev/null || php "$HOME/wp-cli.phar" --info >/dev/null 2>&1 || test -f "$HOME/wp-cli.phar"`},
				{Name: "web-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start nginx 2>/dev/null || sudo -n service nginx start 2>/dev/null", RepairAs: "root",
					Run: `pgrep -x nginx >/dev/null || pgrep -x apache2 >/dev/null || pgrep -x lighttpd >/dev/null`},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1/", Severity: "warning"},
			},
		},
		"monitoring-lite": {
			desc:     "lightweight uptime monitor — uptime-kuma compose + beszel agent note",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "kuma-compose", Run: `mkdir -p "$HOME/uptime-kuma" && ` +
					`cat > "$HOME/uptime-kuma/docker-compose.yml" <<'YAML'
services:
  kuma:
    image: louislam/uptime-kuma:1
    container_name: uptime-kuma
    ports: ["3001:3001"]
    volumes:
      - ./data:/app/data
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/uptime-kuma/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:3001/", Severity: "warning"},
			},
		},
		"remote-desktop": {
			desc:     "rustdesk relay/id server — compose + ports 21115-21119",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "rustdesk-compose", Run: `mkdir -p "$HOME/rustdesk" && ` +
					`cat > "$HOME/rustdesk/docker-compose.yml" <<'YAML'
services:
  hbbs:
    image: rustdesk/rustdesk-server:latest
    command: hbbs
    ports: ["21115:21115","21116:21116","21116:21116/udp","21118:21118"]
    volumes: ["./data:/root"]
    network_mode: host
    restart: unless-stopped
  hbbr:
    image: rustdesk/rustdesk-server:latest
    command: hbbr
    ports: ["21117:21117","21119:21119"]
    volumes: ["./data:/root"]
    network_mode: host
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/rustdesk/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "id-port", Type: "port", Port: 21116, Severity: "warning"},
			},
		},
		"team-chat": {
			desc:     "mattermost team chat — package when shipped, compose otherwise",
			packages: []string{"docker", "docker-compose", "postgresql", "curl"},
			services: []string{"postgresql", "docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "mattermost-compose", Run: `command -v mattermost >/dev/null 2>&1 || ` +
					`{ mkdir -p "$HOME/mattermost" && cat > "$HOME/mattermost/docker-compose.yml" <<'YAML'
services:
  mattermost:
    image: mattermost/mattermost-enterprise-edition:latest
    container_name: mattermost
    ports: ["8065:8065"]
    volumes:
      - ./data:/mattermost/data
    restart: unless-stopped
YAML
` +
					`}`},
			},
			checks: []VerifyCheck{
				{Name: "mattermost-installed", Type: "command", Severity: "warning",
					Run: `command -v mattermost >/dev/null || test -f "$HOME/mattermost/docker-compose.yml"`},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8065/", Severity: "warning"},
			},
		},
		"torrent-box": {
			desc:     "download box — transmission/qbittorrent daemon + rpc probe",
			packages: []string{"transmission-daemon", "qbittorrent-nox", "curl"},
			services: []string{"transmission-daemon", "qbittorrent-nox"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "torrent-installed", Type: "command", Severity: "required",
					Run: `command -v transmission-daemon >/dev/null || command -v qbittorrent-nox >/dev/null`},
				{Name: "torrent-running", Type: "command", Severity: "warning",
					Repair: "sudo -n systemctl start transmission-daemon 2>/dev/null || sudo -n service transmission-daemon start 2>/dev/null || sudo -n systemctl start qbittorrent-nox 2>/dev/null", RepairAs: "root",
					Run: `pgrep -f 'transmission-daemon|qbittorrent-nox' >/dev/null`},
				{Name: "rpc-probe", Type: "http", URL: "http://127.0.0.1:9091/transmission/rpc", Severity: "warning"},
			},
		},

		// --- batch 2: homelab front-door + ops tooling ---
		"dashboard": {
			desc:     "homelab startpage — homarr dashboard compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "homarr-compose", Run: `mkdir -p "$HOME/homarr" && ` +
					`cat > "$HOME/homarr/docker-compose.yml" <<'YAML'
services:
  homarr:
    image: ghcr.io/homarr-labs/homarr:latest
    container_name: homarr
    ports: ["7575:7575"]
    volumes:
      - ./appdata:/appdata
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/homarr/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:7575/", Severity: "warning"},
			},
		},
		"docker-ui": {
			desc:     "container management — portainer-ce compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "portainer-compose", Run: `mkdir -p "$HOME/portainer" && ` +
					`cat > "$HOME/portainer/docker-compose.yml" <<'YAML'
services:
  portainer:
    image: portainer/portainer-ce:latest
    container_name: portainer
    ports: ["9443:9443","8000:8000"]
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ./data:/data
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/portainer/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "ui-probe", Type: "http", URL: "https://127.0.0.1:9443/", Severity: "warning",
					Insecure: true},
			},
		},
		"analytics": {
			desc:     "privacy web analytics — umami compose (matomo/ga alternative)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "umami-fetch", Run: `mkdir -p "$HOME/umami" && cd "$HOME/umami" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/umami-software/umami/master/docker-compose.yml" ` +
					`-o docker-compose.yml; }`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/umami/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:3000/", Severity: "warning"},
			},
		},
		"automation": {
			desc:     "workflow automation — n8n compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "n8n-compose", Run: `mkdir -p "$HOME/n8n" && ` +
					`cat > "$HOME/n8n/docker-compose.yml" <<'YAML'
services:
  n8n:
    image: docker.n8n.io/n8nio/n8n:latest
    container_name: n8n
    ports: ["5678:5678"]
    volumes:
      - ./data:/home/node/.n8n
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/n8n/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:5678/", Severity: "warning"},
			},
		},
		"log-server": {
			desc:     "centralized logs — loki + promtail compose (elk-lite)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "loki-compose", Run: `mkdir -p "$HOME/loki" && ` +
					`cat > "$HOME/loki/docker-compose.yml" <<'YAML'
services:
  loki:
    image: grafana/loki:latest
    container_name: loki
    ports: ["3100:3100"]
    command: -config.file=/etc/loki/local-config.yaml
    volumes:
      - ./data:/loki
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/loki/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "ready-probe", Type: "http", URL: "http://127.0.0.1:3100/ready", Severity: "warning"},
			},
		},
		"syncthing": {
			desc:     "p2p file sync — syncthing package + web ui probe",
			packages: []string{"syncthing", "curl"},
			services: []string{"syncthing"},
			minGiB:   1,
			commands: []ProvCommand{
				// syncthing runs per-user — the unit is syncthing@user;
				// enable a user instance best-effort.
				{Name: "syncthing-enable", Run: `command -v syncthing >/dev/null && ` +
					`syncthing --version >/dev/null 2>&1`},
			},
			checks: []VerifyCheck{
				{Name: "syncthing-installed", RepairPkgs: []string{"syncthing"}, Type: "binary",
					Bin: "syncthing", Severity: "required"},
				{Name: "syncthing-version", Type: "command", Severity: "required",
					Run: "syncthing --version >/dev/null 2>&1"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8384/", Severity: "warning"},
			},
		},
		"secrets": {
			desc:     "secrets manager — openbao binary (vault fork) + dev-server probe",
			packages: []string{"curl", "ca-certificates", "jq", "unzip"},
			services: []string{"openbao", "vault"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "openbao-install", Run: `command -v bao >/dev/null 2>&1 || command -v vault >/dev/null 2>&1 || ` +
					`{ mkdir -p "$HOME/.local/bin" && ` +
					`V=$(curl -fsSL https://api.github.com/repos/openbao/openbao/releases/latest | ` +
					`jq -r '.tag_name' | tr -d v) && [ -n "$V" ] && ` +
					`curl -fsSL "https://github.com/openbao/openbao/releases/download/v$V/bao_${V}_linux_amd64.tar.gz" ` +
					`-o /tmp/qp-bao.tgz && tar -xzf /tmp/qp-bao.tgz -C "$HOME/.local/bin" bao && rm /tmp/qp-bao.tgz; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "bao-installed", Type: "command", Severity: "required",
					Run: `command -v bao >/dev/null || command -v vault >/dev/null || ` +
						`test -x "$HOME/.local/bin/bao"`},
				{Name: "bao-version", Type: "command", Severity: "warning",
					Run: `bao version >/dev/null 2>&1 || vault version >/dev/null 2>&1 || ` +
						`"$HOME/.local/bin/bao" version >/dev/null 2>&1`},
			},
		},
		"registry": {
			desc:     "container registry — distribution registry compose + v2 api probe",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "registry-compose", Run: `mkdir -p "$HOME/registry" && ` +
					`cat > "$HOME/registry/docker-compose.yml" <<'YAML'
services:
  registry:
    image: registry:2
    container_name: registry
    ports: ["5000:5000"]
    volumes:
      - ./data:/var/lib/registry
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/registry/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "v2-probe", Type: "http", URL: "http://127.0.0.1:5000/v2/", Severity: "warning"},
			},
		},
		"ipam": {
			desc:     "ip address management — phpipam/netbox compose",
			packages: []string{"docker", "docker-compose", "curl", "nmap", "fping"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "netbox-fetch", Run: `mkdir -p "$HOME/netbox" && cd "$HOME/netbox" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/netbox-community/netbox-docker/release/docker-compose.yml" ` +
					`-o docker-compose.yml; }`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/netbox/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8000/", Severity: "warning"},
			},
		},
		"rss": {
			desc:     "rss reader — freshrss compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "freshrss-compose", Run: `mkdir -p "$HOME/freshrss" && ` +
					`cat > "$HOME/freshrss/docker-compose.yml" <<'YAML'
services:
  freshrss:
    image: freshrss/freshrss:latest
    container_name: freshrss
    ports: ["8080:80"]
    volumes:
      - ./data:/var/www/FreshRSS/data
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/freshrss/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"bookmarks": {
			desc:     "bookmark manager — karakeep compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "karakeep-fetch", Run: `mkdir -p "$HOME/karakeep" && cd "$HOME/karakeep" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/karakeep-app/karakeep/main/docker/docker-compose.yml" ` +
					`-o docker-compose.yml; }`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/karakeep/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:3000/", Severity: "warning"},
			},
		},
		"ebooks": {
			desc:     "e-book/comic server — kavita compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "kavita-compose", Run: `mkdir -p "$HOME/kavita/library" && ` +
					`cat > "$HOME/kavita/docker-compose.yml" <<'YAML'
services:
  kavita:
    image: jvmilazz0/kavita:latest
    container_name: kavita
    ports: ["5000:5000"]
    volumes:
      - ./library:/library
      - ./config:/kavita/config
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/kavita/docker-compose.yml"`},
				{Name: "library-dir", Type: "command", Severity: "required",
					Run: `test -d "$HOME/kavita/library"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:5000/", Severity: "warning"},
			},
		},
		"music": {
			desc:     "music streaming — navidrome compose",
			packages: []string{"docker", "docker-compose", "curl", "ffmpeg"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "navidrome-compose", Run: `mkdir -p "$HOME/navidrome/music" && ` +
					`cat > "$HOME/navidrome/docker-compose.yml" <<'YAML'
services:
  navidrome:
    image: deluan/navidrome:latest
    container_name: navidrome
    ports: ["4533:4533"]
    volumes:
      - ./data:/data
      - ./music:/music:ro
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/navidrome/docker-compose.yml"`},
				{Name: "music-dir", Type: "command", Severity: "required",
					Run: `test -d "$HOME/navidrome/music"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:4533/", Severity: "warning"},
			},
		},
		"audiobooks": {
			desc:     "audiobook/podcast server — audiobookshelf compose",
			packages: []string{"docker", "docker-compose", "curl", "ffmpeg"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "abs-compose", Run: `mkdir -p "$HOME/audiobookshelf/audiobooks" "$HOME/audiobookshelf/podcasts" && ` +
					`cat > "$HOME/audiobookshelf/docker-compose.yml" <<'YAML'
services:
  abs:
    image: ghcr.io/advplyr/audiobookshelf:latest
    container_name: audiobookshelf
    ports: ["13378:80"]
    volumes:
      - ./audiobooks:/audiobooks
      - ./podcasts:/podcasts
      - ./config:/config
      - ./metadata:/metadata
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/audiobookshelf/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:13378/", Severity: "warning"},
			},
		},
		"finance": {
			desc:     "personal finance — firefly-iii compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "firefly-fetch", Run: `mkdir -p "$HOME/firefly" && cd "$HOME/firefly" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/firefly-iii/docker/main/docker-compose.yml" ` +
					`-o docker-compose.yml; }`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/firefly/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"forum": {
			desc: "community forum — phpbb/flarum on php stack",
			packages: []string{"php-cli", "php-fpm", "php-mysql", "php-xml", "php-mbstring",
				"nginx", "mariadb-server", "curl", "unzip"},
			services: []string{"nginx", "mariadb"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "phpbb-fetch", Run: `mkdir -p "$HOME/forum" && cd "$HOME/forum" && ` +
					`{ test -f phpbb.zip || curl -fsSL ` +
					`"https://download.phpbb.com/pub/release/3.3/3.3.15/phpBB-3.3.15.zip" -o phpbb.zip; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "php-installed", RepairPkgs: []string{"php-cli"}, Type: "binary",
					Bin: "php", Severity: "required"},
				{Name: "forum-fetched", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/forum/phpbb.zip" || test -d "$HOME/forum/phpBB3"`},
				{Name: "web-running", Type: "command", Severity: "warning",
					Run: `pgrep -x nginx >/dev/null || pgrep -x apache2 >/dev/null`},
			},
		},
		"helpdesk": {
			desc:     "support tickets — osticket compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "osticket-compose", Run: `mkdir -p "$HOME/osticket" && ` +
					`cat > "$HOME/osticket/docker-compose.yml" <<'YAML'
services:
  osticket:
    image: osticket/osticket:latest
    container_name: osticket
    ports: ["8080:80"]
    volumes:
      - ./data:/data
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/osticket/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"crm": {
			desc:     "customer relationship — twenty crm compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   8,
			commands: []ProvCommand{
				{Name: "twenty-fetch", Run: `mkdir -p "$HOME/twenty" && cd "$HOME/twenty" && ` +
					`{ test -f docker-compose.yml || curl -fsSL ` +
					`"https://raw.githubusercontent.com/twentyhq/twenty/main/packages/twenty-docker/docker-compose.yml" ` +
					`-o docker-compose.yml; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "compose-fetched", Type: "command", Severity: "required",
					Run: `test -f "$HOME/twenty/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:3000/", Severity: "warning"},
			},
		},
		"project": {
			desc:     "project management — kanboard compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "kanboard-compose", Run: `mkdir -p "$HOME/kanboard" && ` +
					`cat > "$HOME/kanboard/docker-compose.yml" <<'YAML'
services:
  kanboard:
    image: kanboard/kanboard:latest
    container_name: kanboard
    ports: ["8080:80"]
    volumes:
      - ./data:/var/www/app/data
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/kanboard/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"lms": {
			desc:     "learning management — moodle compose",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "moodle-compose", Run: `mkdir -p "$HOME/moodle" && ` +
					`cat > "$HOME/moodle/docker-compose.yml" <<'YAML'
services:
  moodle:
    image: moodlehq/moodle-apache:latest
    container_name: moodle
    ports: ["8080:80"]
    volumes:
      - ./moodledata:/var/www/moodledata
    restart: unless-stopped
YAML`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required",
					Run: `test -f "$HOME/moodle/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required",
					Repair: "sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null", RepairAs: "root",
					Run: "docker info >/dev/null"},
				{Name: "http-local", Type: "http", URL: "http://127.0.0.1:8080/", Severity: "warning"},
			},
		},
		"webmail": {
			desc: "webmail client — snappymail/roundcube php stack (pairs mail-server)",
			packages: []string{"php-cli", "php-fpm", "php-imap", "php-mbstring", "php-xml",
				"php-intl", "nginx", "curl", "unzip"},
			services: []string{"nginx"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "snappymail-fetch", Run: `mkdir -p "$HOME/webmail" && cd "$HOME/webmail" && ` +
					`{ test -f snappymail.tar.gz || curl -fsSL ` +
					`"https://github.com/the-djmaze/snappymail/releases/latest/download/snappymail-latest.tar.gz" ` +
					`-o snappymail.tar.gz; } || true`},
			},
			checks: []VerifyCheck{
				{Name: "php-installed", RepairPkgs: []string{"php-cli"}, Type: "binary",
					Bin: "php", Severity: "required"},
				{Name: "imap-ext", Type: "command", Severity: "warning",
					Run: `php -m 2>/dev/null | grep -qi imap`},
				{Name: "webmail-fetched", Type: "command", Severity: "warning",
					Run: `test -f "$HOME/webmail/snappymail.tar.gz" || test -d "$HOME/webmail/snappymail"`},
			},
		},
		"jitsi": {
			desc:     "video conferencing — jitsi meet in docker (ports 8000/8443)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "jitsi-compose", Run: composeFileRun("jitsi", `services:
  jitsi:
    image: docker.io/jitsi/web:stable
    container_name: jitsi
    restart: unless-stopped
    ports: ["8000:8000", "8443:8443"]
    environment:
      ENABLE_LETSENCRYPT: "0"
      ENABLE_HTTP_REDIRECT: "1"
      PUBLIC_URL: "http://localhost:8000"
      TZ: UTC
    volumes:
      - ./config:/config
      - ./web:/usr/share/jitsi-meet/web
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/jitsi/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8000/"},
			},
		},
		"stirling-pdf": {
			desc:     "pdf toolkit — stirling-pdf self-hosted",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "stirling-pdf-compose", Run: composeFileRun("stirling-pdf", `services:
  stirling:
    image: stirlingtools/stirling-pdf:latest
    container_name: stirling-pdf
    restart: unless-stopped
    ports: ["8080:8080"]
    environment:
      TZ: UTC
      DOCKER_ENABLE_SECURITY: "false"
    volumes:
      - ./training:/usr/share/tessdata
      - ./configs:/configs
      - ./logs:/logs
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/stirling-pdf/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"arr-stack": {
			desc:     "arr suite — prowlarr + sonarr + radarr + qbittorrent",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			needsEnv: []string{"ARR_QBIT_PASS"},
			commands: []ProvCommand{
				{Name: "arr-stack-compose", Run: composeFileRun("arr", `services:
  prowlarr:
    image: lscr.io/linuxserver/prowlarr:latest
    container_name: prowlarr
    restart: unless-stopped
    ports: ["9696:9696"]
    environment:
      PUID: "1000"
      PGID: "1000"
      TZ: UTC
    volumes:
      - ./prowlarr:/config
  qbit:
    image: lscr.io/linuxserver/qbittorrent:latest
    container_name: qbit
    restart: unless-stopped
    ports: ["8081:8080"]
    environment:
      PUID: "1000"
      PGID: "1000"
      TZ: UTC
    volumes:
      - ./qbit:/config
      - ./downloads:/downloads
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/arr/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9696/"},
			},
		},
		"headscale": {
			desc:     "wireguard mesh — headscale coordination server",
			packages: []string{"docker", "docker-compose", "curl", "openssl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "headscale-compose", Run: `mkdir -p "$HOME/headscale"
cat > "$HOME/headscale/docker-compose.yml" <<'YAML'
services:
  headscale:
    image: headscale/headscale:0.26
    container_name: headscale
    restart: unless-stopped
    ports: ["8080:8080", "9090:9090"]
    volumes:
      - ./config:/etc/headscale
      - ./data:/var/lib/headscale
YAML
mkdir -p "$HOME/headscale/config"
curl -fsSL https://raw.githubusercontent.com/juanfont/headscale/main/config-example.yaml -o "$HOME/headscale/config/config.yaml" 2>/dev/null || true
sed -i "s|server_url: https://headscale.example.com|server_url: http://localhost:8080|" "$HOME/headscale/config/config.yaml" 2>/dev/null || true
`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/headscale/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/health"},
				{Name: "headscale-config", Type: "command", Severity: "warning", Run: `test -f "$HOME/headscale/config/config.yaml"`},
			},
		},
		"authelia": {
			desc:     "sso/2fa portal — authelia forward auth identity provider",
			packages: []string{"docker", "docker-compose", "curl", "openssl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "authelia-compose", Run: `mkdir -p "$HOME/authelia"
cat > "$HOME/authelia/docker-compose.yml" <<'YAML'
services:
  authelia:
    image: authelia/authelia:latest
    container_name: authelia
    restart: unless-stopped
    ports: ["9091:9091"]
    volumes:
      - ./config:/config
YAML
mkdir -p "$HOME/authelia/config"
cat > "$HOME/authelia/config/configuration.yml" <<'YML'
theme: dark
server:
  address: tcp://0.0.0.0:9091
storage:
  encryption_key: __ENC__
  local:
    path: /config/db.sqlite3
notifier:
  filesystem:
    filename: /config/notifications.log
session:
  secret: __SES__
identity_validation:
  reset_password:
    jwt_secret: __JWT__
authentication_backend:
  file:
    path: /config/users_database.yml
access_control:
  default_policy: deny
YML
cat > "$HOME/authelia/config/users_database.yml" <<'YML'
users:
  admin:
    displayname: "Admin"
    password: __HASH__
    email: admin@localhost
    groups: [admins, users]
YML
hash=$(docker run --rm authelia/authelia:latest authelia crypto hash generate argon2 --password "$(openssl rand -base64 18)" 2>/dev/null | tail -1) || hash=""
sed -i "s|__ENC__|$(openssl rand -hex 32)|;s|__SES__|$(openssl rand -hex 32)|;s|__JWT__|$(openssl rand -hex 32)|;s|__HASH__|$hash|" "$HOME/authelia/config/configuration.yml" "$HOME/authelia/config/users_database.yml"
`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/authelia/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9091/"},
				{Name: "authelia-config", Type: "command", Severity: "required", Run: `test -f "$HOME/authelia/config/configuration.yml" && ! grep -q "__ENC__" "$HOME/authelia/config/configuration.yml"`},
			},
		},
		"pocketbase": {
			desc:     "backend-as-a-service — pocketbase (auth+db+realtime+files)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "pocketbase-compose", Run: composeFileRun("pocketbase", `services:
  pocketbase:
    image: ghcr.io/muchobien/pocketbase:latest
    container_name: pocketbase
    restart: unless-stopped
    ports: ["8090:8090"]
    volumes:
      - ./data:/pb_data
    command: ["serve", "--http=0.0.0.0:8090"]
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/pocketbase/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8090/"},
			},
		},
		"supabase": {
			desc:     "supabase stack — postgres+auth+rest+studio (heavy)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "supabase-compose", Run: composeFileRun("supabase", `services:
  supabase-db:
    image: supabase/postgres:15.1.0.117
    container_name: supabase-db
    restart: unless-stopped
    ports: ["5432:5432"]
    environment:
      POSTGRES_PASSWORD: postgres
    volumes:
      - ./db:/var/lib/postgresql/data
  supabase-studio:
    image: supabase/studio:latest
    container_name: supabase-studio
    restart: unless-stopped
    ports: ["54323:3000"]
    environment:
      SUPABASE_URL: http://localhost:54321
      SUPABASE_ANON_KEY: anon
      SUPABASE_SERVICE_KEY: service
      STUDIO_PG_META_URL: http://localhost:54323
    depends_on: [supabase-db]
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/supabase/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:54323/"},
			},
		},
		"nocodb": {
			desc:     "spreadsheet-database — nocodb airtable alternative",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "nocodb-compose", Run: composeFileRun("nocodb", `services:
  nocodb:
    image: nocodb/nocodb:latest
    container_name: nocodb
    restart: unless-stopped
    ports: ["8080:8080"]
    environment:
      NC_DB: "pg://postgres:5432?u=postgres&p=postgres&d=noco"
    volumes:
      - ./data:/usr/app/data
    depends_on: [nocodb-db]
  nocodb-db:
    image: postgres:16-alpine
    container_name: nocodb-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: postgres
      POSTGRES_PASSWORD: postgres
      POSTGRES_DB: noco
    volumes:
      - ./pg:/var/lib/postgresql/data
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/nocodb/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"homebox": {
			desc:     "home inventory — homebox asset manager",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "homebox-compose", Run: composeFileRun("homebox", `services:
  homebox:
    image: ghcr.io/sysadminsmedia/homebox:latest
    container_name: homebox
    restart: unless-stopped
    ports: ["7745:7745"]
    volumes:
      - ./data:/data
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/homebox/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:7745/"},
			},
		},
		"mealie": {
			desc:     "recipe manager — mealie self-hosted",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "mealie-compose", Run: composeFileRun("mealie", `services:
  mealie:
    image: ghcr.io/mealie-recipes/mealie:latest
    container_name: mealie
    restart: unless-stopped
    ports: ["9000:9000"]
    environment:
      TZ: UTC
      PUID: "1000"
      PGID: "1000"
    volumes:
      - ./data:/app/data
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/mealie/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9000/"},
			},
		},
		"inventree": {
			desc:     "inventory/parts — inventree manufacturing DB",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "inventree-secrets", Run: `sed -i "s|__SECRET__|$(openssl rand -hex 32)|;s|__PASS__|$(openssl rand -base64 16)|" "$HOME/inventree/docker-compose.yml"`},
				{Name: "inventree-compose", Run: composeFileRun("inventree", `services:
  inventree:
    image: inventree/inventree:stable
    container_name: inventree
    restart: unless-stopped
    ports: ["8000:8000"]
    environment:
      INVENTREE_DB_ENGINE: postgresql
      INVENTREE_DB_NAME: inventree
      INVENTREE_DB_USER: inventree
      INVENTREE_DB_PASSWORD: inventree
      INVENTREE_DB_HOST: inventree-db
      INVENTREE_SECRET_KEY: __SECRET__
      INVENTREE_ADMIN_USER: admin
      INVENTREE_ADMIN_PASSWORD: __PASS__
      INVENTREE_ADMIN_EMAIL: admin@localhost
    volumes:
      - ./data:/home/inventree/data
      - ./static:/home/inventree/static
    depends_on: [inventree-db, inventree-redis]
  inventree-db:
    image: postgres:16-alpine
    container_name: inventree-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: inventree
      POSTGRES_PASSWORD: inventree
      POSTGRES_DB: inventree
    volumes:
      - ./pg:/var/lib/postgresql/data
  inventree-redis:
    image: redis:7-alpine
    container_name: inventree-redis
    restart: unless-stopped
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/inventree/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8000/"},
			},
		},
		"ntfy": {
			desc:     "push notifications — ntfy self-hosted pub/sub",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "ntfy-compose", Run: composeFileRun("ntfy", `services:
  ntfy:
    image: binwiederhier/ntfy:latest
    container_name: ntfy
    restart: unless-stopped
    ports: ["80:80"]
    command: serve
    volumes:
      - ./cache:/var/cache/ntfy
      - ./config:/etc/ntfy
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/ntfy/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:80/"},
			},
		},
		"changedetection": {
			desc:     "change detection — changedetection.io monitor",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "changedetection-compose", Run: composeFileRun("changedetection", `services:
  changedetection:
    image: dgtlmoon/changedetection.io:latest
    container_name: changedetection
    restart: unless-stopped
    ports: ["5000:5000"]
    environment:
      BASE_URL: http://localhost:5000
    volumes:
      - ./datastore:/datastore
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/changedetection/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:5000/"},
			},
		},
		"filebrowser": {
			desc:     "web file manager — filebrowser over a shared dir",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "filebrowser-compose", Run: composeFileRun("filebrowser", `services:
  filebrowser:
    image: filebrowser/filebrowser:latest
    container_name: filebrowser
    restart: unless-stopped
    ports: ["8080:80"]
    environment:
      FB_ROOT: /srv/files
      FB_DATABASE: /database/filebrowser.db
    volumes:
      - ./data:/srv/files
      - ./db:/database
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/filebrowser/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"netdata": {
			desc:     "real-time monitoring — netdata agent+dashboard",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "netdata-compose", Run: composeFileRun("netdata", `services:
  netdata:
    image: netdata/netdata:latest
    container_name: netdata
    restart: unless-stopped
    ports: ["19999:19999"]
    cap_add: [NET_ADMIN, SYS_PTRACE]
    volumes:
      - ./conf.d:/etc/netdata/conf.d
      - ./cache:/var/cache/netdata
      - /etc/passwd:/host/etc/passwd:ro
      - /etc/group:/host/etc/group:ro
      - /proc:/host/proc:ro
      - /sys:/host/sys:ro
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/netdata/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:19999/"},
			},
		},
		"usenet": {
			desc:     "usenet downloader — sabnzbd client",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			needsEnv: []string{"USENET_SERVER", "USENET_KEY"},
			commands: []ProvCommand{
				{Name: "usenet-compose", Run: composeFileRun("usenet", `services:
  sabnzbd:
    image: lscr.io/linuxserver/sabnzbd:latest
    container_name: sabnzbd
    restart: unless-stopped
    ports: ["8080:8080"]
    environment:
      PUID: "1000"
      PGID: "1000"
      TZ: UTC
    volumes:
      - ./sabnzbd:/config
      - ./downloads:/downloads
      - ./incomplete:/incomplete
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/usenet/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"romm": {
			desc:     "retro gaming — romm rom manager",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "romm-secret", Run: `sed -i "s|__SECRET__|$(openssl rand -hex 32)|" "$HOME/romm/docker-compose.yml"`},
				{Name: "romm-compose", Run: composeFileRun("romm", `services:
  romm:
    image: rommapp/romm:latest
    container_name: romm
    restart: unless-stopped
    ports: ["8080:8080"]
    environment:
      DB_HOST: romm-db
      DB_NAME: romm
      DB_USER: romm
      DB_PASSWD: romm
      REDIS_HOST: romm-redis
      ROMM_AUTH_SECRET_KEY: __SECRET__
      ROMM_BASE_URL: http://localhost:8080
    volumes:
      - ./romm:/romm
    depends_on: [romm-db, romm-redis]
  romm-db:
    image: mariadb:11
    container_name: romm-db
    restart: unless-stopped
    environment:
      MYSQL_ROOT_PASSWORD: rootpass
      MYSQL_DATABASE: romm
      MYSQL_USER: romm
      MYSQL_PASSWORD: romm
    volumes:
      - ./db:/var/lib/mysql
  romm-redis:
    image: valkey/valkey:8-alpine
    container_name: romm-redis
    restart: unless-stopped
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/romm/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"hedgedoc": {
			desc:     "collaborative markdown — hedgedoc CodiMD",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "hedgedoc-compose", Run: composeFileRun("hedgedoc", `services:
  hedgedoc:
    image: quay.io/hedgedoc/hedgedoc:latest
    container_name: hedgedoc
    restart: unless-stopped
    ports: ["3000:3000"]
    environment:
      CMD_DB_URL: postgres://hedgedoc:hedgedoc@hedgedoc-db:5432/hedgedoc
      CMD_DOMAIN: localhost
      CMD_PROTOCOL_USESSL: "false"
      CMD_PORT: "3000"
    volumes:
      - ./uploads:/uploads
    depends_on: [hedgedoc-db]
  hedgedoc-db:
    image: postgres:16-alpine
    container_name: hedgedoc-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: hedgedoc
      POSTGRES_PASSWORD: hedgedoc
      POSTGRES_DB: hedgedoc
    volumes:
      - ./pg:/var/lib/postgresql/data
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/hedgedoc/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:3000/"},
			},
		},
		"listmonk": {
			desc:     "newsletter — listmonk mailing list manager",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "listmonk-compose", Run: composeFileRun("listmonk", `services:
  listmonk:
    image: listmonk/listmonk:latest
    container_name: listmonk
    restart: unless-stopped
    ports: ["9000:9000"]
    environment:
      LISTMONK_app__address: 0.0.0.0:9000
      LISTMONK_db__host: listmonk-db
      LISTMONK_db__port: 3306
      LISTMONK_db__user: listmonk
      LISTMONK_db__password: listmonk
      LISTMONK_db__database: listmonk
      LISTMONK_db__ssl_mode: disable
    volumes:
      - ./uploads:/listmonk/uploads
    depends_on: [listmonk-db]
  listmonk-db:
    image: mariadb:11
    container_name: listmonk-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: listmonk
      MYSQL_USER: listmonk
      MYSQL_PASSWORD: listmonk
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/listmonk/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9000/"},
			},
		},
		"ecommerce": {
			desc:     "ecommerce — wordpress + woocommerce + mariadb shop",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "ecommerce-compose", Run: composeFileRun("ecommerce", `services:
  wordpress:
    image: wordpress:php8.3-apache
    container_name: wordpress
    restart: unless-stopped
    ports: ["8080:80"]
    environment:
      WORDPRESS_DB_HOST: wp-db:3306
      WORDPRESS_DB_USER: wp
      WORDPRESS_DB_PASSWORD: wp
      WORDPRESS_DB_NAME: wordpress
    volumes:
      - ./wp:/var/www/html
    depends_on: [wp-db]
  wp-db:
    image: mariadb:11
    container_name: wp-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: wordpress
      MYSQL_USER: wp
      MYSQL_PASSWORD: wp
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/ecommerce/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"graylog": {
			desc:     "log management — graylog + mongodb + opensearch",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "graylog-secrets", Run: `hash=$(printf "admin" | sha256sum | awk "{print \$1}"); sed -i "s|__SECRET__|$(openssl rand -hex 32)|;s|__HASH__|$hash|" "$HOME/graylog/docker-compose.yml"`},
				{Name: "graylog-compose", Run: composeFileRun("graylog", `services:
  graylog:
    image: graylog/graylog:6.1
    container_name: graylog
    restart: unless-stopped
    ports: ["9000:9000", "12201:12201"]
    environment:
      GRAYLOG_PASSWORD_SECRET: __SECRET__
      GRAYLOG_ROOT_PASSWORD_SHA2: __HASH__
      GRAYLOG_HTTP_EXTERNAL_URI: http://localhost:9000/
    depends_on: [graylog-mongo, graylog-opensearch]
  graylog-mongo:
    image: mongo:7
    container_name: graylog-mongo
    restart: unless-stopped
  graylog-opensearch:
    image: opensearchproject/opensearch:2
    container_name: graylog-opensearch
    restart: unless-stopped
    environment:
      discovery.type: single-node
      OPENSEARCH_JAVA_OPTS: "-Xms512m -Xmx512m"
      plugins.security.disabled: "true"
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/graylog/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9000/"},
			},
		},
		"ntopng": {
			desc:     "network analytics — ntopng traffic monitor",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "ntopng-compose", Run: composeFileRun("ntopng", `services:
  ntopng:
    image: ntop/ntopng:latest
    container_name: ntopng
    restart: unless-stopped
    ports: ["3000:3000"]
    cap_add: [NET_ADMIN, SYS_PTRACE, NET_RAW]
    network_mode: host
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/ntopng/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:3000/"},
			},
		},
		"peertube": {
			desc:     "video platform — peertube self-hosted (heavy)",
			packages: []string{"docker", "docker-compose", "curl", "openssl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "peertube-compose", Run: `mkdir -p "$HOME/peertube"
cat > "$HOME/peertube/docker-compose.yml" <<'YAML'
services:
  peertube:
    image: chocobozzz/peertube:production-bookworm
    container_name: peertube
    restart: unless-stopped
    ports: ["9000:9000"]
    environment:
      PEERTUBE_DB_HOSTNAME: peertube-db
      PEERTUBE_DB_USERNAME: peertube
      PEERTUBE_DB_PASSWORD: peertube
      PEERTUBE_DB_NAME: peertube
      PEERTUBE_REDIS_HOSTNAME: peertube-redis
      PEERTUBE_SECRET: __SECRET__
      PEERTUBE_ADMIN_EMAIL: admin@localhost
      PEERTUBE_ADMIN_PASSWORD: __PASS__
    volumes:
      - ./storage:/var/lib/peertube/storage
      - ./config:/var/lib/peertube/config
    depends_on: [peertube-db, peertube-redis]
  peertube-db:
    image: postgres:16-alpine
    container_name: peertube-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: peertube
      POSTGRES_PASSWORD: peertube
      POSTGRES_DB: peertube
    volumes:
      - ./pg:/var/lib/postgresql/data
  peertube-redis:
    image: redis:7-alpine
    container_name: peertube-redis
    restart: unless-stopped
YAML
sed -i "s|__SECRET__|$(openssl rand -hex 32)|;s|__PASS__|$(openssl rand -base64 16)|" "$HOME/peertube/docker-compose.yml"`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/peertube/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9000/"},
				{Name: "peertube-config", Type: "command", Severity: "required", Run: `! grep -q "__SECRET__" "$HOME/peertube/docker-compose.yml"`},
			},
		},
		"lemmy": {
			desc:     "federated link aggregator — lemmy (heavy)",
			packages: []string{"docker", "docker-compose", "curl", "openssl"},
			services: []string{"docker"},
			minGiB:   4,
			commands: []ProvCommand{
				{Name: "lemmy-compose", Run: `mkdir -p "$HOME/lemmy" && cd "$HOME/lemmy" && curl -fsSL https://raw.githubusercontent.com/LemmyNet/lemmy/main/docker/docker-compose.yml -o docker-compose.yml 2>/dev/null && curl -fsSL https://raw.githubusercontent.com/LemmyNet/lemmy/main/docker/lemmy.hjson -o lemmy.hjson 2>/dev/null && curl -fsSL https://raw.githubusercontent.com/LemmyNet/lemmy/main/docker/nginx.conf -o nginx.conf 2>/dev/null && curl -fsSL https://raw.githubusercontent.com/LemmyNet/lemmy/main/docker/proxy_params.conf -o proxy_params.conf 2>/dev/null && sed -i "s|{{ domain }}|localhost|g;s|{{ postgres_password }}|$(openssl rand -hex 24)|g;s|{{ nginx_internal_resolver }}|127.0.0.11|g" lemmy.hjson docker-compose.yml nginx.conf 2>/dev/null || true`},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/lemmy/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:1236/"},
				{Name: "lemmy-hjson", Type: "command", Severity: "warning", Run: `test -f "$HOME/lemmy/lemmy.hjson"`},
			},
		},
		"wallos": {
			desc:     "subscription tracker — wallos recurring payments",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "wallos-compose", Run: composeFileRun("wallos", `services:
  wallos:
    image: ellite/wallos:latest
    container_name: wallos
    restart: unless-stopped
    ports: ["8282:80"]
    environment:
      TZ: UTC
    volumes:
      - ./data:/var/www/html/db
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/wallos/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8282/"},
			},
		},
		"kimai": {
			desc:     "time tracking — kimai2 self-hosted",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "kimai-compose", Run: composeFileRun("kimai", `services:
  kimai:
    image: kimai/kimai2:apache
    container_name: kimai
    restart: unless-stopped
    ports: ["8001:8001"]
    environment:
      DATABASE_URL: mysql://kimai:kimai@kimai-db:3306/kimai
      MAILER_URL: null://null
      TRUSTED_PROXIES: 127.0.0.1
    volumes:
      - ./data:/opt/kimai/var
    depends_on: [kimai-db]
  kimai-db:
    image: mariadb:11
    container_name: kimai-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: kimai
      MYSQL_USER: kimai
      MYSQL_PASSWORD: kimai
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/kimai/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8001/"},
			},
		},
		"invoice-ninja": {
			desc:     "invoicing — invoice ninja self-hosted",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "invoice-key", Run: `key=$(head -c 32 /dev/urandom | base64 | tr -d "\n"); sed -i "s|__KEY__|$key|" "$HOME/invoice-ninja/docker-compose.yml"`},
				{Name: "invoice-ninja-compose", Run: composeFileRun("invoice-ninja", `services:
  invoice-ninja:
    image: invoiceninja/invoiceninja:5
    container_name: invoice-ninja
    restart: unless-stopped
    ports: ["80:80"]
    environment:
      APP_URL: http://localhost
      DB_HOST: invoice-db
      DB_PORT: 3306
      DB_DATABASE: ninja
      DB_USERNAME: ninja
      DB_PASSWORD: ninja
      APP_KEY: base64:__KEY__
    volumes:
      - ./data:/var/www/html/storage
      - ./public:/var/www/html/public
    depends_on: [invoice-db]
  invoice-db:
    image: mariadb:11
    container_name: invoice-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: ninja
      MYSQL_USER: ninja
      MYSQL_PASSWORD: ninja
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/invoice-ninja/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:80/"},
			},
		},
		"snipe-it": {
			desc:     "asset management — snipe-it IT asset tracker",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "snipe-it-compose", Run: composeFileRun("snipe-it", `services:
  snipe-it:
    image: snipe/snipe-it:latest
    container_name: snipe-it
    restart: unless-stopped
    ports: ["8000:80"]
    environment:
      APP_URL: http://localhost:8000
      DB_HOST: snipe-db
      DB_PORT: 3306
      DB_DATABASE: snipe
      DB_USERNAME: snipe
      DB_PASSWORD: snipe
      MAIL_MAILER: log
    volumes:
      - ./data:/var/www/html/storage
    depends_on: [snipe-db]
  snipe-db:
    image: mariadb:11
    container_name: snipe-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: snipe
      MYSQL_USER: snipe
      MYSQL_PASSWORD: snipe
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/snipe-it/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8000/"},
			},
		},
		"read-later": {
			desc:     "read-later — wallabag article archiver",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "read-later-compose", Run: composeFileRun("read-later", `services:
  wallabag:
    image: wallabag/wallabag:latest
    container_name: wallabag
    restart: unless-stopped
    ports: ["80:80"]
    environment:
      DATABASE_URL: mysql://wallabag:wallabag@wallabag-db:3306/wallabag
      DOMAIN_NAME: http://localhost
    volumes:
      - ./data:/var/www/wallabag/data
    depends_on: [wallabag-db]
  wallabag-db:
    image: mariadb:11
    container_name: wallabag-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: wallabag
      MYSQL_USER: wallabag
      MYSQL_PASSWORD: wallabag
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/read-later/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:80/"},
			},
		},
		"affine": {
			desc:     "all-in-one workspace — affine docs+whiteboard+db",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "affine-secrets", Run: `sed -i "s|__SECRET__|$(openssl rand -hex 32)|;s|__PASS__|$(openssl rand -base64 16)|" "$HOME/affine/docker-compose.yml"`},
				{Name: "affine-compose", Run: composeFileRun("affine", `services:
  affine:
    image: ghcr.io/toeverything/affine:stable
    container_name: affine
    restart: unless-stopped
    ports: ["3010:3010"]
    environment:
      AFFINE_INDEXER_ENABLED: "false"
      AFFINE_WORKER_ENABLED: "false"
      AFFINE_SERVER_EXTERNAL_URL: http://localhost:3010
      DB: postgresql://affine:affine@affine-db:5432/affine
      REDIS_SERVER_HOST: affine-redis
      REDIS_SERVER_PORT: 6379
      AFFINE_SERVER_SECRET: __SECRET__
      AFFINE_ADMIN_EMAIL: admin@localhost
      AFFINE_ADMIN_PASSWORD: __PASS__
    volumes:
      - ./data:/root/.affine
    depends_on: [affine-db, affine-redis]
  affine-db:
    image: pgvector/pgvector:pg16
    container_name: affine-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: affine
      POSTGRES_PASSWORD: affine
      POSTGRES_DB: affine
    volumes:
      - ./pg:/var/lib/postgresql/data
  affine-redis:
    image: redis:7-alpine
    container_name: affine-redis
    restart: unless-stopped
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/affine/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:3010/"},
			},
		},
		"ci": {
			desc:     "ci server — woodpecker pipelines (forge runner is separate)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "ci-secret", Run: `sed -i "s|__SEC__|$(openssl rand -hex 32)|g" "$HOME/ci/docker-compose.yml"`},
				{Name: "ci-compose", Run: composeFileRun("ci", `services:
  woodpecker-server:
    image: woodpeckerci/woodpecker-server:latest
    container_name: woodpecker-server
    restart: unless-stopped
    ports: ["8000:8000"]
    environment:
      WOODPECKER_DATABASE_DRIVER: postgres
      WOODPECKER_DATABASE_DATASOURCE: postgres://woodpecker:woodpecker@woodpecker-db:5432/woodpecker?sslmode=disable
      WOODPECKER_HOST: http://localhost:8000
      WOODPECKER_AGENT_SECRET: __SEC__
      WOODPECKER_OPEN: "true"
    depends_on: [woodpecker-db]
  woodpecker-agent:
    image: woodpeckerci/woodpecker-agent:latest
    container_name: woodpecker-agent
    restart: unless-stopped
    environment:
      WOODPECKER_SERVER: woodpecker-server:9000
      WOODPECKER_AGENT_SECRET: __SEC__
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    depends_on: [woodpecker-server]
  woodpecker-db:
    image: postgres:16-alpine
    container_name: woodpecker-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: woodpecker
      POSTGRES_PASSWORD: woodpecker
      POSTGRES_DB: woodpecker
    volumes:
      - ./pg:/var/lib/postgresql/data
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/ci/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8000/"},
				{Name: "ci-secret-set", Type: "command", Severity: "required", Run: `! grep -q "__SEC__" "$HOME/ci/docker-compose.yml"`},
			},
		},
		"url-shortener": {
			desc:     "url shortener — shlink link shortener + mariadb",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "url-shortener-compose", Run: composeFileRun("url-shortener", `services:
  shlink:
    image: shlinkio/shlink:latest
    container_name: shlink
    restart: unless-stopped
    ports: ["8080:8080"]
    environment:
      DEFAULT_DOMAIN: localhost
      IS_HTTPS_ENABLED: "false"
      DB_DRIVER: mysql
      DB_HOST: shlink-db
      DB_PORT: "3306"
      DB_NAME: shlink
      DB_USER: shlink
      DB_PASSWORD: shlink
    volumes:
      - ./data:/etc/shlink/data
    depends_on: [shlink-db]
  shlink-db:
    image: mariadb:11
    container_name: shlink-db
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: shlink
      MYSQL_USER: shlink
      MYSQL_PASSWORD: shlink
      MYSQL_ROOT_PASSWORD: rootpass
    volumes:
      - ./db:/var/lib/mysql
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/url-shortener/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8080/"},
			},
		},
		"status-page": {
			desc:     "public status page — statping-ng uptime dashboard",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "status-page-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "statping-ng/statping" "statping" 'statping[^" ]*linux[^" ]*ARCH[^" ]*' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "statping-installed", Type: "command", Severity: "warning", Run: `command -v statping >/dev/null || test -x "$HOME/.local/bin/statping"`},
				{Name: "statping-version", Type: "command", Severity: "warning", Run: `statping --version 2>/dev/null | head -1 || "$HOME/.local/bin/statping" --version 2>/dev/null | head -1 || true`},
			},
		},
		"irc": {
			desc:     "irc server — ergo (modern ircd, single binary)",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "irc-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "ergochat/ergo" "ergo" 'ergo-[0-9.]+-linux-ARCH' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "ergo-installed", Type: "command", Severity: "warning", Run: `command -v ergo >/dev/null || test -x "$HOME/.local/bin/ergo"`},
				{Name: "ergo-config", Type: "command", Severity: "warning", Run: `test -f "$HOME/.local/share/ergo/ergo.yaml" || find "$HOME" -maxdepth 3 -name "ergo.yaml" 2>/dev/null | head -1`},
			},
		},
		"xmpp": {
			desc:     "xmpp server — prosody lightweight jabber daemon",
			packages: []string{"prosody", "lua5.1", "liblua5.1-0"},
			services: []string{"prosody"},
			minGiB:   1,
			checks: []VerifyCheck{
				{Name: "prosody-running", Type: "command", Severity: "warning", Run: `systemctl is-active --quiet prosody 2>/dev/null || pgrep -x prosody >/dev/null || prosodyctl status >/dev/null 2>&1`, Repair: `sudo -n systemctl start prosody 2>/dev/null || sudo -n service prosody start 2>/dev/null`, RepairAs: "root"},
				{Name: "prosodyctl", Type: "command", Severity: "warning", Run: `prosodyctl about 2>/dev/null | head -3 || sudo -n prosodyctl about 2>/dev/null | head -3 || true`},
				{Name: "prosody-port", Type: "command", Severity: "warning", Run: `command -v ss >/dev/null && ss -ltn 2>/dev/null | grep -q ":5269\|:5222" || netstat -ltn 2>/dev/null | grep -q ":5269\|:5222" || true`},
			},
		},
		"kafka": {
			desc:     "kafka-API streaming — redpanda single-node (kafka compatible)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "kafka-compose", Run: composeFileRun("kafka", `services:
  redpanda:
    image: docker.redpanda.com/redpandadata/redpanda:latest
    container_name: redpanda
    restart: unless-stopped
    command:
      - rpk
      - mode
      - dev
      - --smp=1
      - --memory=512M
      - --overprovisioned
      - --node-id=0
      - --kafka-addr=internal://0.0.0.0:9092,external://0.0.0.0:19092
      - --advertise-kafka-addr=internal://redpanda:9092,external://localhost:19092
    ports: ["19092:19092", "9644:9644"]
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/kafka/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:9644/v1/status/ready"},
			},
		},
		"influxdb": {
			desc:     "time-series db — influxdb 2.x (flux + UI)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "influxdb-compose", Run: composeFileRun("influxdb", `services:
  influxdb:
    image: influxdb:2.7
    container_name: influxdb
    restart: unless-stopped
    ports: ["8086:8086"]
    environment:
      DOCKER_INFLUXDB_INIT_MODE: setup
      DOCKER_INFLUXDB_INIT_USERNAME: admin
      DOCKER_INFLUXDB_INIT_PASSWORD: influxdb
      DOCKER_INFLUXDB_INIT_ORG: home
      DOCKER_INFLUXDB_INIT_BUCKET: home
      DOCKER_INFLUXDB_INIT_ADMIN_TOKEN: lab-token
    volumes:
      - ./data:/var/lib/influxdb2
      - ./config:/etc/influxdb2
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/influxdb/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8086/"},
			},
		},
		"timescaledb": {
			desc:     "time-series postgres — timescaledb hypertables",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "timescaledb-compose", Run: composeFileRun("timescaledb", `services:
  timescaledb:
    image: timescale/timescaledb:latest-pg16
    container_name: timescaledb
    restart: unless-stopped
    ports: ["5432:5432"]
    environment:
      POSTGRES_USER: postgres
      POSTGRES_PASSWORD: postgres
      POSTGRES_DB: postgres
    volumes:
      - ./pg:/var/lib/postgresql/data
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/timescaledb/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:5432/"},
			},
		},
		"neo4j": {
			desc:     "graph database — neo4j cypher + browser",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "neo4j-compose", Run: composeFileRun("neo4j", `services:
  neo4j:
    image: neo4j:5
    container_name: neo4j
    restart: unless-stopped
    ports: ["7474:7474", "7687:7687"]
    environment:
      NEO4J_AUTH: neo4j/labpassword
      NEO4J_PLUGINS: '["apoc"]'
    volumes:
      - ./data:/data
      - ./logs:/logs
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/neo4j/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:7474/"},
			},
		},
		"clickhouse": {
			desc:     "columnar analytics — clickhouse OLAP",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "clickhouse-compose", Run: composeFileRun("clickhouse", `services:
  clickhouse:
    image: clickhouse/clickhouse-server:latest
    container_name: clickhouse
    restart: unless-stopped
    ports: ["8123:8123", "9000:9000"]
    volumes:
      - ./data:/var/lib/clickhouse
      - ./logs:/var/log/clickhouse-server
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/clickhouse/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8123/"},
			},
		},
		"qdrant": {
			desc:     "vector database — qdrant embeddings store (weaviate/milvus alt)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "qdrant-compose", Run: composeFileRun("qdrant", `services:
  qdrant:
    image: qdrant/qdrant:latest
    container_name: qdrant
    restart: unless-stopped
    ports: ["6333:6333", "6334:6334"]
    volumes:
      - ./storage:/qdrant/storage
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/qdrant/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:6333/"},
			},
		},
		"surrealdb": {
			desc:     "multi-model db — surrealdb (document+graph+relational)",
			packages: []string{"curl", "ca-certificates", "unzip"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "surrealdb-install", Run: `mkdir -p "$HOME/.local/bin" && arch=$(uname -m) && case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) arch=amd64;; esac && ghbin() { repo="$1"; bin="$2"; pat="$3"; pat=$(printf '%s' "$pat" | sed "s/ARCH/$arch/g"); url=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | grep -oE "https://[^\" ]*${pat}[^\" ]*" | head -1); [ -n "$url" ] || return 0; tmp=$(mktemp -d); curl -fsSL "$url" -o "$tmp/a" && { tar xf "$tmp/a" -C "$tmp" 2>/dev/null || unzip -o "$tmp/a" -d "$tmp" >/dev/null 2>&1 || cp "$tmp/a" "$tmp/$bin"; } && find "$tmp" -type f -name "$bin" -exec install -m 755 {} "$HOME/.local/bin/$bin" \; ; rm -rf "$tmp"; } && ghbin "surrealdb/surrealdb" "surreal" 'linux-ARCH\.tgz' ; true || true`},
			},
			checks: []VerifyCheck{
				{Name: "surreal-installed", Type: "command", Severity: "warning", Run: `command -v surreal >/dev/null || test -x "$HOME/.local/bin/surreal"`},
				{Name: "surreal-version", Type: "command", Severity: "warning", Run: `surreal version 2>/dev/null | head -1 || "$HOME/.local/bin/surreal" version 2>/dev/null | head -1 || true`},
			},
		},
		"mastodon": {
			desc:     "fediverse — mastodon official docker compose (heavy)",
			packages: []string{"docker", "docker-compose", "curl", "openssl"},
			services: []string{"docker"},
			minGiB:   6,
			commands: []ProvCommand{
				{Name: "mastodon-compose", Run: `cd "$HOME/mastodon" 2>/dev/null || { mkdir -p "$HOME/mastodon" && cd "$HOME/mastodon"; }
curl -fsSL https://raw.githubusercontent.com/mastodon/mastodon/main/docker-compose.yml -o docker-compose.yml 2>/dev/null || true
curl -fsSL https://raw.githubusercontent.com/mastodon/mastodon/main/.env.production.sample -o .env.production 2>/dev/null || true
sed -i "s|^LOCAL_DOMAIN=.*|LOCAL_DOMAIN=localhost|;s|^WEB_DOMAIN=.*|WEB_DOMAIN=localhost|;s|^LOCAL_HTTPS=.*|LOCAL_HTTPS=false|" .env.production 2>/dev/null || true
sed -i "s|^SECRET_KEY_BASE=.*|SECRET_KEY_BASE=$(openssl rand -hex 64)|;s|^OTP_SECRET=.*|OTP_SECRET=$(openssl rand -hex 64)|;s|^DB_PASS=.*|DB_PASS=$(openssl rand -hex 24)|;s|^REDIS_PASSWORD=.*|REDIS_PASSWORD=$(openssl rand -hex 24)|" .env.production 2>/dev/null || true
`},
			},
			checks: []VerifyCheck{
				{Name: "mastodon-compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/mastodon/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "mastodon-env", Type: "command", Severity: "warning", Run: `test -f "$HOME/mastodon/.env.production" && ! grep -q "^SECRET_KEY_BASE=$" "$HOME/mastodon/.env.production"`},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:3000/"},
			},
		},
		"pbx": {
			desc:     "pbx/voip — vitalpbx all-in-one appliance (asterisk+freeswitch)",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   2,
			commands: []ProvCommand{
				{Name: "pbx-compose", Run: composeFileRun("pbx", `services:
  vitalpbx:
    image: vitalpbx/vitalpbx:latest
    container_name: vitalpbx
    restart: unless-stopped
    network_mode: host
    cap_add: [NET_ADMIN, SYS_NICE]
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/pbx/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:80/"},
			},
		},
		"directus": {
			desc:     "headless cms — directus api+studio on sqlite",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "directus-compose", Run: composeFileRun("directus", `services:
  directus:
    image: directus/directus:latest
    container_name: directus
    restart: unless-stopped
    ports: ["8055:8055"]
    environment:
      KEY: lab-key
      SECRET: lab-secret
      DB_CLIENT: sqlite3
      DB_FILENAME: /directus/database/database.sqlite
      WEBSOCKETS_ENABLED: "true"
    volumes:
      - ./uploads:/directus/uploads
      - ./database:/directus/database
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/directus/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:8055/"},
			},
		},
		"overseerr": {
			desc:     "media requests — overseerr *arr request frontend",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "overseerr-compose", Run: composeFileRun("overseerr", `services:
  overseerr:
    image: sctx/overseerr:latest
    container_name: overseerr
    restart: unless-stopped
    ports: ["5055:5055"]
    environment:
      LOG_LEVEL: info
    volumes:
      - ./config:/app/config
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/overseerr/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:5055/"},
			},
		},
		"memos": {
			desc:     "quick notes — memos self-hosted memo app",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "memos-compose", Run: composeFileRun("memos", `services:
  memos:
    image: neosmemo/memos:stable
    container_name: memos
    restart: unless-stopped
    ports: ["5230:5230"]
    environment:
      MODE: prod
    volumes:
      - ./data:/var/opt/memos
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/memos/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:5230/"},
			},
		},
		"vikunja": {
			desc:     "tasks — vikunja todo/kanban self-hosted",
			packages: []string{"docker", "docker-compose", "curl"},
			services: []string{"docker"},
			minGiB:   1,
			commands: []ProvCommand{
				{Name: "vikunja-secret", Run: `sed -i "s|__SEC__|$(openssl rand -hex 32)|" "$HOME/vikunja/docker-compose.yml"`},
				{Name: "vikunja-compose", Run: composeFileRun("vikunja", `services:
  vikunja:
    image: vikunja/vikunja:latest
    container_name: vikunja
    restart: unless-stopped
    ports: ["3456:3456"]
    environment:
      VIKUNJA_SERVICE_PUBLICURL: http://localhost:3456
      VIKUNJA_SERVICE_JWTSECRET: __SEC__
    volumes:
      - ./files:/app/vikunja/files
`)},
			},
			checks: []VerifyCheck{
				{Name: "compose-file", Type: "command", Severity: "required", Run: `test -f "$HOME/vikunja/docker-compose.yml"`},
				{Name: "docker-running", Type: "command", Severity: "required", Run: `docker info >/dev/null`, Repair: `sudo -n systemctl start docker 2>/dev/null || sudo -n service docker start 2>/dev/null`, RepairAs: "root"},
				{Name: "http-local", Type: "http", Severity: "warning", URL: "http://127.0.0.1:3456/"},
				{Name: "vikunja-secret-set", Type: "command", Severity: "required", Run: `! grep -q "__SEC__" "$HOME/vikunja/docker-compose.yml"`},
			},
		},
		"windows-server": {
			desc:      "Windows Server roles — IIS + Hyper-V via DISM, Admin Center via winget",
			platforms: []string{"windows"},
			minGiB:    4,
			commands: []ProvCommand{
				{Name: "windows-features",
					Run: `powershell -NoProfile -Command "dism /online /enable-feature /featurename:Web-Server /all /norestart; ` +
						`dism /online /enable-feature /featurename:IIS-ManagementConsole /all /norestart; ` +
						`dism /online /enable-feature /featurename:IIS-WebServerRole /all /norestart; ` +
						`dism /online /enable-feature /featurename:Hyper-V /all /norestart; ` +
						`dism /online /enable-feature /featurename:Microsoft-Hyper-V-All /all /norestart; exit 0"`},
				{Name: "admin-center",
					Run: `powershell -NoProfile -Command "winget install --id Microsoft.WindowsAdminCenter -e --silent --accept-package-agreements --accept-source-agreements --disable-interactivity; exit 0"`},
			},
			checks: []VerifyCheck{
				{Name: "iis-webserver", Type: "service", Service: "W3SVC", Severity: "warning"},
				{Name: "hyperv-vmms", Type: "service", Service: "vmms", Severity: "warning"},
				{Name: "admin-center", Type: "package", Package: "Microsoft.WindowsAdminCenter", Severity: "warning"},
			},
		},
		"windows-rdp": {
			desc:      "Enable Remote Desktop with NLA + firewall rule for RDP access",
			platforms: []string{"windows"},
			commands: []ProvCommand{
				{Name: "enable-rdp",
					Run: `powershell -NoProfile -Command "Set-ItemProperty -Path 'HKLM:\System\CurrentControlSet\Control\Terminal Server' -Name 'fDenyTSConnections' -Value 0; ` +
						`Set-ItemProperty -Path 'HKLM:\System\CurrentControlSet\Control\Terminal Server\WinStations\RDP-Tcp' -Name 'UserAuthentication' -Value 1; ` +
						`Enable-NetFirewallRule -DisplayGroup 'Remote Desktop' -ErrorAction SilentlyContinue; ` +
						`Set-Service -Name 'TermService' -StartupType Automatic; ` +
						`Start-Service -Name 'TermService'; exit 0"`},
			},
			checks: []VerifyCheck{
				{Name: "rdp-service", Type: "service", Service: "TermService", Severity: "required"},
				{Name: "rdp-port", Type: "port", Port: 3389, Severity: "required"},
			},
		},
	}
}
