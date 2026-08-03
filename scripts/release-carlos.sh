#!/usr/bin/env bash
# release-carlos.sh — cut a stamped carlos release and publish it to the
# public carlosframework/releases repo, so the carlosframework/homebrew-tap
# formula has something to point at.
#
# Why this exists: carlosframework/platform (this repo) is private, so a
# Homebrew formula can't fetch its source tarball or its own GitHub release
# assets anonymously. carlosframework/releases is a public, binaries-only
# mirror repo that exists purely to be fetched by the tap. This script
# builds the four binaries, tags this repo, and publishes the release —
# the same steps that produced tags v0.1.0 and v0.2.0, done by hand before
# this script existed.
#
# Usage:
#   scripts/release-carlos.sh v0.3.0
#
# Requires: go, gh (authenticated with push access to carlosframework/platform
# and carlosframework/releases), sha256sum (or shasum on macOS).
#
# What it does NOT do: touch carlosframework/homebrew-tap. After this script
# publishes the release, update Formula/carlos.rb by hand (version, the four
# urls, the four sha256 values printed at the end) via a branch + PR in that
# repo — see its README for the tap's conventions.

set -euo pipefail

VERSION="${1:-}"
if [[ -z "$VERSION" ]]; then
  echo "usage: $0 vX.Y.Z" >&2
  exit 1
fi
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "error: version must look like vX.Y.Z (got: $VERSION)" >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

if [[ -n "$(git status --porcelain)" ]]; then
  echo "error: working tree is dirty — commit or stash before releasing" >&2
  exit 1
fi

BRANCH="$(git rev-parse --abbrev-ref HEAD)"
if [[ "$BRANCH" != "main" ]]; then
  echo "error: release from main, not '$BRANCH' — checkout main and pull first" >&2
  exit 1
fi

if git rev-parse "$VERSION" >/dev/null 2>&1; then
  echo "error: tag $VERSION already exists" >&2
  exit 1
fi

echo "==> sanity: go build, go vet, go test ./..."
go build ./...
go vet ./...
go test ./... -count=1

DIST="$(mktemp -d)"
trap 'rm -rf "$DIST"' EXIT

LDFLAGS="-X github.com/carlosframework/platform/internal/version.Build=${VERSION}"

echo "==> building four platform/arch binaries stamped ${VERSION}"
for pair in "darwin arm64" "darwin amd64" "linux arm64" "linux amd64"; do
  read -r os arch <<<"$pair"
  echo "    ${os}/${arch}"
  GOOS="$os" GOARCH="$arch" go build -ldflags "$LDFLAGS" -o "${DIST}/carlos-${os}-${arch}" .
done

echo "==> checksums"
(
  cd "$DIST"
  sha256sum carlos-darwin-amd64 carlos-darwin-arm64 carlos-linux-amd64 carlos-linux-arm64 > SHA256SUMS.txt
  cat SHA256SUMS.txt
)

echo "==> smoke test: native binary prints the stamped version"
NATIVE_OS="$(go env GOOS)"
NATIVE_ARCH="$(go env GOARCH)"
NATIVE_BIN="${DIST}/carlos-${NATIVE_OS}-${NATIVE_ARCH}"
chmod +x "$NATIVE_BIN"
GOT="$("$NATIVE_BIN" version)"
WANT="carlos ${VERSION}"
if [[ "$GOT" != "$WANT" ]]; then
  echo "error: expected '${WANT}', got '${GOT}'" >&2
  exit 1
fi
echo "    ${GOT}"

echo "==> tagging ${VERSION} on this repo (carlosframework/platform) and pushing the tag"
git tag -a "$VERSION" -m "carlos ${VERSION}"
git push origin "$VERSION"

echo "==> publishing carlosframework/releases release ${VERSION}"
gh release create "$VERSION" \
  --repo carlosframework/releases \
  --title "carlos ${VERSION}" \
  --notes "Built from carlosframework/platform @ ${VERSION}. Verify with SHA256SUMS.txt. See the repo README for install instructions." \
  "${DIST}"/carlos-darwin-amd64 \
  "${DIST}"/carlos-darwin-arm64 \
  "${DIST}"/carlos-linux-amd64 \
  "${DIST}"/carlos-linux-arm64 \
  "${DIST}"/SHA256SUMS.txt

echo
echo "==> done. Next: bump carlosframework/homebrew-tap's Formula/carlos.rb"
echo "    (branch + PR, not a direct push to main) with:"
echo "      version \"${VERSION#v}\""
echo "    and the four urls/sha256 values above, matching the pattern already"
echo "    in that file. See its README for the tap's conventions."
