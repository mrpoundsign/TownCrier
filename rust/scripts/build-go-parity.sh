#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
OUT_DIR="${TOWNCRIER_RUST_FIXTURES:-$HOME/.cache/towncrier-rust-fixtures}"
SRC_GO="$SCRIPT_DIR/parity_go.go"
STAGE_DIR="$REPO_ROOT/build/parity_go_tmp"

export PATH="$HOME/.asdf/shims:$HOME/.asdf/bin:/home/linuxbrew/.linuxbrew/bin:/usr/local/go/bin:$PATH"
mkdir -p "$OUT_DIR" "$STAGE_DIR"
trap 'rm -rf "$STAGE_DIR"' EXIT

# Strip the leading //go:build ignore header when staging for compilation.
sed '/^\/\/go:build ignore$/d' "$SRC_GO" > "$STAGE_DIR/main.go"
cd "$REPO_ROOT"

echo "==> Building Go parity & benchmark harness..."
CGO_ENABLED=1 go build -tags nosherpa -o "$OUT_DIR/parity_go" ./build/parity_go_tmp
ls -lh "$OUT_DIR/parity_go"
