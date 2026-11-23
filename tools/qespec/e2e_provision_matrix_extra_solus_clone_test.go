package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraSolusClone — solus-clone cells of the coverage matrix.
var provisionMatrixExtraSolusClone = []provisionCase{
	{
		name: "solus-2024-10-14-budgie", os: "solus", release: "2024-10-14", edition: "Budgie",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2024-10-14-gnome", os: "solus", release: "2024-10-14", edition: "GNOME",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2024-10-14-plasma", os: "solus", release: "2024-10-14", edition: "Plasma",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2024-10-14-xfce", os: "solus", release: "2024-10-14", edition: "Xfce",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-01-26-budgie", os: "solus", release: "2025-01-26", edition: "Budgie",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-01-26-gnome", os: "solus", release: "2025-01-26", edition: "GNOME",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-01-26-plasma", os: "solus", release: "2025-01-26", edition: "Plasma",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-01-26-xfce", os: "solus", release: "2025-01-26", edition: "Xfce",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-11-29-budgie", os: "solus", release: "2025-11-29", edition: "Budgie",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-11-29-gnome", os: "solus", release: "2025-11-29", edition: "GNOME",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-11-29-plasma", os: "solus", release: "2025-11-29", edition: "Plasma",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2025-11-29-xfce", os: "solus", release: "2025-11-29", edition: "Xfce",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2026-04-18-budgie", os: "solus", release: "2026-04-18", edition: "Budgie",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2026-04-18-gnome", os: "solus", release: "2026-04-18", edition: "GNOME",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2026-04-18-plasma", os: "solus", release: "2026-04-18", edition: "Plasma",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-2026-04-18-xfce", os: "solus", release: "2026-04-18", edition: "Xfce",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-4-4-gnome", os: "solus", release: "4.4", edition: "GNOME",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-4-4-mate", os: "solus", release: "4.4", edition: "MATE",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-4-5-budgie", os: "solus", release: "4.5", edition: "Budgie",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-4-5-gnome", os: "solus", release: "4.5", edition: "GNOME",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-4-5-plasma", os: "solus", release: "4.5", edition: "Plasma",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
	{
		name: "solus-4-5-xfce", os: "solus", release: "4.5", edition: "Xfce",
		wantProvide: "solus-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "4G",
		notes: "coverage expansion — solus clone variant",
	},
}
