#!/usr/bin/env bash
set -euo pipefail

# Installs the optional Linux desktop GUI dependencies for Blood pkg/ui:
#   - libharfbuzz-dev, libxcb-randr0-dev (Wayland/X11 + FreeType + Fontconfig are already present)
#   - wgpu-native v29.0.1.1 (Vulkan backend) in /usr/local/include/webgpu and /usr/local/lib
# Then rebuilds build/bin/TownCrier-blood for native WSLg execution.

WGPU_VERSION="v29.0.1.1"
WGPU_ZIP="wgpu-linux-x86_64-release.zip"
WGPU_URL="https://github.com/gfx-rs/wgpu-native/releases/download/${WGPU_VERSION}/${WGPU_ZIP}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "==> [1/4] Installing libharfbuzz-dev and libxcb-randr0-dev..."
sudo apt-get update
sudo apt-get install -y libharfbuzz-dev libxcb-randr0-dev unzip

echo "==> [2/4] Downloading wgpu-native ${WGPU_VERSION} (${WGPU_ZIP})..."
curl -fsSL "$WGPU_URL" -o "$TMP_DIR/$WGPU_ZIP"
unzip -q "$TMP_DIR/$WGPU_ZIP" -d "$TMP_DIR/wgpu"

echo "==> [3/4] Installing wgpu-native headers & shared library into /usr/local..."
sudo mkdir -p /usr/local/include/webgpu /usr/local/lib
sudo cp -f "$TMP_DIR/wgpu/include/webgpu/"*.h /usr/local/include/webgpu/
sudo cp -f "$TMP_DIR/wgpu/lib/libwgpu_native.so" /usr/local/lib/
sudo ldconfig

echo "==> [4/4] Rebuilding build/bin/TownCrier-blood with Vulkan + HarfBuzz enabled..."
BLOOD="$(command -v blood || echo "$HOME/.blood/bin/blood")"
if [ ! -x "$BLOOD" ]; then
  echo "error: blood executable not found on PATH or at $HOME/.blood/bin/blood" >&2
  exit 1
fi
cd "$ROOT_DIR/blood"
"$BLOOD" build --release tc-desktop -o "$ROOT_DIR/build/bin/TownCrier-blood"

echo ""
echo "Linked GUI libraries:"
ldd "$ROOT_DIR/build/bin/TownCrier-blood" | grep -E 'wgpu|wayland|xcb|xkb|harfbuzz|freetype|fontconfig' || true
echo ""
echo "Ready! Launch in WSLg with:"
echo "  $ROOT_DIR/build/bin/TownCrier-blood"
