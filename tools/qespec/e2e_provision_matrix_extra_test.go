package qespec

// GENERATED (idempotent) by prov-e2e/gen-matrix-cases.py — coverage
// is computed against provisionMatrixBase only, every uncovered
// (os, release, edition) cell is probed through `quickprovision plan`,
// and one case is emitted per cell — visual cells included, whose
// honest ceiling is download+conf+launch+boot-probe evidence (install
// stays manual; the bootProbe artifact records qemu liveness/QMP/serial
// bytes). Hand-tuned cases live in e2e_provision_test.go; do not edit
// generated files by hand — regenerate them instead.

import "slices"

// provisionMatrixExtra appends to the hand-tuned base matrix — see
// provisionMatrix in e2e_provision_test.go. It concatenates the
// per-provider case tables emitted as sibling generated files.
var provisionMatrixExtra = slices.Concat(
	provisionMatrixExtraAlpineUnattended,
	provisionMatrixExtraAnacondaKickstart,
	provisionMatrixExtraApplianceImage,
	provisionMatrixExtraArtixBasestrap,
	provisionMatrixExtraCasperClone,
	provisionMatrixExtraCoreosIgnition,
	provisionMatrixExtraDebianPreseed,
	provisionMatrixExtraFlatcarIgnition,
	provisionMatrixExtraFreebsdShell,
	provisionMatrixExtraGentooStage3,
	provisionMatrixExtraGuixSerial,
	provisionMatrixExtraHardenedbsdShell,
	provisionMatrixExtraHarvesterConfigurl,
	provisionMatrixExtraK3osConfigurl,
	provisionMatrixExtraKairosConfigurl,
	provisionMatrixExtraKnoppixClone,
	provisionMatrixExtraLiveClone,
	provisionMatrixExtraNetbsdSets,
	provisionMatrixExtraNixosSerial,
	provisionMatrixExtraNocloudImage,
	provisionMatrixExtraOpenbsdAutoinstall,
	provisionMatrixExtraOpensuseAutoyast,
	provisionMatrixExtraOpenwrtSerial,
	provisionMatrixExtraParrotLive,
	provisionMatrixExtraPhotonKickstart,
	provisionMatrixExtraProxmoxAutoinstall,
	provisionMatrixExtraRancherosConfigurl,
	provisionMatrixExtraSlackwareLive,
	provisionMatrixExtraSolusClone,
	provisionMatrixExtraTurnkeyClone,
	provisionMatrixExtraTurnkeyLive,
	provisionMatrixExtraUbiquityPreseed,
	provisionMatrixExtraUbuntuAutoinstall,
	provisionMatrixExtraUbuntuDesktopAutoinstall,
	provisionMatrixExtraUltramarineLive,
	provisionMatrixExtraVisual,
	provisionMatrixExtraVoidXbps,
	provisionMatrixExtraVyosLive,
)
