#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
echo "==> [1/3] cargo fmt --all -- --check"
"$SCRIPT_DIR/cargo-wsl.sh" fmt --all -- --check
echo "✓ rustfmt clean!"

echo "==> [2/3] cargo clippy --workspace --all-targets -- -D warnings"
"$SCRIPT_DIR/cargo-wsl.sh" clippy --workspace --all-targets -- -D warnings
echo "✓ clippy clean (0 warnings, 0 errors)!"

TEST_JOBS="${RUST_TEST_JOBS:-4}"
echo "==> [3/3] cargo test --workspace -j ${TEST_JOBS}"
"$SCRIPT_DIR/cargo-wsl.sh" test --workspace -j "${TEST_JOBS}"
echo "✓ All workspace tests passed!"
