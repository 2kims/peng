#!/usr/bin/env bash
# Cross-build gindog-viz for all release targets and stage the binaries
# under dist-viz/ where .goreleaser.yaml can pull them into the matching
# gindog archive.
#
# Uses cargo-zigbuild: a cargo wrapper that uses zig as the linker,
# letting us cross-compile to both Linux and macOS from a single Linux
# runner without needing osxcross or an Apple SDK. Same conceptual fit
# as `cross`, with darwin support that actually works in CI.
#
# Required tools (CI installs them, see .github/workflows/release.yml):
#   - rustup with the four release targets installed
#   - zig (the compiler/linker)
#   - cargo-zigbuild
set -euo pipefail

cd "$(dirname "$0")/.."

# Map: rust-target -> goreleaser os_arch suffix (matches {{ .Os }}_{{ .Arch }}).
# Each binary lands in its own per-arch subdirectory so goreleaser's
# archives.files block can `strip_parent` and drop the binary into the
# archive root as plain `gindog-viz`, sibling to the `gindog` binary.
TARGETS=(
  "x86_64-unknown-linux-gnu:linux_amd64"
  "aarch64-unknown-linux-gnu:linux_arm64"
  "x86_64-apple-darwin:darwin_amd64"
  "aarch64-apple-darwin:darwin_arm64"
)

mkdir -p dist-viz

(
  cd gindog-viz
  for entry in "${TARGETS[@]}"; do
    target="${entry%%:*}"
    suffix="${entry##*:}"
    echo "==> building gindog-viz for $target"
    cargo zigbuild --release --target "$target"
    mkdir -p "../dist-viz/${suffix}"
    cp "target/$target/release/gindog-viz" "../dist-viz/${suffix}/gindog-viz"
  done
)

echo
echo "==> staged binaries:"
ls -lh dist-viz/
