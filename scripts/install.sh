#!/usr/bin/env bash
# Install from GitHub Releases or a local pair of archive and checksum files.
set -euo pipefail

fail() { printf 'gx install: %s\n' "$*" >&2; exit 1; }
case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail 'Use Linux or macOS, or run install.ps1 on Windows.' ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) fail "Unsupported CPU: $(uname -m)" ;;
esac

archive="gx-$os-$arch.tar.gz"
dest=${GX_INSTALL_DIR:-"$HOME/.local/bin"}
[[ $dest = /* ]] || fail 'GX_INSTALL_DIR must be an absolute path.'
[[ ! -L "$dest/gx" && ! -d "$dest/gx" ]] || fail "Refusing to replace a link or directory at $dest/gx"
mkdir -p "$dest"
stage=$(mktemp -d "$dest/.gx-install.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT

if [[ -n ${GX_RELEASE_DIR:-} ]]; then
  cp "$GX_RELEASE_DIR/$archive" "$GX_RELEASE_DIR/$archive.sha256" "$stage/"
else
  base=https://github.com/skanga/gx/releases/latest/download
  for file in "$archive.sha256" "$archive"; do
    curl --proto '=https' --proto-redir '=https' -fsSL --retry 2 --max-time 180 "$base/$file" -o "$stage/$file"
  done
fi

cd "$stage"
if command -v sha256sum >/dev/null; then
  digest=$(sha256sum "$archive")
else
  digest=$(shasum -a 256 "$archive")
fi
[[ $(cat "$archive.sha256") == "$digest" ]] || fail "Checksum mismatch for $archive"
tar -xOzf "$archive" gx > gx
[[ -s gx ]] || fail 'Missing gx executable.'
chmod 755 gx
mv -f gx "$dest/gx"
printf 'Installed %s/gx\n' "$dest"
case ":${PATH:-}:" in
  *":$dest:"*) ;;
  *) printf 'Add this directory to PATH with export PATH=%q:"$PATH"\n' "$dest" ;;
esac
