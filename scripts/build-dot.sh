#!/usr/bin/env bash
# Build a statically-linked Graphviz `dot` binary for the host platform
# and stage it under dist-dot/<os>_<arch>/dot. Release pipelines bundle
# the result into the matching gindog archive so Diagram mode works
# without a separate `brew install graphviz` step.
#
# This script does NOT cross-compile. Each release target needs its own
# native runner that runs this script and uploads its dist-dot/ output.
# The release workflow stitches them together; see
# .github/workflows/release.yml.
#
# Required tools:
#   - bash, curl, tar, make, gcc/clang
#   - bison, flex
#   - autoconf, automake, libtool, pkg-config, m4
#   On Ubuntu: apt-get install -y build-essential bison flex \
#              autoconf automake libtool pkg-config
#   On macOS:  brew install autoconf automake libtool
#
# Output: dist-dot/<os>_<arch>/dot   (plus a sibling LICENSE.txt)
set -euo pipefail

# Pinned version — bump deliberately. Latest Graphviz tarballs live at
# https://gitlab.com/api/v4/projects/4207231/packages/generic/graphviz-releases/...
GRAPHVIZ_VERSION="${GRAPHVIZ_VERSION:-12.2.1}"
TARBALL_URL="https://gitlab.com/api/v4/projects/4207231/packages/generic/graphviz-releases/${GRAPHVIZ_VERSION}/graphviz-${GRAPHVIZ_VERSION}.tar.gz"

# Detect host OS/arch in the same goos_goarch form gindog-tui / goreleaser use.
# Note: this script is "native build only" — it builds for whatever arch the
# process is running as. CI handles darwin/amd64 by wrapping this script with
# `arch -x86_64`, which makes the process run under Rosetta on an arm64
# macos-14 runner; uname then reports x86_64 here and the build is natively
# x86_64 from the script's perspective. Real cross-compile (autotools + darwin
# libtool) hit hard-to-fix mixed-cputype issues in static archives — Rosetta
# sidesteps the whole problem at the cost of a slower build.
case "$(uname -s)" in
  Darwin)  HOST_OS="darwin" ;;
  Linux)   HOST_OS="linux"  ;;
  *) echo "build-dot.sh: unsupported OS $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64)        HOST_ARCH="amd64" ;;
  arm64|aarch64)       HOST_ARCH="arm64" ;;
  *) echo "build-dot.sh: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
HOST_TRIPLE="${HOST_OS}_${HOST_ARCH}"

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="${ROOT}/build/graphviz-${HOST_TRIPLE}"   # per-target so multiple builds can coexist
OUTDIR="${ROOT}/dist-dot/${HOST_TRIPLE}"

mkdir -p "${WORK}" "${OUTDIR}"

echo "==> Building Graphviz ${GRAPHVIZ_VERSION} statically for ${HOST_TRIPLE}"
echo "    work dir: ${WORK}"
echo "    output:   ${OUTDIR}/dot"

# 1. Fetch + extract source (skip if already done).
SRC="${WORK}/graphviz-${GRAPHVIZ_VERSION}"
if [[ ! -d "${SRC}" ]]; then
  TARBALL="${WORK}/graphviz-${GRAPHVIZ_VERSION}.tar.gz"
  echo "==> Downloading ${TARBALL_URL}"
  curl -fsSL -o "${TARBALL}" "${TARBALL_URL}"
  echo "==> Extracting"
  tar -xzf "${TARBALL}" -C "${WORK}"
fi

cd "${SRC}"

