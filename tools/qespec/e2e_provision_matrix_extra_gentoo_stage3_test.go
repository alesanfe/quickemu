package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraGentooStage3 — gentoo-stage3 cells of the coverage matrix.
var provisionMatrixExtraGentooStage3 = []provisionCase{
	{
		name: "funtoo-latest", os: "funtoo", release: "latest", edition: "",
		wantProvide: "gentoo-stage3",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — gentoo stage3 serial-install variant",
	},
	{
		name: "gentoo-latest-minimal-arm64", os: "gentoo", release: "latest", edition: "minimal", arch: "arm64",
		wantProvide: "gentoo-stage3",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minDisk: "24G",
		notes: "coverage expansion — gentoo stage3 serial-install variant",
	},
}
