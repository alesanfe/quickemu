package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraK3osConfigurl — k3os-configurl cells of the coverage matrix.
var provisionMatrixExtraK3osConfigurl = []provisionCase{
	{
		name: "k3os-latest", os: "k3os", release: "latest", edition: "",
		wantProvide: "k3os-configurl",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30, minRAM: "2G", minDisk: "8G",
		notes: "coverage expansion — k3os install-mode kernel args + config url variant",
	},
}