# 2. Configure. The flag list is deliberately minimal — we only need
#    `dot -Tplain`, which has no use for any image, font, or GUI deps.
#
#    --disable-ltdl is the critical one. Without it Graphviz tries to
#    dlopen plugins at runtime from libdir, which makes the binary
#    non-portable; --disable-ltdl statically links every plugin into
#    the main binary instead.
if [[ ! -f Makefile ]]; then
  echo "==> Configuring"
  CFLAGS="${CFLAGS:--O2}" \
  ./configure \
    --disable-shared \
    --enable-static \
    --disable-ltdl \
    --without-x \
    --without-libgd \
    --without-pangocairo \
    --without-rsvg \
    --without-poppler \
    --without-freetype2 \
    --without-fontconfig \
    --without-gts \
    --without-gtk \
    --without-quartz \
    --without-webp \
    --without-zlib \
    --disable-perl \
    --disable-php \
    --disable-python \
    --disable-ruby \
    --disable-tcl \
    --disable-swig \
    --disable-guile \
    --disable-go \
    --disable-java \
    --disable-lua \
    --disable-ocaml \
    --disable-r \
    --disable-sharp \
    --disable-d \
    1>"${WORK}/configure.log" 2>&1 || {
      echo "build-dot.sh: configure failed. tail of log:" >&2
      tail -50 "${WORK}/configure.log" >&2
      exit 1
    }
fi

# 3. Build.
echo "==> Building (this takes 2-5 minutes)"
CORES="$(getconf _NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)"
make -j"${CORES}" >"${WORK}/build.log" 2>&1 || {
  echo "build-dot.sh: build failed. tail of log:" >&2
  tail -80 "${WORK}/build.log" >&2
  exit 1
}

# 4. Locate + sanity-check the dot binary.
#    With --disable-shared the Makefile builds `dot_static` (plugins
#    statically linked in) instead of `dot` (which would dlopen them).
#    dot_static IS what we want — fully self-contained, no plugin path
#    fiddling at runtime.
DOT_BIN="${SRC}/cmd/dot/dot_static"
if [[ ! -x "${DOT_BIN}" ]]; then
  echo "build-dot.sh: expected dot_static binary at ${DOT_BIN} not found" >&2
  echo "    (build/graphviz/.../cmd/dot/ contents:)" >&2
  ls "${SRC}/cmd/dot/" >&2 || true
  exit 1
fi

# Smoke test: feed it a one-edge graph and confirm it produces plain output.
SMOKE_OUT=$("${DOT_BIN}" -Tplain <<<'digraph { a -> b }' 2>&1) || {
  echo "build-dot.sh: smoke test failed:" >&2
  echo "${SMOKE_OUT}" >&2
  exit 1
}
if ! grep -q "^node a " <<<"${SMOKE_OUT}"; then
  echo "build-dot.sh: smoke test output looks wrong:" >&2
  echo "${SMOKE_OUT}" >&2
  exit 1
fi
# Sanity-check the binary's arch matches the host (caught a Rosetta misconfig
# in early CI testing — if make didn't actually run under Rosetta, the binary
# came out arm64 instead of x86_64 and would be unrunnable on Intel Macs).
if command -v file >/dev/null 2>&1 && [[ "${HOST_OS}" == "darwin" ]]; then
  FILE_OUT=$(file "${DOT_BIN}")
  case "${HOST_ARCH}" in
    amd64) [[ "${FILE_OUT}" == *"x86_64"* ]] || { echo "expected x86_64, got: ${FILE_OUT}" >&2; exit 1; } ;;
    arm64) [[ "${FILE_OUT}" == *"arm64"* ]]  || { echo "expected arm64, got: ${FILE_OUT}" >&2; exit 1; } ;;
  esac
fi

# 5. Copy out + strip.
cp "${DOT_BIN}" "${OUTDIR}/dot"
chmod +x "${OUTDIR}/dot"
if command -v strip >/dev/null 2>&1; then
  strip "${OUTDIR}/dot" 2>/dev/null || true
fi
cp "${SRC}/COPYING" "${OUTDIR}/LICENSE-graphviz.txt" 2>/dev/null || \
  cp "${SRC}/LICENSE" "${OUTDIR}/LICENSE-graphviz.txt" 2>/dev/null || true

SIZE=$(du -h "${OUTDIR}/dot" | awk '{print $1}')
echo "==> Done. dot binary: ${OUTDIR}/dot (${SIZE})"
