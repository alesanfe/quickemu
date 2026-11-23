package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraFreebsdShell — freebsd-shell cells of the coverage matrix.
var provisionMatrixExtraFreebsdShell = []provisionCase{
	{
		name: "freebsd-14-4-bootonly", os: "freebsd", release: "14.4", edition: "bootonly",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-4-bootonly-arm64", os: "freebsd", release: "14.4", edition: "bootonly", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-4-disc1", os: "freebsd", release: "14.4", edition: "disc1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-4-disc1-arm64", os: "freebsd", release: "14.4", edition: "disc1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-4-dvd1", os: "freebsd", release: "14.4", edition: "dvd1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-4-dvd1-arm64", os: "freebsd", release: "14.4", edition: "dvd1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-5-bootonly", os: "freebsd", release: "14.5", edition: "bootonly",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-5-bootonly-arm64", os: "freebsd", release: "14.5", edition: "bootonly", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-5-disc1", os: "freebsd", release: "14.5", edition: "disc1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-5-disc1-arm64", os: "freebsd", release: "14.5", edition: "disc1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-5-dvd1", os: "freebsd", release: "14.5", edition: "dvd1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-14-5-dvd1-arm64", os: "freebsd", release: "14.5", edition: "dvd1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-0-bootonly", os: "freebsd", release: "15.0", edition: "bootonly",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-0-bootonly-arm64", os: "freebsd", release: "15.0", edition: "bootonly", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-0-disc1", os: "freebsd", release: "15.0", edition: "disc1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-0-disc1-arm64", os: "freebsd", release: "15.0", edition: "disc1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-0-dvd1", os: "freebsd", release: "15.0", edition: "dvd1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-0-dvd1-arm64", os: "freebsd", release: "15.0", edition: "dvd1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-1-bootonly", os: "freebsd", release: "15.1", edition: "bootonly",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-1-bootonly-arm64", os: "freebsd", release: "15.1", edition: "bootonly", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-1-disc1", os: "freebsd", release: "15.1", edition: "disc1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-1-disc1-arm64", os: "freebsd", release: "15.1", edition: "disc1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-1-dvd1", os: "freebsd", release: "15.1", edition: "dvd1",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
	{
		name: "freebsd-15-1-dvd1-arm64", os: "freebsd", release: "15.1", edition: "dvd1", arch: "arm64",
		wantProvide: "freebsd-shell",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minDisk: "20G",
		notes: "coverage expansion — freebsd bsdinstall variant",
	},
}
