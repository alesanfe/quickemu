# Catalog trust matrix — v1 (2026-11)

Contract between quickget-catalog resolvers, quickget-cli and
quickget-vm for how much a resolved artifact URL can be trusted.
Trust grades are computed per resolved variant by `trustOf`
(tools/quickget-catalog/main.go) and surface as `trust` on check
output / the `--trust` gate in quickget-cli.

## Grade rubric

| Grade | Meaning | Download policy |
|-------|---------|-----------------|
| A+ | Checksum document carries a vendor signature verified at resolution time (signify/Ed25519; e.g. openbsd `SHA256.sig`) | verified + authenticated |
| A | Digest fetched over HTTPS from the same origin (or a related subdomain) as the artifact | verified |
| B | Digest present but from a different origin, or served over cleartext | verified, warning |
| C | Digest returned by a scrape resolver with opaque provenance | verified, warning |
| D | URL resolved, **no checksum/signature** | unverified — explicit trust-gate exception |
| E | No resolvable URL (unsupported combo, manual download, resolver failure) | cannot download |

`sameOrigin` treats exact hosts and sub/super-domain pairs as one
origin (e.g. `dl-cdn.alpinelinux.org` vs `alpinelinux.org`).

## Static baseline (catalog.json, 396 entries)

| Resolver kind | Entries | Digest source |
|---------------|---------|---------------|
| `scrape: true` | 310 | resolver-dependent — see degraded table |
| static `hash_url` | 33 | `hash_url` template (origin vs artifact decides A/B) |
| static, no `hash_url` | 53 | none — grade D when URL resolves |

Live grading: `tools/quickget-catalog/quickget-catalog trust <os>
<release> <edition> <arch>` (calls the real resolver).

## Degraded-trust inventory (explicit exceptions)

Families where at least one supported variant resolves below B —
kept as a checklist for driving D→B upgrades. Each row names the
mechanism that *would* lift the grade.

| OS | Current | Reason | Upgrade path |
|----|---------|--------|--------------|
| freebsd | C/B | DIGESTS/index scraped per-arch | upstream signed checksum manifest (CHECKSUM.SHA512) |
| opensuse (leap/microos) | C | sha256 scraped alongside iso on mirrors | `*.iso.sha256` is same-origin — B achievable |
| void | C | per-file sha256 on repo-default mirror | same-origin → B; verify hash fetch hits mirror not docs site |
| guix | C | `*.iso.sig` exists but no digest file fetched | publish detatched-sig verification or fetch `.sha256` |
| taloslinux | C | GitHub release asset, digest in release body/notes | `ghISOsha` + `*.sha256` asset when published |
| kairos | C | GitHub releases carry `*-sha256sum.txt` | `ghISOsums` already wired for manifest assets |
| openwrt | C | `sha256sums` file lives next to image | same-origin fetch → B |
| haos | D | GitHub release, no digest asset for ova/qcow2 | upstream does not publish digests — keep gated exception |
| kali | C | `SHA256SUMS` on cdimage mirror | same-origin → B when hash fetch wired for arm64 paths too |
| netbsd | C | `.MD5`/`.SHA512` per port dir | prefer SHA512, same-origin → B |

Policy: a D/E grade on a *stable* channel variant is a bug unless it
appears here with a named upgrade path or an explicit "upstream
publishes nothing" note. Prerelease/legacy variants may sit at D
without exception entry.

## Structured consumers

- `quickget-catalog variants <os> [release]` — the availability
  matrix as JSON (release × edition × arch cells with
  `available`/`reason`/`tags`). This is what quickgui filters on.
- `quickget --check-json` — probe rows carry `integrity`
  (`digest`|`none`) end-to-end; `reason` is the actionable text for
  skip/fail rows.
- `ArtifactVariant` (tools/quickget-catalog/variant.go) is the typed
  internal contract: availability is validated before resolution
  and `Integrity.Source` carries checksum provenance (resolved
  hash_url or `resolver:<os>`) instead of the old `sha==""`
  sentinel.

## Monitoring & SLO

The full-catalog probe is the upstream-drift detector:

```sh
quickget --check-json            # every OS × declared variant
quickget --check-json <os>       # one family
```

Run it scheduled (weekly). SLO targets: ≥95% `pass` on `active`
entries, 0 `error` rows (a parse/gate failure is a catalog bug, not
upstream drift), and any previously-`pass` variant flipping to
`fail`/`error` opens a repair task — target fix inside one release
cycle. D-grade variants on stable channels are tracked in the
exception table above, never silently grown.

The artifact stage (`qedev check-catalog --probe-artifacts`, also
scheduled weekly) goes one probe deeper: a 64 KiB range fetch per
cell verifies image magic bytes — CD001/UDF for ISO9660 — without
downloading or installing anything (VISTA A-03). `error` rows fail
the gate; `pass` rows split into magic-verified vs reach-only, and
reach-only **iso** cells print as a watch-list (raw/qcow2/vmdk have
no head magic by design, so reach-only is honest there).

## Regeneration

The matrix is data-derived; regenerate the static baseline with:

```sh
python3 - <<'EOF'
import json
cat = json.load(open('catalog/data/catalog.json'))
for e in cat['entries']:
    kind = 'scrape' if e.get('scrape') else ('hash_url' if e.get('hash_url') else 'none')
    print(f"{e['os']}\t{kind}")
EOF
```

and the live grades with
`for os in ...; do tools/quickget-catalog/quickget-catalog trust $os latest "" amd64; done`.
