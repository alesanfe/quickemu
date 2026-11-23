package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraGuixSerial — guix-serial cells of the coverage matrix.
var provisionMatrixExtraGuixSerial = []provisionCase{
	{
		name: "guix-1-2-0", os: "guix", release: "1.2.0", edition: "",
		wantProvide: "guix-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "24G",
		notes: "coverage expansion — guix serial-install variant",
	},
	{
		name: "guix-1-3-0", os: "guix", release: "1.3.0", edition: "",
		wantProvide: "guix-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "24G",
		notes: "coverage expansion — guix serial-install variant",
	},
	{
		name: "guix-1-4-0", os: "guix", release: "1.4.0", edition: "",
		wantProvide: "guix-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "24G",
		notes: "coverage expansion — guix serial-install variant",
	},
	{
		name: "guix-1-5-0", os: "guix", release: "1.5.0", edition: "",
		wantProvide: "guix-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "24G",
		notes: "coverage expansion — guix serial-install variant",
	},
	{
		name: "guix-1-5-0-arm64", os: "guix", release: "1.5.0", edition: "", arch: "arm64",
		wantProvide: "guix-serial",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "24G",
		notes: "coverage expansion — guix serial-install variant",
	},
}
