package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraProxmoxAutoinstall — proxmox-autoinstall cells of the coverage matrix.
var provisionMatrixExtraProxmoxAutoinstall = []provisionCase{
	{
		name: "proxmox-backup-server-2-4-1", os: "proxmox-backup-server", release: "2.4-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-backup-server-3-4-1", os: "proxmox-backup-server", release: "3.4-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-backup-server-4-1-1", os: "proxmox-backup-server", release: "4.1-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-backup-server-4-2-1", os: "proxmox-backup-server", release: "4.2-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-datacenter-manager-1-0-2", os: "proxmox-datacenter-manager", release: "1.0-2", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-datacenter-manager-1-1-1", os: "proxmox-datacenter-manager", release: "1.1-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-mail-gateway-7-3-1", os: "proxmox-mail-gateway", release: "7.3-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-mail-gateway-8-2-1", os: "proxmox-mail-gateway", release: "8.2-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-mail-gateway-9-0-1", os: "proxmox-mail-gateway", release: "9.0-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-mail-gateway-9-1-1", os: "proxmox-mail-gateway", release: "9.1-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-ve-7-4-1", os: "proxmox-ve", release: "7.4-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-ve-8-4-1", os: "proxmox-ve", release: "8.4-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-ve-9-1-1", os: "proxmox-ve", release: "9.1-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
	{
		name: "proxmox-ve-9-2-1", os: "proxmox-ve", release: "9.2-1", edition: "",
		wantProvide: "proxmox-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "32G",
		notes: "coverage expansion — proxmox answer-file autoinstall variant",
	},
}
