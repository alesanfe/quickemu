package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraHardenedbsdShell — hardenedbsd-shell cells of the coverage matrix.
var provisionMatrixExtraHardenedbsdShell = []provisionCase{
	{
		name: "hardenedbsd-13-stable", os: "hardenedbsd", release: "13-stable", edition: "",
		wantProvide: "hardenedbsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — hardenedbsd bsdinstall variant",
	},
	{
		name: "hardenedbsd-15-stable", os: "hardenedbsd", release: "15-stable", edition: "",
		wantProvide: "hardenedbsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — hardenedbsd bsdinstall variant",
	},
}
