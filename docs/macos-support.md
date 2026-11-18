# macOS support matrix

Quickemu ships **two** macOS providers with different coverage. This
matrix is generated from `catalog/data/macos-support.json` by
`quickget-vm macos-support` — regenerate it rather than editing by hand.

> **Catalogued ≠ installable.** A release listed here resolves an
> artifact upstream; it is *not* a guarantee the VM installs and reaches
> SSH. `verified` requires a completed E2E; everything else is evidence
> of availability only.

## Providers

| Provider | What it is | Speed | Coverage |
|---|---|---|---|
| `macos-golden` | Preinstalled SSH-ready qcow2 (cocoon-macos) + LongQT OpenCore | Fast (~90 s) | Only releases cocoon publishes |
| `macos` → `macos-recovery` | Apple RecoveryImage + OSX-KVM OpenCore, serial-driven install | Slow, fragile | Any release Apple still serves |

## Matrix (probe of 2026-11-16)

Hardware profile: `macos-golden` rows report `qemu-skylake-client-v1`
(Skylake-Client, AVX2, QEMU/KVM, OVMF). `macos-recovery` rows report a
per-release profile (`macos-<release>-q35-v1`, see
`tools/quickget-vm/macos_legacy.go`) — q35 + host-passthrough CPU +
OVMF/OpenCore + AHCI/E1000, with the SMBIOS/board-id and CPU feature
gates specific to that release.

| Release | macos-golden | macos-recovery |
|---|---|---|
| sequoia (15) | **verified** — E2E passed 2026-11-16 | available-unverified |
| tahoe (26) | **verified** — E2E passed 2026-11-16 | available-unverified |
| sonoma (14) | unsupported — no golden image | available-unverified |
| ventura (13) | unsupported — no golden image | available-unverified |
| monterey (12) | unsupported — no golden image | available-unverified |
| big-sur (11) | unsupported — no golden image | available-unverified |
| catalina (10.15) | unsupported — no golden image | available-unverified |
| mojave (10.14) | unsupported — no golden image | available-unverified |
| high-sierra (10.13) | unsupported — no golden image | available-unverified — **media only, no boot profile yet** |
| sierra (10.12) | unsupported — no golden image | available-unverified — media only |
| elcapitan (10.11) | unsupported — no golden image | available-unverified — media only |
| yosemite (10.10) | unsupported — no golden image | available-unverified — media only |
| mavericks (10.9) | unsupported — no golden image | available-unverified — media only |
| mountainlion (10.8) | unsupported — no golden image | available-unverified — media only |
| lion (10.7) | unsupported — no golden image | available-unverified — media only |

> **Pre-Mojave caveat:** the seven oldest releases resolve Apple's
> RecoveryImage metadata, but no machine/bootloader profile exists for
> them yet — `available-unverified` here means *media resolvable*, not
> *installable*. Each needs its own QEMU machine profile, CPU model,
> bootloader and E2E before it can claim more (see the pre-Mojave
> support backlog: High Sierra is the recommended first vertical slice).

## Reading the states

- **verified** — full E2E passed recently (boot → SSH → provision →
  verify → shutdown → seal).
- **available-unverified** — the artifact resolves upstream (Apple
  RecoveryImage metadata, or the ghcr manifest + pinned digest), but no
  completed install proves boot/SSH. Treat as "should fetch", not
  "should install".
- **unsupported** — a definitive negative with a `reasonCode`
  (`GOLDEN_IMAGE_NOT_PUBLISHED`, `RECOVERY_NOT_RETURNED_BY_APPLE`, …).

Regenerate the live matrix (probes Apple + ghcr, no multi-GB downloads):

```sh
quickget macos-support                 # table, all releases
quickget macos-support tahoe           # one release
quickget-vm macos-support --json       # machine-readable
quickget-vm macos-support --release tahoe --deep
quickget-vm macos-support --record macos-golden/tahoe   # after a passing E2E
```

## Evidence and expiry

`verified` is never inferred — it requires a recorded E2E pass. The
record lives in machine-local state
(`$XDG_DATA_HOME/quickemu/macos-support-evidence.json`, override with
`QE_SUPPORT_EVIDENCE`) and carries `verifiedAt` + a validity window:
**30 days for golden, 14 days for recovery**. When a record expires the
row drops back to `available-unverified` with reason `EVIDENCE_STALE` —
re-run the E2E and `--record` again to renew it. This is what keeps
catalog presence, artifact availability and proven installability as
three separate claims.

## Known limitations (headless provisioning)

- No GPU acceleration (`vmware-svga` has no macOS driver) — headless only.
- No audio (`virtio-sound-pci` unsupported), no Wi-Fi — Ethernet only.
- The `virtio-9p` host share does not work in macOS guests.
- `macos-recovery` depends on Apple's osrecovery service staying up and
  the installer UI staying automatable — the most fragile path.
