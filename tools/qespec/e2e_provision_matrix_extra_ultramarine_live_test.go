package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraUltramarineLive — ultramarine-live cells of the coverage matrix.
var provisionMatrixExtraUltramarineLive = []provisionCase{
	{
		name: "ultramarine-39", os: "ultramarine", release: "39", edition: "",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "coverage expansion — ultramarine live-install variant",
	},
	{
		name: "ultramarine-40", os: "ultramarine", release: "40", edition: "",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "coverage expansion — ultramarine live-install variant",
	},
	{
		name: "ultramarine-41", os: "ultramarine", release: "41", edition: "",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "coverage expansion — ultramarine live-install variant",
	},
	{
		name: "ultramarine-42", os: "ultramarine", release: "42", edition: "",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "coverage expansion — ultramarine live-install variant",
	},
	{
		name: "ultramarine-43", os: "ultramarine", release: "43", edition: "",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "coverage expansion — ultramarine live-install variant",
	},
	{
		name: "ultramarine-44", os: "ultramarine", release: "44", edition: "",
		wantProvide: "ultramarine-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  90, sshMin: 30, minDisk: "25G",
		notes: "coverage expansion — ultramarine live-install variant",
	},
}
