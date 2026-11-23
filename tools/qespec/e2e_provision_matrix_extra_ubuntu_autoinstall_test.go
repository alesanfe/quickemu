package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraUbuntuAutoinstall — ubuntu-autoinstall cells of the coverage matrix.
var provisionMatrixExtraUbuntuAutoinstall = []provisionCase{
	{
		name: "ubuntu-server-20-04-6", os: "ubuntu-server", release: "20.04.6", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-22-04", os: "ubuntu-server", release: "22.04", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-22-04-5", os: "ubuntu-server", release: "22.04.5", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-22-04-5-arm64", os: "ubuntu-server", release: "22.04.5", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-22-04-arm64", os: "ubuntu-server", release: "22.04", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-2", os: "ubuntu-server", release: "24.04.2", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-2-arm64", os: "ubuntu-server", release: "24.04.2", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-3", os: "ubuntu-server", release: "24.04.3", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-3-arm64", os: "ubuntu-server", release: "24.04.3", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-4", os: "ubuntu-server", release: "24.04.4", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-4-arm64", os: "ubuntu-server", release: "24.04.4", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-5", os: "ubuntu-server", release: "24.04.5", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-5-1", os: "ubuntu-server", release: "24.04.5.1", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-5-arm64", os: "ubuntu-server", release: "24.04.5", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-24-04-arm64", os: "ubuntu-server", release: "24.04", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-26-04", os: "ubuntu-server", release: "26.04", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-26-04-1", os: "ubuntu-server", release: "26.04.1", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-26-04-1-arm64", os: "ubuntu-server", release: "26.04.1", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-26-04-arm64", os: "ubuntu-server", release: "26.04", edition: "", arch: "arm64",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
	{
		name: "ubuntu-server-daily-live", os: "ubuntu-server", release: "daily-live", edition: "",
		wantProvide: "ubuntu-autoinstall",
		wantSteps:   []string{"acquire-image", "await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 30,
		notes: "coverage expansion — ubuntu subiquity autoinstall variant",
	},
}
