#!/usr/bin/env bash
# Run from the repository root. Produces one platform archive and its SHA-256.
set -euo pipefail

export CGO_ENABLED=0
goos=${GOOS:-$(go env GOOS)}
goarch=${GOARCH:-$(go env GOARCH)}
case "$goos-$goarch" in
  linux-amd64|linux-arm64|darwin-amd64|darwin-arm64|windows-amd64|windows-arm64) ;;
  *) echo "Unsupported release target: $goos-$goarch" >&2; exit 2 ;;
esac
out=${GX_RELEASE_DIR:-.}
channel=${GX_RELEASE_CHANNEL:-stable}
version=${GX_RELEASE_VERSION:-}
revision=${GX_RELEASE_REVISION:-}
number=${GX_RELEASE_NUMBER:-0}
flags="-s -w"
if [[ -n "$version" ]]; then
  [[ $version =~ ^v?[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'Invalid release version' >&2; exit 2; }
  IFS=. read -r major minor patch <<< "${version#v}"
  for part in "$major" "$minor" "$patch"; do
    [[ $part =~ ^(0|[1-9][0-9]{0,9})$ && $part -le 4294967295 ]] || { echo 'Invalid version component' >&2; exit 2; }
  done
  [[ $channel == stable || $channel == dev ]] || { echo 'Invalid channel' >&2; exit 2; }
  [[ $revision =~ ^[a-fA-F0-9]{7,64}$ ]] || { echo 'Invalid release revision' >&2; exit 2; }
  [[ $number =~ ^(0|[1-9][0-9]{0,9})$ && $number -le 4294967295 ]] || { echo 'Invalid build number' >&2; exit 2; }
  if [[ $channel == dev && $number == 0 ]]; then echo 'Development releases require a positive build number' >&2; exit 2; fi
  flags+=" -X main.releaseVersion=${version#v} -X main.buildChannel=$channel -X main.releaseRevision=$revision -X main.releaseNumber=$number"
elif [[ $channel != stable || -n "$revision" || $number != 0 ]]; then
  echo 'Set GX_RELEASE_VERSION when supplying release metadata.' >&2
  exit 2
fi

stage=$(mktemp -d)
stage=$(cd "$stage" && pwd)
trap 'rm -rf "$stage"' EXIT
name=gx
if [[ $goos == windows ]]; then name=gx.exe; fi
GOOS="$goos" GOARCH="$goarch" go build -buildvcs=false -trimpath -ldflags="$flags" -o "$stage/$name" ./cmd/gx
cp -R README.md notices "$stage/"
mkdir "$stage/docs"
cp docs/permissions.md docs/verification.md "$stage/docs/"
archive="gx-$goos-$goarch.tar.gz"
mkdir -p "$out"
cd "$out"
if tar --version 2>/dev/null | grep -q 'GNU tar'; then
  tar -C "$stage" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=u+rwX,go+rX,go-w -cf - "$name" README.md notices docs | gzip -n > "$archive"
else
  COPYFILE_DISABLE=1 tar -C "$stage" -czf "$archive" "$name" README.md notices docs
fi
if command -v sha256sum >/dev/null; then
  digest=$(sha256sum "$archive")
else
  digest=$(shasum -a 256 "$archive")
fi
printf '%s  %s\n' "${digest%% *}" "$archive" > "$archive.sha256"
if [[ $channel == dev ]]; then
  printf '{"version":"%s","commit":"%s","build":%s}\n' "${version#v}" "$revision" "$number" > latest.json
fi
