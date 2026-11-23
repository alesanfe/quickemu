package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraNixosSerial — nixos-serial cells of the coverage matrix.
var provisionMatrixExtraNixosSerial = []provisionCase{
	{
		name: "nixos-25-11-graphical", os: "nixos", release: "25.11", edition: "graphical",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-25-11-graphical-arm64", os: "nixos", release: "25.11", edition: "graphical", arch: "arm64",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-25-11-minimal", os: "nixos", release: "25.11", edition: "minimal",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-25-11-minimal-arm64", os: "nixos", release: "25.11", edition: "minimal", arch: "arm64",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-26-05-graphical", os: "nixos", release: "26.05", edition: "graphical",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-26-05-graphical-arm64", os: "nixos", release: "26.05", edition: "graphical", arch: "arm64",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-26-05-minimal", os: "nixos", release: "26.05", edition: "minimal",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-26-05-minimal-arm64", os: "nixos", release: "26.05", edition: "minimal", arch: "arm64",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-unstable-graphical", os: "nixos", release: "unstable", edition: "graphical",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-unstable-graphical-arm64", os: "nixos", release: "unstable", edition: "graphical", arch: "arm64",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-unstable-minimal", os: "nixos", release: "unstable", edition: "minimal",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
	{
		name: "nixos-unstable-minimal-arm64", os: "nixos", release: "unstable", edition: "minimal", arch: "arm64",
		wantProvide: "nixos-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — nixos serial-install variant",
	},
}
