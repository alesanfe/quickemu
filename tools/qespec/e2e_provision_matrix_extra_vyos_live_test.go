package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraVyosLive — vyos-live cells of the coverage matrix.
var provisionMatrixExtraVyosLive = []provisionCase{
	{
		name: "vyos-2026-10-21-0025-rolling", os: "vyos", release: "2026.10.21-0025-rolling", edition: "",
		wantProvide: "vyos-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 15,
		notes: "coverage expansion — vyos live-install variant",
	},
	{
		name: "vyos-2026-10-22-0026-rolling", os: "vyos", release: "2026.10.22-0026-rolling", edition: "",
		wantProvide: "vyos-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 15,
		notes: "coverage expansion — vyos live-install variant",
	},
	{
		name: "vyos-2026-10-23-0026-rolling", os: "vyos", release: "2026.10.23-0026-rolling", edition: "",
		wantProvide: "vyos-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 15,
		notes: "coverage expansion — vyos live-install variant",
	},
	{
		name: "vyos-2026-10-26-0027-rolling", os: "vyos", release: "2026.10.26-0027-rolling", edition: "",
		wantProvide: "vyos-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 15,
		notes: "coverage expansion — vyos live-install variant",
	},
	{
		name: "vyos-2026-10-27-0026-rolling", os: "vyos", release: "2026.10.27-0026-rolling", edition: "",
		wantProvide: "vyos-live",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  30, sshMin: 15,
		notes: "coverage expansion — vyos live-install variant",
	},
}
