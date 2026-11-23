package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraOpensuseAutoyast — opensuse-autoyast cells of the coverage matrix.
var provisionMatrixExtraOpensuseAutoyast = []provisionCase{
	{
		name: "opensuse-15-0", os: "opensuse", release: "15.0", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-0-arm64", os: "opensuse", release: "15.0", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-1", os: "opensuse", release: "15.1", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-1-arm64", os: "opensuse", release: "15.1", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-2", os: "opensuse", release: "15.2", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-2-arm64", os: "opensuse", release: "15.2", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-3", os: "opensuse", release: "15.3", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-3-arm64", os: "opensuse", release: "15.3", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-4", os: "opensuse", release: "15.4", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-4-arm64", os: "opensuse", release: "15.4", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-5", os: "opensuse", release: "15.5", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-5-arm64", os: "opensuse", release: "15.5", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-15-6-arm64", os: "opensuse", release: "15.6", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-16-0", os: "opensuse", release: "16.0", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-16-0-arm64", os: "opensuse", release: "16.0", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-tumbleweed", os: "opensuse", release: "tumbleweed", edition: "",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
	{
		name: "opensuse-tumbleweed-arm64", os: "opensuse", release: "tumbleweed", edition: "", arch: "arm64",
		wantProvide: "opensuse-autoyast",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 30, minDisk: "30G",
		notes: "coverage expansion — opensuse autoyast variant",
	},
}
