package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraCoreosIgnition — coreos-ignition cells of the coverage matrix.
var provisionMatrixExtraCoreosIgnition = []provisionCase{
	{
		name: "fedora-coreos-stable", os: "fedora-coreos", release: "stable", edition: "",
		wantProvide: "coreos-ignition",
		wantSteps:   []string{"launch", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "coverage expansion — fedora coreos ignition variant",
	},
	{
		name: "fedora-coreos-stable-arm64", os: "fedora-coreos", release: "stable", edition: "", arch: "arm64",
		wantProvide: "coreos-ignition",
		wantSteps:   []string{"launch", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "coverage expansion — fedora coreos ignition variant",
	},
	{
		name: "fedora-coreos-testing", os: "fedora-coreos", release: "testing", edition: "",
		wantProvide: "coreos-ignition",
		wantSteps:   []string{"launch", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "coverage expansion — fedora coreos ignition variant",
	},
	{
		name: "fedora-coreos-testing-arm64", os: "fedora-coreos", release: "testing", edition: "", arch: "arm64",
		wantProvide: "coreos-ignition",
		wantSteps:   []string{"launch", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 20,
		notes: "coverage expansion — fedora coreos ignition variant",
	},
}
