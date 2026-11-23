package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraSlackwareLive — slackware-live cells of the coverage matrix.
var provisionMatrixExtraSlackwareLive = []provisionCase{
	{
		name: "slackware-13-37", os: "slackware", release: "13.37", edition: "",
		wantProvide: "slackware-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — slackware live serial-install variant",
	},
	{
		name: "slackware-14-0", os: "slackware", release: "14.0", edition: "",
		wantProvide: "slackware-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — slackware live serial-install variant",
	},
	{
		name: "slackware-14-1", os: "slackware", release: "14.1", edition: "",
		wantProvide: "slackware-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — slackware live serial-install variant",
	},
	{
		name: "slackware-14-2", os: "slackware", release: "14.2", edition: "",
		wantProvide: "slackware-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — slackware live serial-install variant",
	},
	{
		name: "slackware-15-0", os: "slackware", release: "15.0", edition: "",
		wantProvide: "slackware-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  120, sshMin: 20, minRAM: "2G",
		notes: "coverage expansion — slackware live serial-install variant",
	},
}
