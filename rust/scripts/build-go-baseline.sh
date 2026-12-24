#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
OUT_DIR="${TOWNCRIER_RUST_FIXTURES:-$HOME/.cache/towncrier-rust-fixtures}"

export PATH="$HOME/.asdf/shims:$HOME/.asdf/bin:/home/linuxbrew/.linuxbrew/bin:/usr/local/go/bin:$PATH"
mkdir -p "$OUT_DIR"
cd "$REPO_ROOT"

echo "==> Building Go towncrier-worker baseline (-tags nosherpa, stripped, Linux amd64)..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -tags nosherpa -trimpath -ldflags="-s -w" \
    -o "$OUT_DIR/towncrier-worker-go" ./cmd/towncrier-worker

echo "==> Building Go towncrier-worker baseline (-tags nosherpa, stripped, Windows amd64)..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
    go build -tags nosherpa -trimpath -ldflags="-s -w" \
    -o "$OUT_DIR/towncrier-worker-go.exe" ./cmd/towncrier-worker

echo "==> Building Go plugin fixtures..."
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o "$OUT_DIR/wasm-greeter.wasm" ./examples/plugins/wasm-greeter
go build -o "$OUT_DIR/native-echo" ./examples/plugins/native-echo

ls -lh "$OUT_DIR/"
