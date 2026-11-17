#!/bin/bash
# build-pkg.sh — assemble quickemu-<ver>-darwin-<arch>.pkg on macOS.
#
# QEMU-MAC-302 / ADR-0016. Runs on a macos-* GitHub runner (pkgbuild and
# productbuild only exist on macOS). Builds the same stage/ layout the
# tarball job produces, then wraps it in a relocatable-prefix .pkg:
#
#   stage/bin/*                  -> /usr/local/bin/
#   stage/libexec/quickemu/*     -> /usr/local/libexec/quickemu/
#   stage/share/*                -> /usr/local/share/
#
# /usr/local is used on BOTH arches (ADR-0016): it is a neutral prefix
# that does not collide with Homebrew's /opt/homebrew and keeps the
# FindTool sibling resolution (<prefix>/bin -> <prefix>/libexec) intact.
#
# Signing/notarization (QEMU-MAC-304) is gated on secrets — when
# APPLE_SIGNING_IDENTITY / APPLE_NOTARY_* are absent the .pkg ships
# unsigned and is labelled as such, never silently.
#
# Usage: build-pkg.sh <version> <arch> [outdir]
set -euo pipefail

VER="${1:?version required}"
ARCH="${2:?arch required (amd64|arm64)}"
OUT="${3:-dist}"
PREFIX="/usr/local"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"   # repo root
HERE="$(cd "$(dirname "$0")" && pwd)"

cd "$ROOT"

echo "==> building Go tools into stage/ ($ARCH)"
mkdir -p stage/bin stage/libexec/quickemu
export CGO_ENABLED=0 GOFLAGS=-mod=vendor
for d in tools/*/; do
  name=$(basename "$d")
  [ -f "$d/go.mod" ] || continue
  pub=$(awk -v m="$name" '$1==m {print $2; exit}' tools/entries)
  [ "$pub" = "-" ] && continue
  [ "$(cd "$d" && go list -f '{{.Name}}' .)" = "main" ] || continue
  (cd "$d" && go build -trimpath -ldflags "-s -w" \
    -o "../../stage/libexec/quickemu/$name" .)
  [ -z "$pub" ] || cp "stage/libexec/quickemu/$name" "stage/bin/$pub"
done

mkdir -p stage/share/quickemu \
  stage/share/bash-completion/completions \
  stage/share/fish/vendor_completions.d \
  stage/share/zsh/site-functions
cp -a schemas catalog stage/share/quickemu/
cp -a completions/*.bash stage/share/bash-completion/completions/
cp -a completions/*.fish stage/share/fish/vendor_completions.d/
for f in completions/*.zsh; do
  cp -a "$f" "stage/share/zsh/site-functions/_$(basename "$f" .zsh)"
done
cp -a README.md LICENSE docs stage/share/quickemu/

# sanity: the staged toolset must self-resolve before packaging
stage/bin/quickemu --help >/dev/null
stage/bin/quickget --help >/dev/null
stage/bin/quickreport >/dev/null

echo "==> assembling pkg payload under ${PREFIX}"
rm -rf /tmp/qepayload && mkdir -p "/tmp/qepayload${PREFIX}"
cp -a stage/bin        "/tmp/qepayload${PREFIX}/bin"
cp -a stage/libexec    "/tmp/qepayload${PREFIX}/libexec"
cp -a stage/share      "/tmp/qepayload${PREFIX}/share"
chmod -R u=rwX,go=rX /tmp/qepayload

echo "==> pkgbuild component package"
PKGROOT=/tmp/qepayload
COMPONENT=/tmp/quickemu-component.pkg
rm -f "$COMPONENT"
pkgbuild \
  --root "$PKGROOT" \
  --identifier com.quickemu.project.quickemu \
  --version "$VER" \
  --install-location "$PREFIX" \
  --ownership recommended \
  "$COMPONENT"

# preinstall/postinstall are distribution-level scripts: they live in
# $HERE/scripts and are attached to the product via --resources below.
chmod +x "$HERE/scripts/preinstall" "$HERE/scripts/postinstall"

echo "==> productbuild distribution package"
mkdir -p "$OUT"
DIST_PKG="$OUT/quickemu-${VER}-darwin-${ARCH}.pkg"
rm -f "$DIST_PKG"
sed "s/__VERSION__/${VER}/" "$HERE/distribution.xml" > /tmp/distribution.xml
productbuild \
  --distribution /tmp/distribution.xml \
  --resources "$HERE/scripts" \
  --package-path /tmp \
  "$DIST_PKG"

echo "==> built $DIST_PKG"
ls -lh "$DIST_PKG"

# --- optional signing + notarization (QEMU-MAC-304) -------------------
# Secrets absent -> unsigned pkg, clearly labelled. Present -> sign the
# component + product, then submit for notarization and staple.
if [ -n "${APPLE_SIGNING_IDENTITY:-}" ]; then
  echo "==> codesign"
  codesign --sign "$APPLE_SIGNING_IDENTITY" --timestamp \
    --options runtime "$COMPONENT" "$DIST_PKG"
  if [ -n "${APPLE_NOTARY_PROFILE:-}" ]; then
    echo "==> notarize"
    xcrun notarytool submit "$DIST_PKG" --keychain-profile "$APPLE_NOTARY_PROFILE" --wait
    xcrun stapler staple "$DIST_PKG"
  fi
else
  echo "==> no APPLE_SIGNING_IDENTITY — leaving unsigned (labelled)"
fi
