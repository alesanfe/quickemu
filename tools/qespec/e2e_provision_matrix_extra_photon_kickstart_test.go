package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraPhotonKickstart — photon-kickstart cells of the coverage matrix.
var provisionMatrixExtraPhotonKickstart = []provisionCase{
	{
		name: "photonos-1-0", os: "photonos", release: "1.0", edition: "",
		wantProvide: "photon-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20,
		notes: "coverage expansion — photon kickstart variant",
	},
	{
		name: "photonos-2-0", os: "photonos", release: "2.0", edition: "",
		wantProvide: "photon-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20,
		notes: "coverage expansion — photon kickstart variant",
	},
	{
		name: "photonos-3-0", os: "photonos", release: "3.0", edition: "",
		wantProvide: "photon-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20,
		notes: "coverage expansion — photon kickstart variant",
	},
	{
		name: "photonos-4-0", os: "photonos", release: "4.0", edition: "",
		wantProvide: "photon-kickstart",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 20,
		notes: "coverage expansion — photon kickstart variant",
	},
}
