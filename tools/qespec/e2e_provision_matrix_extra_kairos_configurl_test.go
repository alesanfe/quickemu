package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraKairosConfigurl — kairos-configurl cells of the coverage matrix.
var provisionMatrixExtraKairosConfigurl = []provisionCase{
	{
		name: "kairos-latest-arm64", os: "kairos", release: "latest", edition: "", arch: "arm64",
		wantProvide: "kairos-configurl",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  45, sshMin: 30,
		notes: "coverage expansion — kairos config-url variant",
	},
}
