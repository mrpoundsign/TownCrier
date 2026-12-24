# TownCrier Rust Port (`rewrite_towncrier_rust`)

Side-by-side **45-crate Rust workspace** (32 non-UI core crates + 13 `eframe`/`egui 0.38` desktop UI crates) preserved on branch `rewrite_towncrier_rust` for future reference. The existing Go codebase remains untouched on this branch.

- **Status & Resume Guide**: [`UI_EVALUATION.md`](./UI_EVALUATION.md) — full desktop architecture, crate matrix, visual/media parity & Windows QA fixes, remaining gaps, and build/test instructions.
- **Core PoC & Benchmarks**: [`EVALUATION.md`](./EVALUATION.md) — historical 32-crate non-UI core PoC (`archive/rust-core-poc-2026-12`), cross-language differential parity results, and Go-vs-Rust benchmarks.

## Snapshot

- **Workspace**: 45 crates (`tc-proto` through `tc-desktop`), **1,004 passing tests** (`863` core + `141` UI/desktop), `0` clippy warnings (`-D warnings`), `0` rustfmt diffs.
- **Safety**: 41/45 crates enforce `#![forbid(unsafe_code)]`; 4/45 (`tc-singleinstance`, `tc-tts`, `tc-stt`, `tc-desktop`) enforce `#![deny(unsafe_code)]` with `unsafe` isolated strictly to OS/FFI modules.
- **Windows Binary**: `build/bin/TownCrier-rs.exe` — `197,762,048` bytes (`188.6 MiB`), stripped `x86_64-pc-windows-gnu` GUI build (`windows_subsystem = "windows"`).

## Quickstart (WSL)

```bash
# Run rustfmt, clippy (-D warnings), and workspace tests (-j 4, native ext4 target dir, auto-uses mold)
./rust/scripts/verify-all.sh

# Cross-compile the stripped Windows release binary
export CARGO_TARGET_DIR="$HOME/.cache/towncrier-rust-target"
./rust/scripts/cargo-wsl.sh build --release --target x86_64-pc-windows-gnu -p tc-desktop
cp "$CARGO_TARGET_DIR/x86_64-pc-windows-gnu/release/towncrier-rs.exe" build/bin/TownCrier-rs.exe

# Generate headless docshots
./rust/scripts/cargo-wsl.sh run --example docshots -p tc-ui-shell -- /tmp/tc-rust-docshots
```

## Isolated Windows Testing

```powershell
# In-memory demo mode (never touches %APPDATA% or OS keyring)
.\build\bin\TownCrier-rs.exe --demo

# Isolated profile directory
.\build\bin\TownCrier-rs.exe --config-dir .\build\tmp-rs-profile
```
