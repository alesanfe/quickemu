package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraRancherosConfigurl — rancheros-configurl cells of the coverage matrix.
var provisionMatrixExtraRancherosConfigurl = []provisionCase{
	{
		name: "rancheros-latest", os: "rancheros", release: "latest", edition: "",
		wantProvide: "rancheros-configurl",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minRAM: "4G", minDisk: "20G",
		notes: "coverage expansion — rancheros cloud-init url+ros install variant",
	},
}
