package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraHarvesterConfigurl — harvester-configurl cells of the coverage matrix.
var provisionMatrixExtraHarvesterConfigurl = []provisionCase{
	{
		name: "harvester-v1-2-2", os: "harvester", release: "v1.2.2", edition: "",
		wantProvide: "harvester-configurl",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30, minRAM: "5G", minDisk: "170G", minFreeGB: 80,
		notes: "coverage expansion — harvester config-url variant",
	},
}
