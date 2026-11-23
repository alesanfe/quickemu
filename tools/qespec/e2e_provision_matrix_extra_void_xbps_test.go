package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraVoidXbps — void-xbps cells of the coverage matrix.
var provisionMatrixExtraVoidXbps = []provisionCase{
	{
		name: "void-20230628-glibc", os: "void", release: "20230628", edition: "glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20230628-musl", os: "void", release: "20230628", edition: "musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20230628-xfce-glibc", os: "void", release: "20230628", edition: "xfce-glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20230628-xfce-musl", os: "void", release: "20230628", edition: "xfce-musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20240314-glibc", os: "void", release: "20240314", edition: "glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20240314-musl", os: "void", release: "20240314", edition: "musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20240314-xfce-glibc", os: "void", release: "20240314", edition: "xfce-glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20240314-xfce-musl", os: "void", release: "20240314", edition: "xfce-musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-glibc", os: "void", release: "20250202", edition: "glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-glibc-arm64", os: "void", release: "20250202", edition: "glibc", arch: "arm64",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-musl", os: "void", release: "20250202", edition: "musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-musl-arm64", os: "void", release: "20250202", edition: "musl", arch: "arm64",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-xfce-glibc-arm64", os: "void", release: "20250202", edition: "xfce-glibc", arch: "arm64",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-xfce-musl", os: "void", release: "20250202", edition: "xfce-musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250202-xfce-musl-arm64", os: "void", release: "20250202", edition: "xfce-musl", arch: "arm64",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250401-enterprise-glibc", os: "void", release: "20250401", edition: "enterprise-glibc",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
	{
		name: "void-20250401-enterprise-musl", os: "void", release: "20250401", edition: "enterprise-musl",
		wantProvide: "void-xbps",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — void xbps builder variant",
	},
}
