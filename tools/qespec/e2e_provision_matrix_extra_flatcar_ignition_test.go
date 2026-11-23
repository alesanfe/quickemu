package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraFlatcarIgnition — flatcar-ignition cells of the coverage matrix.
var provisionMatrixExtraFlatcarIgnition = []provisionCase{
	{
		name: "flatcar-alpha", os: "flatcar", release: "alpha", edition: "",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-alpha-arm64", os: "flatcar", release: "alpha", edition: "", arch: "arm64",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-beta", os: "flatcar", release: "beta", edition: "",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-beta-arm64", os: "flatcar", release: "beta", edition: "", arch: "arm64",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-lts", os: "flatcar", release: "lts", edition: "",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-lts-arm64", os: "flatcar", release: "lts", edition: "", arch: "arm64",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-stable", os: "flatcar", release: "stable", edition: "",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
	{
		name: "flatcar-stable-arm64", os: "flatcar", release: "stable", edition: "", arch: "arm64",
		wantProvide: "flatcar-ignition",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — flatcar ignition variant",
	},
}
