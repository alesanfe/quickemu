package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

// provisionMatrixExtraArtixBasestrap — artix-basestrap cells of the coverage matrix.
var provisionMatrixExtraArtixBasestrap = []provisionCase{
	{
		name: "artixlinux-latest-base-dinit", os: "artixlinux", release: "latest", edition: "base-dinit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-base-s6", os: "artixlinux", release: "latest", edition: "base-s6",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-cinnamon-dinit", os: "artixlinux", release: "latest", edition: "cinnamon-dinit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-cinnamon-openrc", os: "artixlinux", release: "latest", edition: "cinnamon-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-community-gtk-openrc", os: "artixlinux", release: "latest", edition: "community-gtk-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-community-qt-openrc", os: "artixlinux", release: "latest", edition: "community-qt-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-lxqt-runit", os: "artixlinux", release: "latest", edition: "lxqt-runit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-mate-dinit", os: "artixlinux", release: "latest", edition: "mate-dinit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-mate-openrc", os: "artixlinux", release: "latest", edition: "mate-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-plasma-dinit", os: "artixlinux", release: "latest", edition: "plasma-dinit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-plasma-openrc", os: "artixlinux", release: "latest", edition: "plasma-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-xfce-dinit", os: "artixlinux", release: "latest", edition: "xfce-dinit",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
	{
		name: "artixlinux-latest-xfce-openrc", os: "artixlinux", release: "latest", edition: "xfce-openrc",
		wantProvide: "artix-basestrap",
		wantSteps:   []string{"await-install", "wait-ssh", "verify", "seal"},
		installMin:  60, sshMin: 20,
		notes: "coverage expansion — artix basestrap edition variant",
	},
}
