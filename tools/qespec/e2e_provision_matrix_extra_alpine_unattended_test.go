package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraAlpineUnattended — alpine-unattended cells of the coverage matrix.
var provisionMatrixExtraAlpineUnattended = []provisionCase{
	{
		name: "alpine-v3-19", os: "alpine", release: "v3.19", edition: "",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
	{
		name: "alpine-v3-19-arm64", os: "alpine", release: "v3.19", edition: "", arch: "arm64",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
	{
		name: "alpine-v3-20", os: "alpine", release: "v3.20", edition: "",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
	{
		name: "alpine-v3-20-arm64", os: "alpine", release: "v3.20", edition: "", arch: "arm64",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
	{
		name: "alpine-v3-21", os: "alpine", release: "v3.21", edition: "",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
	{
		name: "alpine-v3-21-arm64", os: "alpine", release: "v3.21", edition: "", arch: "arm64",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
	{
		name: "alpine-v3-22-arm64", os: "alpine", release: "v3.22", edition: "", arch: "arm64",
		wantProvide: "alpine-unattended",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 20, minRAM: "1G", minDisk: "8G",
		notes: "coverage expansion — alpine unattended variant",
	},
}
