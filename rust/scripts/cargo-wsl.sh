#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUST_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

export PATH="$HOME/.cargo/bin:/home/linuxbrew/.linuxbrew/bin:$HOME/.asdf/shims:$HOME/.asdf/bin:$PATH"
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$HOME/.cache/towncrier-rust-target}"
export PROTOC="${PROTOC:-/home/linuxbrew/.linuxbrew/bin/protoc}"
export CARGO_TERM_COLOR="${CARGO_TERM_COLOR:-never}"

mkdir -p "$CARGO_TARGET_DIR"
cd "$RUST_DIR"
exec cargo "$@"
