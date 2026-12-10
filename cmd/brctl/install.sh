#!/bin/sh
# Install brctl, Baserail's command-line tool, from its GitHub releases.
#
#   curl -fsSL https://baserail.dev/install.sh | sh
#
# Settings (environment):
#   BRCTL_VERSION      a release tag, e.g. v1.2.0 (default: the latest)
#   BRCTL_INSTALL_DIR  where to put it (default: /usr/local/bin if writable, else ~/.local/bin)
#   BRCTL_REPO         the GitHub repository with the releases (default: Baserail/cli)
#
# It checks the download against the release's checksums.txt, and against
# its build provenance too when the GitHub CLI (gh) is installed.
set -eu

repo=${BRCTL_REPO:-Baserail/cli}
version=${BRCTL_VERSION:-}

say() { printf '%s\n' "$*" >&2; }
fail() { say "error: $*"; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || fail "$1 is needed to install brctl"; }

need curl
need tar
need uname

case $(uname -s) in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) fail "this script installs brctl on macOS and Linux; on Windows, download the .zip from https://github.com/$repo/releases" ;;
esac
case $(uname -m) in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "brctl is built for amd64 and arm64, not $(uname -m)" ;;
esac

if [ -z "$version" ]; then
  version=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" |
    sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
  [ -n "$version" ] || fail "couldn't find the latest release of $repo; set BRCTL_VERSION"
fi
case $version in v*) ;; *) version=v$version ;; esac
number=${version#v}

archive="brctl_${number}_${os}_${arch}.tar.gz"
base="https://github.com/$repo/releases/download/$version"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading brctl $version for $os/$arch"
curl -fsSL -o "$tmp/$archive" "$base/$archive" || fail "couldn't download $base/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "couldn't download $base/checksums.txt"

want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "$archive isn't in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
  got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
else
  fail "sha256sum or shasum is needed to check the download"
fi
[ "$want" = "$got" ] || fail "the download's checksum doesn't match ($got, want $want); try again"

if command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
  if gh attestation verify "$tmp/$archive" --repo "$repo" >/dev/null 2>&1; then
    say "Build provenance verified (built by $repo's release workflow)"
  else
    fail "the build provenance of $archive didn't verify (gh attestation verify); not installing it"
  fi
fi

tar -xzf "$tmp/$archive" -C "$tmp" brctl

dir=${BRCTL_INSTALL_DIR:-}
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
install -m 0755 "$tmp/brctl" "$dir/brctl" 2>/dev/null || { cp "$tmp/brctl" "$dir/brctl" && chmod 0755 "$dir/brctl"; }

say "Installed $("$dir/brctl" version) to $dir/brctl"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "Add $dir to your PATH, e.g. echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;;
esac
say "Next: brctl login, then brctl completion --help for tab completion"
