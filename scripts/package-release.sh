#!/usr/bin/env bash
# Run from the repository root. Produces one platform archive and its SHA-256.
set -euo pipefail

export CGO_ENABLED=0
goos=${GOOS:-$(go env GOOS)}
goarch=${GOARCH:-$(go env GOARCH)}
channel=${GX_RELEASE_CHANNEL:-stable}
version=${GX_RELEASE_VERSION:-}
revision=${GX_RELEASE_REVISION:-}
number=${GX_RELEASE_NUMBER:-0}
flags="-s -w"
if [[ -n "$version" ]]; then
  [[ $version =~ ^v?[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'Invalid release version' >&2; exit 2; }
  [[ $channel == stable || $channel == dev ]] || { echo 'Invalid channel' >&2; exit 2; }
  [[ $revision =~ ^[a-fA-F0-9]{7,64}$ ]] || { echo 'Invalid release revision' >&2; exit 2; }
  [[ $number =~ ^(0|[1-9][0-9]{0,9})$ && $number -le 4294967295 ]] || { echo 'Invalid build number' >&2; exit 2; }
  flags+=" -X main.releaseVersion=${version#v} -X main.buildChannel=$channel -X main.releaseRevision=$revision -X main.releaseNumber=$number"
elif [[ $channel != stable || -n "$revision" || $number != 0 ]]; then
  echo 'Set GX_RELEASE_VERSION when supplying release metadata.' >&2
  exit 2
fi

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
name=gx
if [[ $goos == windows ]]; then name=gx.exe; fi
GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="$flags" -o "$stage/$name" ./cmd/gx
cp -R README.md notices "$stage/"
mkdir "$stage/docs"
cp docs/permissions.md docs/verification.md "$stage/docs/"
archive="gx-$goos-$goarch.tar.gz"
tar -C "$stage" -czf "$archive" "$name" README.md notices docs
if command -v sha256sum >/dev/null; then
  sha256sum "$archive" > "$archive.sha256"
else
  shasum -a 256 "$archive" > "$archive.sha256"
fi
if [[ $channel == dev ]]; then
  printf '{"version":"%s","commit":"%s","build":%s}\n' "${version#v}" "$revision" "$number" > latest.json
fi
