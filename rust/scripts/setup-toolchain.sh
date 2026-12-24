#!/usr/bin/env bash
set -euo pipefail

export PATH="$HOME/.cargo/bin:/home/linuxbrew/.linuxbrew/bin:$HOME/.asdf/shims:$HOME/.asdf/bin:$PATH"

if ! command -v rustup >/dev/null 2>&1; then
    echo "==> Installing rustup (stable + clippy + rustfmt)..."
    curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh -s -- -y --default-toolchain stable --component clippy,rustfmt
fi

# Ensure cargo env is loaded
# shellcheck source=/dev/null
source "$HOME/.cargo/env"

echo "==> Adding cross-compilation target x86_64-pc-windows-gnu..."
rustup target add x86_64-pc-windows-gnu

echo "==> Tool versions:"
rustc --version
cargo --version
rustup target list --installed
protoc --version
x86_64-w64-mingw32-gcc --version | head -n 1
echo "==> Rust toolchain setup complete!"
