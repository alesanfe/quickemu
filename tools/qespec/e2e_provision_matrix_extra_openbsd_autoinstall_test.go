package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraOpenbsdAutoinstall — openbsd-autoinstall cells of the coverage matrix.
var provisionMatrixExtraOpenbsdAutoinstall = []provisionCase{
	{
		name: "openbsd-7-7", os: "openbsd", release: "7.7", edition: "",
		wantProvide: "openbsd-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		// net-dns6: same host-infra gap as the base openbsd case —
		// the ISP intercepts AAAA and no reachable resolver serves
		// it (verified live on the 8.0 base case). Not a guest defect.
		envFail: []string{"net-dns6"},
		notes:   "coverage expansion — openbsd autoinstall variant",
	},
	{
		name: "openbsd-7-7-arm64", os: "openbsd", release: "7.7", edition: "", arch: "arm64",
		wantProvide: "openbsd-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		// net-dns6: same host-infra gap as the base openbsd case —
		// the ISP intercepts AAAA and no reachable resolver serves
		// it (verified live on the 8.0 base case). Not a guest defect.
		envFail: []string{"net-dns6"},
		notes:   "coverage expansion — openbsd autoinstall variant",
	},
	{
		name: "openbsd-8-0", os: "openbsd", release: "8.0", edition: "",
		wantProvide: "openbsd-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		// net-dns6: same host-infra gap as the base openbsd case —
		// the ISP intercepts AAAA and no reachable resolver serves
		// it (verified live on the 8.0 base case). Not a guest defect.
		envFail: []string{"net-dns6"},
		notes:   "coverage expansion — openbsd autoinstall variant",
	},
	{
		name: "openbsd-8-0-arm64", os: "openbsd", release: "8.0", edition: "", arch: "arm64",
		wantProvide: "openbsd-autoinstall",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		// net-dns6: same host-infra gap as the base openbsd case —
		// the ISP intercepts AAAA and no reachable resolver serves
		// it (verified live on the 8.0 base case). Not a guest defect.
		envFail: []string{"net-dns6"},
		notes:   "coverage expansion — openbsd autoinstall variant",
	},
}
