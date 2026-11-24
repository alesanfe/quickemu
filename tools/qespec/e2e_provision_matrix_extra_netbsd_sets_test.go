package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraNetbsdSets — netbsd-sets cells of the coverage matrix.
var provisionMatrixExtraNetbsdSets = []provisionCase{
	{
		name: "netbsd-10-0", os: "netbsd", release: "10.0", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-10-0-arm64", os: "netbsd", release: "10.0", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-10-1", os: "netbsd", release: "10.1", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-10-1-arm64", os: "netbsd", release: "10.1", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-10-2", os: "netbsd", release: "10.2", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-10-2-arm64", os: "netbsd", release: "10.2", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-11-0", os: "netbsd", release: "11.0", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-11-0-arm64", os: "netbsd", release: "11.0", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-0", os: "netbsd", release: "9.0", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-0-arm64", os: "netbsd", release: "9.0", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-1", os: "netbsd", release: "9.1", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-1-arm64", os: "netbsd", release: "9.1", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-2", os: "netbsd", release: "9.2", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-2-arm64", os: "netbsd", release: "9.2", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-3", os: "netbsd", release: "9.3", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-3-arm64", os: "netbsd", release: "9.3", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-4", os: "netbsd", release: "9.4", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-4-arm64", os: "netbsd", release: "9.4", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-5", os: "netbsd", release: "9.5", edition: "",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
	{
		name: "netbsd-9-5-arm64", os: "netbsd", release: "9.5", edition: "", arch: "arm64",
		wantProvide: "netbsd-sets",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — netbsd sets serial-install variant",
	},
}
