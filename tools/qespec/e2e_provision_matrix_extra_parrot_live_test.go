package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraParrotLive — parrot-live cells of the coverage matrix.
var provisionMatrixExtraParrotLive = []provisionCase{
	{
		name: "parrotsec-7-3-home", os: "parrotsec", release: "7.3", edition: "home",
		wantProvide: "parrot-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — parrot live squashfs-clone variant",
	},
	{
		name: "parrotsec-7-3-security", os: "parrotsec", release: "7.3", edition: "security",
		wantProvide: "parrot-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — parrot live squashfs-clone variant",
	},
	{
		name: "parrotsec-7-4-home-arm64", os: "parrotsec", release: "7.4", edition: "home", arch: "arm64",
		wantProvide: "parrot-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — parrot live squashfs-clone variant",
	},
	{
		name: "parrotsec-7-4-security-arm64", os: "parrotsec", release: "7.4", edition: "security", arch: "arm64",
		wantProvide: "parrot-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — parrot live squashfs-clone variant",
	},
}
