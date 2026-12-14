#!/bin/sh
set -eu

repo="2kims/peng"
github="https://github.com/$repo"

usage() {
	cat <<'EOF'
Install peng from GitHub Releases.

Usage:
  sh install.sh

Environment:
  VERSION   Release tag or version to install, e.g. v0.1.0 or 0.1.0.
            Defaults to the latest GitHub release.
  BINDIR    Install directory. Defaults to $HOME/.local/bin.

Examples:
  sh install.sh
  BINDIR=/usr/local/bin sh install.sh
  VERSION=v0.1.0 sh install.sh
EOF
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

need() {
	command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

case "${1:-}" in
	-h | --help)
		usage
		exit 0
		;;
	"") ;;
	*) die "unknown argument: $1 (use --help)" ;;
esac

need curl
need tar

bindir="${BINDIR:-"$HOME/.local/bin"}"

os="$(uname -s)"
case "$os" in
	Darwin) os="darwin" ;;
	Linux) os="linux" ;;
	*) die "unsupported OS: $os" ;;
esac

arch="$(uname -m)"
case "$arch" in
	x86_64 | amd64) arch="amd64" ;;
	arm64 | aarch64) arch="arm64" ;;
	*) die "unsupported architecture: $arch" ;;
esac

tag="${VERSION:-}"
if [ -z "$tag" ]; then
	tag="$(
		curl -fsSL "https://api.github.com/repos/$repo/releases/latest" |
			sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' |
			head -n 1
	)"
	[ -n "$tag" ] || die "could not resolve latest release; set VERSION=vX.Y.Z"
fi

case "$tag" in
	v*) version="${tag#v}" ;;
	*) version="$tag"; tag="v$tag" ;;
esac

asset="peng_${version}_${os}_${arch}.tar.gz"
base="$github/releases/download/$tag"

tmp="${TMPDIR:-/tmp}/peng-install.$$"
cleanup() {
	rm -rf "$tmp"
}
trap cleanup EXIT INT TERM
mkdir -p "$tmp"

echo "Downloading $asset..."
curl -fsSL "$base/$asset" -o "$tmp/$asset"
curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt"

checksum_line="$(grep "  $asset\$" "$tmp/checksums.txt" || true)"
[ -n "$checksum_line" ] || die "checksums.txt did not contain $asset"

if command -v sha256sum >/dev/null 2>&1; then
	(cd "$tmp" && printf '%s\n' "$checksum_line" | sha256sum -c -) >/dev/null
elif command -v shasum >/dev/null 2>&1; then
	(cd "$tmp" && printf '%s\n' "$checksum_line" | shasum -a 256 -c -) >/dev/null
else
	die "required command not found: sha256sum or shasum"
fi

mkdir -p "$tmp/extract"
tar -xzf "$tmp/$asset" -C "$tmp/extract"

bins="peng peng-tui dot"
# peng-lint ships from the release that added it; older archives lack it.
[ -f "$tmp/extract/peng-lint" ] && bins="$bins peng-lint"
for bin in $bins; do
	[ -f "$tmp/extract/$bin" ] || die "$asset did not contain $bin"
	chmod +x "$tmp/extract/$bin"
done

mkdir -p "$bindir"
for bin in $bins; do
	cp "$tmp/extract/$bin" "$bindir/$bin"
	chmod +x "$bindir/$bin"
done

echo "Installed peng $tag to $bindir"
case ":$PATH:" in
	*":$bindir:"*) ;;
	*) echo "Note: $bindir is not on PATH." ;;
esac
