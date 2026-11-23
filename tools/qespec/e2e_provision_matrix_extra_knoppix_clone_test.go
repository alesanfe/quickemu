package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraKnoppixClone — knoppix-clone cells of the coverage matrix.
var provisionMatrixExtraKnoppixClone = []provisionCase{
	{
		name: "knoppix-7-0-5", os: "knoppix", release: "7.0.5", edition: "",
		wantProvide: "knoppix-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — knoppix serial poor-man's-install variant",
	},
	{
		name: "knoppix-7-2-0", os: "knoppix", release: "7.2.0", edition: "",
		wantProvide: "knoppix-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — knoppix serial poor-man's-install variant",
	},
	{
		name: "knoppix-9-1", os: "knoppix", release: "9.1", edition: "",
		wantProvide: "knoppix-clone",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "25G",
		notes: "coverage expansion — knoppix serial poor-man's-install variant",
	},
}
