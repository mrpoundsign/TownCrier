#!/usr/bin/env bash
set -euo pipefail

# TownCrier Build Script (Windows, Linux & macOS)
# Usage:
#   ./build.sh          # Run lint, test, build Windows & Linux binaries, and package into dist/
#   ./build.sh win      # Build Windows GUI executable into build/bin/TownCrier.exe
#   ./build.sh linux    # Build Linux GUI executable into build/bin/towncrier
#   ./build.sh worker   # Build headless Linux remote processing worker into build/bin/towncrier-worker
#   ./build.sh worker-win # Build Windows GUI remote processing worker + setup installer into build/bin/
#   ./build.sh worker-win-cuda # Stage local Windows CUDA 12 + cuDNN 9 worker in build/bin/worker-cuda/
#   ./build.sh mac      # Build macOS GUI executable into build/bin/towncrier
#   ./build.sh lint     # Run go fix --diff and golangci-lint-v2
#   ./build.sh test     # Run unit tests
#   ./build.sh test-pkg # Run pkg/cmd/examples unit tests (CI shard)
#   ./build.sh test-internal   # Run internal non-UI unit tests (CI shard)
#   ./build.sh test-pluginhost # Run pluginhost unit & race stress tests (CI shard)
#   ./build.sh test-ui  # Run UI unit test shards (CI shard)
#   ./build.sh test-stress     # Run core & UI concurrency race stress tests (CI shard)
#   ./build.sh screenshots # Regenerate isolated documentation screenshots into docs/screenshots/
#   ./build.sh blood-screenshots # Regenerate Blood headless docshots into blood/docs/screenshots/
#   ./build.sh proto    # Regenerate Protobuf Go bindings from proto/
#   ./build.sh package  # Package zip/tar.gz distributions into dist/
#   ./build.sh package-mac # Package macOS distribution into dist/
#   ./build.sh clean    # Clean build and dist outputs

TARGET="${1:-all}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_DIR="$ROOT_DIR/build"
BIN_DIR="$BUILD_DIR/bin"
DIST_DIR="$ROOT_DIR/dist"
SHARED_CACHE_DIR="${TOWNCRIER_BUILD_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/towncrier-build}"
DEFAULT_VER=$(grep -E '^[[:space:]]*Version[[:space:]]*=' "$ROOT_DIR/FyneApp.toml" 2>/dev/null | head -n1 | sed -E 's/.*"([^"]+)".*/\1/' || true)
VERSION="${VERSION:-${DEFAULT_VER:-0.1.0-dev}}"

mkdir -p "$BUILD_DIR" "$BIN_DIR" "$DIST_DIR" "$ROOT_DIR/cmd/launcher/payload" "$ROOT_DIR/cmd/installer/payload" "$ROOT_DIR/cmd/worker-launcher/payload" "$ROOT_DIR/cmd/worker-installer/payload"
touch "$ROOT_DIR/cmd/launcher/payload/placeholder.txt" "$ROOT_DIR/cmd/installer/payload/placeholder.txt" "$ROOT_DIR/cmd/worker-launcher/payload/placeholder.txt" "$ROOT_DIR/cmd/worker-installer/payload/placeholder.txt"

if command -v git &>/dev/null && [ -d "$ROOT_DIR/.git" ] && [ -d "$ROOT_DIR/.githooks" ]; then
    git -C "$ROOT_DIR" config core.hooksPath .githooks 2>/dev/null || true
fi

for dir in "$HOME/.local/bin" "$HOME/go/bin" "/usr/local/go/bin" "$HOME/.asdf/shims" "$HOME/.asdf/bin" "/home/linuxbrew/.linuxbrew/bin" "/home/linuxbrew/.linuxbrew/sbin"; do
    if [ -d "$dir" ] && [[ ":$PATH:" != *":$dir:"* ]]; then
        export PATH="$dir:$PATH"
    fi
done
if command -v go &>/dev/null; then
    for dir in "$(go env GOBIN 2>/dev/null || true)" "$(go env GOPATH 2>/dev/null || true)/bin"; do
        if [ -n "$dir" ] && [ -d "$dir" ] && [[ ":$PATH:" != *":$dir:"* ]]; then
            export PATH="$dir:$PATH"
        fi
    done
fi

fetch_dlls() {
    echo "==> Verifying Windows runtime DLLs in $BIN_DIR..."
    local dml_cache="$SHARED_CACHE_DIR/sherpa-directml-v1.13.8-ort1.24.4"
    local dml_url="${SHERPA_DIRECTML_URL:-https://github.com/mrpoundsign/TownCrier/releases/download/sherpa-directml-v1.13.8-ort1.24.4/sherpa-onnx-v1.13.8-ort1.24.4-win-x64-directml.zip}"

    if [ "${SHERPA_DIRECTML_SKIP:-0}" != "1" ]; then
        if [ ! -f "$dml_cache/DirectML.dll" ] || [ ! -f "$dml_cache/onnxruntime.dll" ] || [ ! -f "$dml_cache/sherpa-onnx-c-api.dll" ]; then
            if command -v curl &>/dev/null; then
                local tmp_zip="$BUILD_DIR/sherpa-directml.zip"
                if curl -fsSL --retry 2 --connect-timeout 5 -o "$tmp_zip" "$dml_url" 2>/dev/null; then
                    mkdir -p "$dml_cache"
                    if command -v unzip &>/dev/null; then
                        unzip -oq "$tmp_zip" -d "$dml_cache"
                    else
                        python3 -c "import zipfile; zipfile.ZipFile('$tmp_zip').extractall('$dml_cache')"
                    fi
                    rm -f "$tmp_zip"
                    echo "✓ Downloaded Windows DirectML runtime bundle into $dml_cache"
                else
                    rm -f "$tmp_zip"
                fi
            fi
        fi

        if [ -f "$dml_cache/DirectML.dll" ] && [ -f "$dml_cache/onnxruntime.dll" ] && [ -f "$dml_cache/sherpa-onnx-c-api.dll" ]; then
            cp -f "$dml_cache/"*.dll "$BIN_DIR/"
            echo "✓ Copied Windows DirectML runtime DLLs from $dml_cache to $BIN_DIR"
            return 0
        fi
    fi

    rm -f "$BIN_DIR/DirectML.dll"
    if [ ! -f "$BIN_DIR/onnxruntime.dll" ] || [ ! -f "$BIN_DIR/sherpa-onnx-c-api.dll" ]; then
        echo "--> Fetching sherpa-onnx Windows x64 DLLs from Go module cache (CPU runtime)..."
        go mod download github.com/k2-fsa/sherpa-onnx-go-windows 2>/dev/null || true
        local win_mod_dir
        win_mod_dir=$(go list -m -f '{{.Dir}}' github.com/k2-fsa/sherpa-onnx-go-windows 2>/dev/null || true)
        if [ -n "$win_mod_dir" ] && [ -d "$win_mod_dir/lib/x86_64-pc-windows-gnu" ]; then
            cp -f "$win_mod_dir/lib/x86_64-pc-windows-gnu/"*.dll "$BIN_DIR/"
            echo "✓ Copied Windows runtime DLLs from $win_mod_dir to $BIN_DIR"
        else
            echo "Warning: Could not locate sherpa-onnx-go-windows module cache."
        fi
    else
        echo "✓ Windows runtime DLLs present."
    fi
}

fetch_linux_libs() {
    echo "==> Verifying Linux runtime shared libraries in $BIN_DIR..."
    if [ ! -f "$BIN_DIR/libonnxruntime.so" ] || [ ! -f "$BIN_DIR/libsherpa-onnx-c-api.so" ]; then
        echo "--> Fetching sherpa-onnx Linux x64 shared libraries from Go module cache..."
        go mod download github.com/k2-fsa/sherpa-onnx-go-linux 2>/dev/null || true
        local linux_mod_dir
        linux_mod_dir=$(go list -m -f '{{.Dir}}' github.com/k2-fsa/sherpa-onnx-go-linux 2>/dev/null || true)
        if [ -n "$linux_mod_dir" ] && [ -d "$linux_mod_dir/lib/x86_64-unknown-linux-gnu" ]; then
            cp -f "$linux_mod_dir/lib/x86_64-unknown-linux-gnu/"*.so "$BIN_DIR/"
            echo "✓ Copied Linux shared libraries from $linux_mod_dir to $BIN_DIR"
        else
            echo "Warning: Could not locate sherpa-onnx-go-linux module cache."
        fi
    else
        echo "✓ Linux runtime shared libraries present."
    fi
}

fetch_mac_libs() {
    echo "==> Verifying macOS runtime shared libraries in $BIN_DIR..."
    if [ ! -f "$BIN_DIR/libonnxruntime.dylib" ] || [ ! -f "$BIN_DIR/libsherpa-onnx-c-api.dylib" ]; then
        echo "--> Fetching sherpa-onnx macOS shared libraries from Go module cache..."
        go mod download github.com/k2-fsa/sherpa-onnx-go-macos 2>/dev/null || true
        local mac_mod_dir
        mac_mod_dir=$(go list -m -f '{{.Dir}}' github.com/k2-fsa/sherpa-onnx-go-macos 2>/dev/null || true)
        local arch
        arch="$(uname -m)"
        local mac_subdir="aarch64-apple-darwin"
        if [ "$arch" = "x86_64" ]; then
            mac_subdir="x86_64-apple-darwin"
        fi
        if [ -n "$mac_mod_dir" ] && [ -d "$mac_mod_dir/lib/$mac_subdir" ]; then
            cp -f "$mac_mod_dir/lib/$mac_subdir/"*.dylib "$BIN_DIR/"
            echo "✓ Copied macOS ($mac_subdir) shared libraries from $mac_mod_dir to $BIN_DIR"
        else
            echo "Warning: Could not locate sherpa-onnx-go-macos module cache for $mac_subdir."
        fi
    else
        echo "✓ macOS runtime shared libraries present."
    fi
}

run_lint() {
    echo "==> Verifying code modernizations (go fix --diff)..."
    local diff_output
    local err_file="$BUILD_DIR/gofix.err"
    if ! diff_output=$(go fix --diff ./... 2>"$err_file"); then
        echo "Error: 'go fix --diff ./...' failed or found unfixed modernizations:"
        if [ -n "$diff_output" ]; then
            echo "$diff_output"
        fi
        cat "$err_file"
        rm -f "$err_file"
        exit 1
    fi
    rm -f "$err_file"
    if [ -n "$diff_output" ]; then
        echo "Error: Unfixed code modernization diffs found:"
        echo "$diff_output"
        echo "Run 'go fix ./...' to apply them."
        exit 1
    fi
    echo "✓ Code modernizations verified (0 diff)!"

    echo "==> Running golangci-lint-v2..."
    if ! command -v golangci-lint-v2 &>/dev/null; then
        echo "Error: golangci-lint-v2 not found in PATH"
        exit 1
    fi
    golangci-lint-v2 run ./...
    echo "✓ Lint passed (0 issues)!"
}

run_test_quiet() {
    local label="$1"
    shift
    local start_ts
    start_ts=$(date +%s)

    if [ "${1:-}" = "go" ] && [ "${2:-}" = "test" ] && command -v gotestsum &>/dev/null; then
        echo "==> ${label}..."
        gotestsum --format dots -- "${@:2}"
        local elapsed=$(( $(date +%s) - start_ts ))
        echo "✓ ${label} passed (${elapsed}s)"
        return 0
    fi

    if [ "${1:-}" = "go" ] && [ "${2:-}" = "test" ] && command -v python3 &>/dev/null; then
        echo "==> ${label}..."
        local rc=0
        set +e
        go test -json "${@:3}" 2>&1 | python3 -u -c '
import json, sys, collections

passed = skipped = failed = col = 0
outputs = collections.defaultdict(list)
non_json = []
failed_tests = []
failed_pkgs = set()
running = set()
build_failed = False

def emit(ch):
    global col
    sys.stdout.write(ch)
    col += 1
    if col >= 80:
        sys.stdout.write("\n")
        col = 0
    sys.stdout.flush()

for line in sys.stdin:
    raw = line.rstrip("\n")
    try:
        ev = json.loads(raw)
    except Exception:
        if raw.strip():
            non_json.append(raw)
        continue
    act = ev.get("Action")
    pkg = ev.get("Package") or ev.get("ImportPath") or ""
    test = ev.get("Test") or ""
    key = (pkg, test)
    if act == "run" and test:
        running.add(key)
    elif act in ("output", "build-output"):
        txt = ev.get("Output", "")
        if txt:
            outputs[key].append(txt)
    elif act == "pass" and test:
        running.discard(key)
        passed += 1
        emit(".")
    elif act == "skip" and test:
        running.discard(key)
        skipped += 1
        emit("s")
    elif act == "fail" and test:
        running.discard(key)
        failed += 1
        failed_tests.append(key)
        emit("F")
    elif act in ("fail", "build-fail") and not test:
        build_failed = True
        if pkg:
            failed_pkgs.add(pkg)
        if key not in failed_tests:
            failed_tests.append(key)

if build_failed:
    for rkey in sorted(running):
        if rkey[0] in failed_pkgs and rkey not in failed_tests:
            failed_tests.append(rkey)

if col > 0:
    sys.stdout.write("\n")

if failed > 0 or build_failed or non_json:
    for key in failed_tests:
        pkg, test = key
        hdr = f"{pkg} :: {test}" if test else (pkg or "build")
        print(f"\n--- FAIL: {hdr} ---")
        for out in outputs.get(key, []):
            sys.stdout.write(out)
    race_keys = [
        k for k, lines in outputs.items()
        if k not in failed_tests and any("DATA RACE" in line for line in lines)
    ]
    for key in race_keys:
        pkg, test = key
        hdr = f"{pkg} :: {test}" if test else (pkg or "build")
        print(f"\n--- RACE OUTPUT: {hdr} ---")
        for out in outputs.get(key, []):
            sys.stdout.write(out)
    if non_json:
        print("\n--- STDERR / OUTPUT ---")
        for l in non_json:
            print(l)
    print(f"\n✗ Failed: {failed} failed, {passed} passed, {skipped} skipped")
    sys.exit(1)

print(f"Summary: {passed} passed, {skipped} skipped")
'
        local pipe_status=("${PIPESTATUS[@]}")
        set -e
        local go_rc="${pipe_status[0]:-0}"
        local py_rc="${pipe_status[1]:-0}"
        local elapsed=$(( $(date +%s) - start_ts ))
        if [ "$go_rc" -ne 0 ] || [ "$py_rc" -ne 0 ]; then
            echo "✗ ${label} failed (${elapsed}s)"
            exit 1
        fi
        echo "✓ ${label} passed (${elapsed}s)"
        return 0
    fi

    local log_file="$BUILD_DIR/test_output.log"
    if ! "$@" >"$log_file" 2>&1; then
        echo "✗ ${label} failed:"
        cat "$log_file"
        rm -f "$log_file"
        exit 1
    fi
    local elapsed=$(( $(date +%s) - start_ts ))
    rm -f "$log_file"
    echo "✓ ${label} passed (${elapsed}s)"
}

run_parallel_group() {
    local -a pids=()
    local -a logs=()
    local idx=0
    while [ "$#" -gt 0 ]; do
        local label="$1"
        shift
        local cmd="$1"
        shift
        local log_file="$BUILD_DIR/test_job_${idx}.log"
        logs+=("$log_file")
        (
            set -euo pipefail
            eval "$cmd"
        ) >"$log_file" 2>&1 &
        pids+=("$!")
        idx=$((idx + 1))
    done

    local failed=0
    local i
    for i in "${!pids[@]}"; do
        if ! wait "${pids[$i]}"; then
            failed=1
        fi
        cat "${logs[$i]}"
        rm -f "${logs[$i]}"
    done
    if [ "$failed" -ne 0 ]; then
        exit 1
    fi
}

run_test_pkg() {
    local -a pkgs
    mapfile -t pkgs < <(go list ./... | grep -v '/internal/' || true)
    run_test_quiet 'Unit tests — pkg/cmd/examples (with race detector)' go test -race -timeout 360s -count=1 "${pkgs[@]}"
}

run_test_internal() {
    local -a pkgs
    mapfile -t pkgs < <(go list ./internal/... | grep -v '/internal/ui$' | grep -vE '/internal/pluginhost(/|$)' || true)
    run_test_quiet 'Unit tests — internal non-UI (with race detector)' go test -race -timeout 360s -count=1 "${pkgs[@]}"
}

run_test_pluginhost() {
    run_test_quiet 'Unit tests — pluginhost (with race detector)' go test -race -timeout 360s -count=1 ./internal/pluginhost/...
    run_test_quiet 'Plugin host race stress tests (-short -count=5)' go test -race -short -timeout 360s -count=5 ./internal/pluginhost/...
}

run_test_ui() {
    run_parallel_group \
        "ui-1" "run_test_quiet 'Unit tests — UI [A-H] (with race detector)' go test -race -timeout 360s -count=1 -run '^Test[A-H]' ./internal/ui" \
        "ui-2" "run_test_quiet 'Unit tests — UI [I-P] (with race detector)' go test -race -timeout 360s -count=1 -run '^Test[I-P]' ./internal/ui" \
        "ui-3" "run_test_quiet 'Unit tests — UI [^A-P] (with race detector)' go test -race -timeout 360s -count=1 -run '^Test[^A-P]' ./internal/ui"
}

run_test_stress() {
    run_parallel_group \
        "stress-core" "run_test_quiet 'Concurrent race stress tests (-short -count=5)' go test -race -short -timeout 360s -count=5 ./internal/app/... ./internal/ws/... ./internal/bot/... ./internal/eventlog/... ./pkg/queue/... ./pkg/platform/... ./pkg/audio/... ./pkg/stt/... ./pkg/tts/... ./pkg/translate/..." \
        "stress-ui" "run_test_quiet 'UI concurrency & shutdown race tests (-count=5)' go test -race -timeout 360s -count=5 -run 'Test.*(Race|Concurrent|CloseTimeout|QuitWatchdog)' ./internal/ui/..."
}

run_test() {
    local -a non_ui_pkgs
    mapfile -t non_ui_pkgs < <(go list ./... | grep -v '/internal/ui$' || true)

    if [ "${CI:-}" = "true" ]; then
        run_test_quiet 'Unit tests — non-UI (with race detector)' go test -race -timeout 360s -count=1 "${non_ui_pkgs[@]}"
        run_test_ui
    else
        run_parallel_group \
            "non-ui" "run_test_quiet 'Unit tests — non-UI (with race detector)' go test -race -timeout 360s -count=1 ${non_ui_pkgs[*]}" \
            "ui-1" "run_test_quiet 'Unit tests — UI [A-H] (with race detector)' go test -race -timeout 360s -count=1 -run '^Test[A-H]' ./internal/ui" \
            "ui-2" "run_test_quiet 'Unit tests — UI [I-P] (with race detector)' go test -race -timeout 360s -count=1 -run '^Test[I-P]' ./internal/ui" \
            "ui-3" "run_test_quiet 'Unit tests — UI [^A-P] (with race detector)' go test -race -timeout 360s -count=1 -run '^Test[^A-P]' ./internal/ui"
    fi

    run_parallel_group \
        "stress-core" "run_test_quiet 'Concurrent race stress tests (-short -count=5)' go test -race -short -timeout 360s -count=5 ./internal/app/... ./internal/ws/... ./internal/bot/... ./internal/eventlog/... ./pkg/queue/... ./pkg/platform/... ./pkg/audio/... ./pkg/stt/... ./pkg/tts/... ./pkg/translate/..." \
        "stress-plugin" "run_test_quiet 'Plugin host race stress tests (-short -count=5)' go test -race -short -timeout 360s -count=5 ./internal/pluginhost/..." \
        "stress-ui" "run_test_quiet 'UI concurrency & shutdown race tests (-count=5)' go test -race -timeout 360s -count=5 -run 'Test.*(Race|Concurrent|CloseTimeout|QuitWatchdog)' ./internal/ui/..."
}

run_screenshots() {
    echo "==> Generating isolated documentation screenshots into docs/screenshots/..."
    mkdir -p "$ROOT_DIR/docs/screenshots"
    go test -tags docshots -count=1 -run '^TestGenerateDocShots$' ./internal/ui
    local count
    count=$(find "$ROOT_DIR/docs/screenshots" -maxdepth 1 -name '*.png' | wc -l)
    echo "✓ Generated $count documentation screenshot(s) in $ROOT_DIR/docs/screenshots/"
}

run_blood_screenshots() {
    local blood_out="${BLOOD_DOCSHOTS_OUT_DIR:-$ROOT_DIR/blood/docs/screenshots}"
    local blood_db="${BLOOD_DB:-/tmp/tc-blood-docshots}"
    echo "==> Generating Blood headless documentation screenshots into $blood_out..."
    mkdir -p "$blood_out"
    (
        cd "$ROOT_DIR/blood"
        PATH="$HOME/.blood/bin:$PATH" blood --db "$blood_db" run tc-desktop -- --screenshot "$blood_out"
    )
    local count
    count=$(find "$blood_out" -maxdepth 1 -name '*.png' | wc -l)
    echo "✓ Generated $count Blood documentation screenshot(s) in $blood_out/"
}

generate_winres_syso() {
    local out_prefix="$1"
    local product_name="$2"
    local description="$3"
    local orig_filename="$4"
    local icon_path="${5:-$ROOT_DIR/assets/icon.png}"
    if [ ! -f "$icon_path" ]; then
        return 0
    fi
    local ver="${VERSION:-0.1.0}"
    ver="${ver#v}"
    local file_ver="${ver%%-*}"
    go tool go-winres simply \
        --arch amd64 \
        --out "$out_prefix" \
        --icon "$icon_path" \
        --manifest gui \
        --product-name "$product_name" \
        --file-description "$description" \
        --product-version "$ver" \
        --file-version "$file_ver" \
        --original-filename "$orig_filename"
}

clean_payload_dir() {
    local dir="$1"
    mkdir -p "$dir"
    find "$dir" -mindepth 1 ! -name 'placeholder.txt' -exec rm -rf {} + 2>/dev/null || true
    touch "$dir/placeholder.txt"
}

pack_payload() {
    local stage_dir="$1"
    local target_dir="$2"
    clean_payload_dir "$target_dir"
    go run github.com/mrpoundsign/appinstaller/cmd/packpayload \
        -src "$stage_dir" \
        -out "$target_dir/payload.tar.zst"
}

build_win() {
    fetch_dlls
    bash "$ROOT_DIR/scripts/build-whisper-vulkan.sh" win

    local payload_dir="$ROOT_DIR/cmd/launcher/payload"
    local inst_payload_dir="$ROOT_DIR/cmd/installer/payload"
    local launcher_stage="$BUILD_DIR/launcher_payload_stage_win"
    local inst_stage="$BUILD_DIR/installer_payload_stage_win"
    local core_syso="$ROOT_DIR/cmd/towncrier/rsrc_windows_amd64.syso"
    local launcher_syso="$ROOT_DIR/cmd/launcher/rsrc_windows_amd64.syso"
    local installer_syso="$ROOT_DIR/cmd/installer/rsrc_windows_amd64.syso"
    trap 'rm -rf "$BUILD_DIR/launcher_payload_stage_win" "$BUILD_DIR/installer_payload_stage_win"; clean_payload_dir "$ROOT_DIR/cmd/launcher/payload"; clean_payload_dir "$ROOT_DIR/cmd/installer/payload"; rm -f "$ROOT_DIR/cmd/towncrier/rsrc_windows_amd64.syso" "$ROOT_DIR/cmd/launcher/rsrc_windows_amd64.syso" "$ROOT_DIR/cmd/installer/rsrc_windows_amd64.syso"' RETURN

    echo "==> Generating Windows icon, DPI manifest, and version resources (.syso)..."
    generate_winres_syso "$ROOT_DIR/cmd/towncrier/rsrc" "TownCrier" "TownCrier Neural TTS & Stream Automation" "TownCrier.exe"
    generate_winres_syso "$ROOT_DIR/cmd/launcher/rsrc" "TownCrier" "TownCrier Portable Single-File Launcher" "TownCrier.exe"
    generate_winres_syso "$ROOT_DIR/cmd/installer/rsrc" "TownCrier Setup" "TownCrier Guided Setup Installer" "TownCrier-Setup.exe"

    echo "==> Building towncrier-core.exe v${VERSION} (CGO + MinGW)..."
    CC=x86_64-w64-mingw32-gcc CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="-H windowsgui -s -w -X github.com/mrpoundsign/TownCrier/internal/ui.AppVersion=v${VERSION} -extldflags '-static-libgcc'" \
        -o "$BIN_DIR/towncrier-core.exe" ./cmd/towncrier
    echo "✓ Built $BIN_DIR/towncrier-core.exe"

    echo "==> Packing compressed Windows payload for single-file launcher & setup installer..."
    rm -rf "$launcher_stage" "$inst_stage"
    mkdir -p "$launcher_stage" "$inst_stage"
    cp -f "$BIN_DIR/towncrier-core.exe" "$launcher_stage/"
    cp -f "$BIN_DIR/towncrier-whisper.exe" "$launcher_stage/"
    cp -f "$BIN_DIR/onnxruntime.dll" "$launcher_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-c-api.dll" "$launcher_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-cxx-api.dll" "$launcher_stage/"
    [ -f "$BIN_DIR/DirectML.dll" ] && cp -f "$BIN_DIR/DirectML.dll" "$launcher_stage/"
    pack_payload "$launcher_stage" "$payload_dir"
    rm -rf "$launcher_stage"

    cp -f "$BIN_DIR/towncrier-core.exe" "$inst_stage/"
    cp -f "$BIN_DIR/towncrier-whisper.exe" "$inst_stage/"
    cp -f "$BIN_DIR/onnxruntime.dll" "$inst_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-c-api.dll" "$inst_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-cxx-api.dll" "$inst_stage/"
    [ -f "$BIN_DIR/DirectML.dll" ] && cp -f "$BIN_DIR/DirectML.dll" "$inst_stage/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$inst_stage/"
    [ -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" ] && cp -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" "$inst_stage/"
    pack_payload "$inst_stage" "$inst_payload_dir"
    rm -rf "$inst_stage"

    echo "==> Building standalone TownCrier.exe v${VERSION}..."
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="-H windowsgui -s -w -X main.AppVersion=${VERSION}" \
        -o "$BIN_DIR/TownCrier.exe" ./cmd/launcher

    echo "==> Building Fyne GUI installer TownCrier-Setup.exe v${VERSION} (-tags nosherpa)..."
    CC=x86_64-w64-mingw32-gcc CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
        go build -tags nosherpa -trimpath -ldflags="-H windowsgui -s -w -X main.AppVersion=${VERSION} -extldflags '-static-libgcc'" \
        -o "$BIN_DIR/TownCrier-Setup.exe" ./cmd/installer

    if command -v x86_64-w64-mingw32-objdump &>/dev/null; then
        echo "==> Verifying TownCrier-Setup.exe DLL Dependencies..."
        x86_64-w64-mingw32-objdump -p "$BIN_DIR/TownCrier-Setup.exe" | grep "DLL Name"
    fi

    # Clean staged payload and temporary .syso from source tree
    clean_payload_dir "$payload_dir"
    clean_payload_dir "$inst_payload_dir"
    rm -f "$core_syso" "$launcher_syso" "$installer_syso"
    trap - RETURN

    echo "✓ Successfully built standalone single-file $BIN_DIR/TownCrier.exe and $BIN_DIR/TownCrier-Setup.exe"
}

build_linux() {
    fetch_linux_libs
    bash "$ROOT_DIR/scripts/build-whisper-vulkan.sh" linux

    echo "==> Building towncrier-core v${VERSION} (Linux amd64 CGO)..."
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
        go build -trimpath -ldflags="-s -w -X github.com/mrpoundsign/TownCrier/internal/ui.AppVersion=v${VERSION} -extldflags '-Wl,-rpath,\$ORIGIN'" \
        -o "$BIN_DIR/towncrier-core" ./cmd/towncrier
    echo "✓ Built $BIN_DIR/towncrier-core"

    echo "==> Packing compressed Linux payload for single-file launcher..."
    local payload_dir="$ROOT_DIR/cmd/launcher/payload"
    local stage_dir="$BUILD_DIR/launcher_payload_stage_linux"
    trap 'rm -rf "$BUILD_DIR/launcher_payload_stage_linux"; clean_payload_dir "$ROOT_DIR/cmd/launcher/payload"' RETURN
    rm -rf "$stage_dir"
    mkdir -p "$stage_dir"
    cp -f "$BIN_DIR/towncrier-core" "$stage_dir/"
    cp -f "$BIN_DIR/towncrier-whisper" "$stage_dir/"
    cp -f "$BIN_DIR/libonnxruntime.so" "$stage_dir/"
    cp -f "$BIN_DIR/libsherpa-onnx-c-api.so" "$stage_dir/"
    cp -f "$BIN_DIR/libsherpa-onnx-cxx-api.so" "$stage_dir/"
    pack_payload "$stage_dir" "$payload_dir"
    rm -rf "$stage_dir"

    echo "==> Building standalone towncrier v${VERSION} (Linux amd64)..."
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -trimpath -ldflags="-s -w -X main.AppVersion=${VERSION}" \
        -o "$BIN_DIR/towncrier" ./cmd/launcher
    chmod +x "$BIN_DIR/towncrier"

    clean_payload_dir "$payload_dir"
    trap - RETURN

    echo "✓ Successfully built standalone single-file $BIN_DIR/towncrier"
}

build_mac() {
    fetch_mac_libs
    bash "$ROOT_DIR/scripts/build-whisper-vulkan.sh" mac

    local arch
    arch="$(uname -m)"
    local goarch="arm64"
    if [ "$arch" = "x86_64" ]; then
        goarch="amd64"
    fi

    echo "==> Building towncrier-core v${VERSION} (macOS ${goarch} CGO)..."
    CGO_ENABLED=1 GOOS=darwin GOARCH=${goarch} \
        go build -trimpath -ldflags="-s -w -X github.com/mrpoundsign/TownCrier/internal/ui.AppVersion=v${VERSION} -extldflags '-Wl,-rpath,@executable_path'" \
        -o "$BIN_DIR/towncrier-core" ./cmd/towncrier
    echo "✓ Built $BIN_DIR/towncrier-core"

    echo "==> Packing compressed macOS payload for single-file launcher..."
    local payload_dir="$ROOT_DIR/cmd/launcher/payload"
    local stage_dir="$BUILD_DIR/launcher_payload_stage_mac"
    trap 'rm -rf "$BUILD_DIR/launcher_payload_stage_mac"; clean_payload_dir "$ROOT_DIR/cmd/launcher/payload"' RETURN
    rm -rf "$stage_dir"
    mkdir -p "$stage_dir"
    cp -f "$BIN_DIR/towncrier-core" "$stage_dir/"
    cp -f "$BIN_DIR/towncrier-whisper" "$stage_dir/"
    cp -f "$BIN_DIR/libonnxruntime.dylib" "$stage_dir/"
    cp -f "$BIN_DIR/libsherpa-onnx-c-api.dylib" "$stage_dir/"
    cp -f "$BIN_DIR/libsherpa-onnx-cxx-api.dylib" "$stage_dir/"
    pack_payload "$stage_dir" "$payload_dir"
    rm -rf "$stage_dir"

    echo "==> Building standalone towncrier v${VERSION} (macOS ${goarch})..."
    CGO_ENABLED=0 GOOS=darwin GOARCH=${goarch} \
        go build -trimpath -ldflags="-s -w -X main.AppVersion=${VERSION}" \
        -o "$BIN_DIR/towncrier" ./cmd/launcher
    chmod +x "$BIN_DIR/towncrier"

    clean_payload_dir "$payload_dir"
    trap - RETURN

    echo "✓ Successfully built standalone single-file $BIN_DIR/towncrier"
}

package_mac() {
    if [ ! -f "$BIN_DIR/towncrier" ]; then
        build_mac
    fi

    local arch
    arch="$(uname -m)"
    local pkg_arch="arm64"
    if [ "$arch" = "x86_64" ]; then
        pkg_arch="amd64"
    fi

    local tar_file="$DIST_DIR/TownCrier-v${VERSION}-darwin-${pkg_arch}.tar.gz"
    echo "==> Packaging macOS (${pkg_arch}) TownCrier.app bundle into $tar_file..."
    rm -f "$tar_file"

    local staging="$BUILD_DIR/package_staging_mac"
    local app_dir="$staging/TownCrier.app"
    rm -rf "$staging"
    mkdir -p "$app_dir/Contents/MacOS" "$app_dir/Contents/Resources"

    cp "$BIN_DIR/towncrier" "$app_dir/Contents/MacOS/TownCrier"
    chmod +x "$app_dir/Contents/MacOS/TownCrier"

    # Convert assets/icon.png into icon.icns if sips + iconutil are available on macOS
    if [ -f "$ROOT_DIR/assets/icon.png" ] && command -v sips &>/dev/null && command -v iconutil &>/dev/null; then
        local iconset="$BUILD_DIR/TownCrier.iconset"
        rm -rf "$iconset"
        mkdir -p "$iconset"
        sips -z 16 16     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_16x16.png" >/dev/null 2>&1 || true
        sips -z 32 32     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_16x16@2x.png" >/dev/null 2>&1 || true
        sips -z 32 32     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_32x32.png" >/dev/null 2>&1 || true
        sips -z 64 64     "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_32x32@2x.png" >/dev/null 2>&1 || true
        sips -z 128 128   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_128x128.png" >/dev/null 2>&1 || true
        sips -z 256 256   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_128x128@2x.png" >/dev/null 2>&1 || true
        sips -z 256 256   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_256x256.png" >/dev/null 2>&1 || true
        sips -z 512 512   "$ROOT_DIR/assets/icon.png" --out "$iconset/icon_256x256@2x.png" >/dev/null 2>&1 || true
        iconutil -c icns "$iconset" -o "$app_dir/Contents/Resources/icon.icns" >/dev/null 2>&1 || true
        rm -rf "$iconset"
    elif [ -f "$ROOT_DIR/assets/icon.png" ]; then
        cp "$ROOT_DIR/assets/icon.png" "$app_dir/Contents/Resources/icon.png"
    fi

    cat > "$app_dir/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleName</key>
    <string>TownCrier</string>
    <key>CFBundleDisplayName</key>
    <string>TownCrier</string>
    <key>CFBundleIdentifier</key>
    <string>com.github.mrpoundsign.towncrier</string>
    <key>CFBundleVersion</key>
    <string>${VERSION}</string>
    <key>CFBundleShortVersionString</key>
    <string>${VERSION}</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleExecutable</key>
    <string>TownCrier</string>
    <key>CFBundleIconFile</key>
    <string>icon.icns</string>
    <key>NSHighResolutionCapable</key>
    <true/>
    <key>LSMinimumSystemVersion</key>
    <string>12.0</string>
</dict>
</plist>
EOF

    if command -v codesign &>/dev/null; then
        codesign --force --deep --sign - "$app_dir" 2>/dev/null || true
    fi

    [ -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" ] && cp "$ROOT_DIR/THIRDPARTY_NOTICES.md" "$staging/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp "$ROOT_DIR/LICENSE" "$staging/"
    [ -f "$ROOT_DIR/FyneApp.toml" ] && cp "$ROOT_DIR/FyneApp.toml" "$staging/"
    (cd "$staging" && tar -czf "$tar_file" .)
    rm -rf "$staging"
    echo "✓ Successfully packaged $tar_file"
}

package_dist() {
    if [ ! -f "$BIN_DIR/TownCrier.exe" ]; then
        build_win
    fi
    if [ ! -f "$BIN_DIR/towncrier" ]; then
        build_linux
    fi

    local zip_file="$DIST_DIR/TownCrier-v${VERSION}-windows-amd64.zip"
    echo "==> Packaging Windows distribution into $zip_file..."
    rm -f "$zip_file"

    local staging="$BUILD_DIR/package_staging"
    rm -rf "$staging"
    mkdir -p "$staging"

    cp "$BIN_DIR/TownCrier.exe" "$staging/"
    [ -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" ] && cp "$ROOT_DIR/THIRDPARTY_NOTICES.md" "$staging/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp "$ROOT_DIR/LICENSE" "$staging/"
    [ -f "$ROOT_DIR/FyneApp.toml" ] && cp "$ROOT_DIR/FyneApp.toml" "$staging/"

    if command -v zip &>/dev/null; then
        (cd "$staging" && zip -q -r "$zip_file" .)
    else
        python3 -c "
import os, zipfile
with zipfile.ZipFile('$zip_file', 'w', zipfile.ZIP_DEFLATED) as zf:
    for root, _, files in os.walk('$staging'):
        for file in files:
            p = os.path.join(root, file)
            zf.write(p, os.path.relpath(p, '$staging'))
"
    fi
    rm -rf "$staging"
    echo "✓ Successfully packaged $zip_file"

    if [ -f "$BIN_DIR/TownCrier-Setup.exe" ]; then
        local setup_file="$DIST_DIR/TownCrier-v${VERSION}-windows-amd64-setup.exe"
        cp -f "$BIN_DIR/TownCrier-Setup.exe" "$setup_file"
        echo "✓ Successfully packaged $setup_file"
    fi

    local tar_file="$DIST_DIR/TownCrier-v${VERSION}-linux-amd64.tar.gz"
    echo "==> Packaging Linux distribution into $tar_file..."
    rm -f "$tar_file"
    mkdir -p "$staging"
    cp "$BIN_DIR/towncrier" "$staging/"
    chmod +x "$staging/towncrier"
    [ -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" ] && cp "$ROOT_DIR/THIRDPARTY_NOTICES.md" "$staging/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp "$ROOT_DIR/LICENSE" "$staging/"
    [ -f "$ROOT_DIR/FyneApp.toml" ] && cp "$ROOT_DIR/FyneApp.toml" "$staging/"
    (cd "$staging" && tar -czf "$tar_file" .)
    rm -rf "$staging"
    echo "✓ Successfully packaged $tar_file"

    if [ -f "$BIN_DIR/TownCrier-Worker.exe" ]; then
        local worker_zip="$DIST_DIR/TownCrier-Worker-v${VERSION}-windows-amd64.zip"
        echo "==> Packaging TownCrier Worker Windows portable distribution into $worker_zip..."
        rm -f "$worker_zip"
        mkdir -p "$staging"
        cp "$BIN_DIR/TownCrier-Worker.exe" "$staging/"
        [ -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" ] && cp -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" "$staging/"
        [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$staging/"
        if command -v zip &>/dev/null; then
            (cd "$staging" && zip -q -r "$worker_zip" .)
        else
            python3 -c "
import os, zipfile
with zipfile.ZipFile('$worker_zip', 'w', zipfile.ZIP_DEFLATED) as zf:
    for root, _, files in os.walk('$staging'):
        for file in files:
            p = os.path.join(root, file)
            zf.write(p, os.path.relpath(p, '$staging'))
"
        fi
        rm -rf "$staging"
        echo "✓ Successfully packaged $worker_zip"
    fi

    if [ -f "$BIN_DIR/TownCrier-Worker-Setup.exe" ]; then
        local worker_setup="$DIST_DIR/TownCrier-Worker-v${VERSION}-windows-amd64-setup.exe"
        cp -f "$BIN_DIR/TownCrier-Worker-Setup.exe" "$worker_setup"
        echo "✓ Successfully packaged $worker_setup"
    fi
}

build_worker() {
    fetch_linux_libs
    echo "==> Building towncrier-worker (Linux headless remote processing server v${VERSION})..."
    local norm_ver="${VERSION#v}"
    CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
        go build -trimpath \
        -ldflags="-s -w -X main.AppVersion=${norm_ver} -extldflags '-Wl,-rpath,\$ORIGIN'" \
        -o "$BIN_DIR/towncrier-worker" ./cmd/towncrier-worker
    echo "✓ Built $BIN_DIR/towncrier-worker"
}

build_worker_win() {
    fetch_dlls
    bash "$ROOT_DIR/scripts/build-whisper-vulkan.sh" win

    local norm_ver="${VERSION#v}"
    local payload_dir="$ROOT_DIR/cmd/worker-launcher/payload"
    local inst_payload_dir="$ROOT_DIR/cmd/worker-installer/payload"
    local launcher_stage="$BUILD_DIR/worker_launcher_payload_stage_win"
    local inst_stage="$BUILD_DIR/worker_installer_payload_stage_win"
    local core_syso="$ROOT_DIR/cmd/towncrier-worker-gui/rsrc_windows_amd64.syso"
    local launcher_syso="$ROOT_DIR/cmd/worker-launcher/rsrc_windows_amd64.syso"
    local installer_syso="$ROOT_DIR/cmd/worker-installer/rsrc_windows_amd64.syso"
    trap 'rm -rf "$BUILD_DIR/worker_launcher_payload_stage_win" "$BUILD_DIR/worker_installer_payload_stage_win"; clean_payload_dir "$ROOT_DIR/cmd/worker-launcher/payload"; clean_payload_dir "$ROOT_DIR/cmd/worker-installer/payload"; rm -f "$ROOT_DIR/cmd/towncrier-worker-gui/rsrc_windows_amd64.syso" "$ROOT_DIR/cmd/worker-launcher/rsrc_windows_amd64.syso" "$ROOT_DIR/cmd/worker-installer/rsrc_windows_amd64.syso"' RETURN

    echo "==> Generating Windows icon, DPI manifest, and version resources (.syso) for TownCrier Worker..."
    generate_winres_syso "$ROOT_DIR/cmd/towncrier-worker-gui/rsrc" "TownCrier Worker" "TownCrier LAN Processing Worker" "TownCrier-Worker.exe" "$ROOT_DIR/assets/worker-icon.png"
    generate_winres_syso "$ROOT_DIR/cmd/worker-launcher/rsrc" "TownCrier Worker" "TownCrier Worker Portable Single-File Launcher" "TownCrier-Worker.exe" "$ROOT_DIR/assets/worker-icon.png"
    generate_winres_syso "$ROOT_DIR/cmd/worker-installer/rsrc" "TownCrier Worker Setup" "TownCrier Worker Guided Setup Installer" "TownCrier-Worker-Setup.exe" "$ROOT_DIR/assets/worker-icon.png"

    echo "==> Building towncrier-worker-core.exe v${norm_ver} (CGO + MinGW)..."
    CC=x86_64-w64-mingw32-gcc CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="-H windowsgui -s -w -X main.AppVersion=v${norm_ver} -extldflags '-static-libgcc'" \
        -o "$BIN_DIR/towncrier-worker-core.exe" ./cmd/towncrier-worker-gui
    echo "✓ Built $BIN_DIR/towncrier-worker-core.exe"

    echo "==> Packing compressed Windows payload for TownCrier-Worker launcher & setup installer..."
    rm -rf "$launcher_stage" "$inst_stage"
    mkdir -p "$launcher_stage" "$inst_stage"
    cp -f "$BIN_DIR/towncrier-worker-core.exe" "$launcher_stage/"
    cp -f "$BIN_DIR/towncrier-whisper.exe" "$launcher_stage/"
    cp -f "$BIN_DIR/onnxruntime.dll" "$launcher_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-c-api.dll" "$launcher_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-cxx-api.dll" "$launcher_stage/"
    [ -f "$BIN_DIR/DirectML.dll" ] && cp -f "$BIN_DIR/DirectML.dll" "$launcher_stage/"
    pack_payload "$launcher_stage" "$payload_dir"
    rm -rf "$launcher_stage"

    cp -f "$BIN_DIR/towncrier-worker-core.exe" "$inst_stage/"
    cp -f "$BIN_DIR/towncrier-whisper.exe" "$inst_stage/"
    cp -f "$BIN_DIR/onnxruntime.dll" "$inst_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-c-api.dll" "$inst_stage/"
    cp -f "$BIN_DIR/sherpa-onnx-cxx-api.dll" "$inst_stage/"
    [ -f "$BIN_DIR/DirectML.dll" ] && cp -f "$BIN_DIR/DirectML.dll" "$inst_stage/"
    [ -f "$ROOT_DIR/LICENSE" ] && cp -f "$ROOT_DIR/LICENSE" "$inst_stage/"
    [ -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" ] && cp -f "$ROOT_DIR/THIRDPARTY_NOTICES.md" "$inst_stage/"
    pack_payload "$inst_stage" "$inst_payload_dir"
    rm -rf "$inst_stage"

    echo "==> Building standalone TownCrier-Worker.exe v${norm_ver}..."
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="-H windowsgui -s -w -X main.AppVersion=${norm_ver}" \
        -o "$BIN_DIR/TownCrier-Worker.exe" ./cmd/worker-launcher

    echo "==> Building Fyne GUI installer TownCrier-Worker-Setup.exe v${norm_ver} (-tags nosherpa)..."
    CC=x86_64-w64-mingw32-gcc CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
        go build -tags nosherpa -trimpath -ldflags="-H windowsgui -s -w -X main.AppVersion=${norm_ver} -extldflags '-static-libgcc'" \
        -o "$BIN_DIR/TownCrier-Worker-Setup.exe" ./cmd/worker-installer

    if command -v x86_64-w64-mingw32-objdump &>/dev/null; then
        echo "==> Verifying TownCrier-Worker-Setup.exe DLL Dependencies..."
        x86_64-w64-mingw32-objdump -p "$BIN_DIR/TownCrier-Worker-Setup.exe" | grep "DLL Name"
    fi

    clean_payload_dir "$payload_dir"
    clean_payload_dir "$inst_payload_dir"
    rm -f "$core_syso" "$launcher_syso" "$installer_syso"
    trap - RETURN

    echo "✓ Successfully built standalone single-file $BIN_DIR/TownCrier-Worker.exe and $BIN_DIR/TownCrier-Worker-Setup.exe"
}

build_worker_win_cuda() {
    bash "$ROOT_DIR/scripts/build-whisper-vulkan.sh" win

    local norm_ver="${VERSION#v}"
    local cuda_cache="$SHARED_CACHE_DIR/win-cuda"
    local out_dir="$BIN_DIR/worker-cuda"
    local dll_stage="$cuda_cache/dlls"
    mkdir -p "$cuda_cache" "$dll_stage" "$out_dir"

    fetch_verified_cuda_asset() {
        local url="$1"
        local sha="$2"
        local fname="$3"
        local dst="$cuda_cache/$fname"
        if [ -f "$dst" ]; then
            local got
            got="$(sha256sum "$dst" | awk '{print $1}')"
            if [ "$got" = "$sha" ]; then
                echo "✓ Cached $fname (SHA-256 verified)"
                return 0
            fi
            rm -f "$dst"
        fi
        echo "--> Downloading $fname..."
        curl -fL --retry 3 -o "$dst.tmp" "$url"
        local got
        got="$(sha256sum "$dst.tmp" | awk '{print $1}')"
        if [ "$got" != "$sha" ]; then
            rm -f "$dst.tmp"
            echo "Error: SHA-256 mismatch for $fname (got $got, want $sha)"
            exit 1
        fi
        mv -f "$dst.tmp" "$dst"
    }

    fetch_verified_cuda_asset \
        "https://github.com/k2-fsa/sherpa-onnx/releases/download/v1.13.8/sherpa-onnx-v1.13.8-cuda-12.x-cudnn-9.x-onnxruntime1.28.2-win-x64-cuda.tar.bz2" \
        "066c5b54dbafaa1388001a9c9837ac1374dbba6d6678f193ca06aa0d8e94d8c3" \
        "sherpa-onnx-v1.13.8-cuda-12.x-cudnn-9.x-onnxruntime1.28.2-win-x64-cuda.tar.bz2"

    fetch_verified_cuda_asset \
        "https://files.pythonhosted.org/packages/59/df/e7c3a360be4f7b93cee39271b792669baeb3846c58a4df6dfcf187a7ffab/nvidia_cuda_runtime_cu12-12.9.79-py3-none-win_amd64.whl" \
        "8e018af8fa02363876860388bd10ccb89eb9ab8fb0aa749aaf58430a9f7c4891" \
        "nvidia_cuda_runtime_cu12-12.9.79-py3-none-win_amd64.whl"

    fetch_verified_cuda_asset \
        "https://files.pythonhosted.org/packages/20/e2/fc9a0e985249d873150276d5afb02e39a66817fedbf1a385724393e505ed/nvidia_cublas_cu12-12.9.2.10-py3-none-win_amd64.whl" \
        "623f43027d40d44ceadf0043f002bd25cf353e8f13ce90b9a87057019f560661" \
        "nvidia_cublas_cu12-12.9.2.10-py3-none-win_amd64.whl"

    fetch_verified_cuda_asset \
        "https://files.pythonhosted.org/packages/20/ee/29955203338515b940bd4f60ffdbc073428f25ef9bfbce44c9a066aedc5c/nvidia_cufft_cu12-11.4.1.4-py3-none-win_amd64.whl" \
        "8e5bfaac795e93f80611f807d42844e8e27e340e0cde270dcb6c65386d795b80" \
        "nvidia_cufft_cu12-11.4.1.4-py3-none-win_amd64.whl"

    fetch_verified_cuda_asset \
        "https://files.pythonhosted.org/packages/3e/fe/ed733d2337cdde5af83f6520778c90d5fe6bd5e5cbca16e368e8392ae5f8/nvidia_cudnn_cu12-9.29.0.40-py3-none-win_amd64.whl" \
        "69e3b98a4307d9981cdb9503e252a9c7d1d760ded838b5728db98b714ba97088" \
        "nvidia_cudnn_cu12-9.29.0.40-py3-none-win_amd64.whl"

    fetch_verified_cuda_asset \
        "https://files.pythonhosted.org/packages/52/de/823919be3b9d0ccbf1f784035423c5f18f4267fb0123558d58b813c6ec86/nvidia_cuda_nvrtc_cu12-12.9.86-py3-none-win_amd64.whl" \
        "72972ebdcf504d69462d3bcd67e7b81edd25d0fb85a2c46d3ea3517666636349" \
        "nvidia_cuda_nvrtc_cu12-12.9.86-py3-none-win_amd64.whl"

    if [ ! -f "$dll_stage/onnxruntime_providers_cuda.dll" ] || [ ! -f "$dll_stage/cudnn64_9.dll" ]; then
        echo "==> Extracting sherpa-onnx CUDA + NVIDIA CUDA 12/cuDNN 9 DLLs..."
        python3 - "$cuda_cache" "$dll_stage" <<'PYEOF'
import os, sys, tarfile, zipfile, shutil

cache_dir, out_dir = sys.argv[1], sys.argv[2]
prefixes = ("sherpa-onnx-", "onnxruntime", "cudart", "cublas", "cufft", "cudnn", "nvrtc", "zlibwapi")

def allowed(name):
    base = os.path.basename(name.replace("\\", "/"))
    low = base.lower()
    return base and low.endswith(".dll") and low.startswith(prefixes), base

tbz = os.path.join(cache_dir, "sherpa-onnx-v1.13.8-cuda-12.x-cudnn-9.x-onnxruntime1.28.2-win-x64-cuda.tar.bz2")
with tarfile.open(tbz, "r:bz2") as tf:
    for m in tf.getmembers():
        if not m.isfile():
            continue
        ok, base = allowed(m.name)
        if not ok:
            continue
        with tf.extractfile(m) as src, open(os.path.join(out_dir, base), "wb") as dst:
            shutil.copyfileobj(src, dst)

for fn in os.listdir(cache_dir):
    if not fn.endswith(".whl"):
        continue
    with zipfile.ZipFile(os.path.join(cache_dir, fn)) as zf:
        for info in zf.infolist():
            if info.is_dir():
                continue
            ok, base = allowed(info.filename)
            if not ok:
                continue
            with zf.open(info) as src, open(os.path.join(out_dir, base), "wb") as dst:
                shutil.copyfileobj(src, dst)
PYEOF
    fi

    local core_syso="$ROOT_DIR/cmd/towncrier-worker-gui/rsrc_windows_amd64.syso"
    trap 'rm -f "$ROOT_DIR/cmd/towncrier-worker-gui/rsrc_windows_amd64.syso"' RETURN
    generate_winres_syso "$ROOT_DIR/cmd/towncrier-worker-gui/rsrc" "TownCrier Worker (CUDA)" "TownCrier LAN Processing Worker (NVIDIA CUDA 12)" "TownCrier-Worker.exe" "$ROOT_DIR/assets/worker-icon.png"

    echo "==> Building CUDA-enabled Windows worker into $out_dir/TownCrier-Worker.exe..."
    CC=x86_64-w64-mingw32-gcc CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="-H windowsgui -s -w -X main.AppVersion=v${norm_ver} -extldflags '-static-libgcc'" \
        -o "$out_dir/TownCrier-Worker.exe" ./cmd/towncrier-worker-gui

    cp -f "$BIN_DIR/towncrier-whisper.exe" "$out_dir/"
    cp -f "$dll_stage/"*.dll "$out_dir/"
    chmod +x "$out_dir/TownCrier-Worker.exe" "$out_dir/towncrier-whisper.exe" 2>/dev/null || true

    rm -f "$core_syso"
    trap - RETURN
    echo "✓ Ready to run Windows CUDA worker at $out_dir/TownCrier-Worker.exe"
}

run_proto() {
    echo "==> Generating Protobuf Go bindings..."
    if ! command -v protoc &>/dev/null; then
        echo "Error: protoc not found in PATH"
        exit 1
    fi
    if ! command -v protoc-gen-go &>/dev/null; then
        echo "Error: protoc-gen-go not found in PATH"
        exit 1
    fi
    mkdir -p "$ROOT_DIR/internal/ws/controlv1" "$ROOT_DIR/pkg/pluginv1"
    protoc -I "$ROOT_DIR/proto" \
        --go_out="$ROOT_DIR" --go_opt=module=github.com/mrpoundsign/TownCrier \
        "$ROOT_DIR/proto/control/v1/"*.proto \
        "$ROOT_DIR/proto/plugin/v1/"*.proto
    echo "✓ Protobuf bindings generated!"
}

clean() {
    echo "==> Cleaning build artifacts..."
    rm -rf "$BUILD_DIR" "$DIST_DIR"
    echo "✓ Clean complete."
}

case "$TARGET" in
    all)
        run_lint
        run_test
        build_win
        build_linux
        package_dist
        ;;
    win)
        build_win
        ;;
    linux)
        build_linux
        ;;
    worker)
        build_worker
        ;;
    worker-win)
        build_worker_win
        ;;
    worker-win-cuda)
        build_worker_win_cuda
        ;;
    mac|osx)
        build_mac
        ;;
    lint)
        run_lint
        ;;
    test)
        run_test
        ;;
    test-pkg)
        run_test_pkg
        ;;
    test-internal)
        run_test_internal
        ;;
    test-pluginhost)
        run_test_pluginhost
        ;;
    test-ui)
        run_test_ui
        ;;
    test-stress)
        run_test_stress
        ;;
    screenshots)
        run_screenshots
        ;;
    blood-screenshots)
        run_blood_screenshots
        ;;
    proto)
        run_proto
        ;;
    package)
        package_dist
        ;;
    package-mac)
        package_mac
        ;;
    fetch-dlls)
        fetch_dlls
        ;;
    clean)
        clean
        ;;
    *)
        echo "Unknown target: $TARGET"
        echo "Valid targets: all, win, linux, worker, worker-win, worker-win-cuda, mac, lint, test, test-pkg, test-internal, test-pluginhost, test-ui, test-stress, screenshots, blood-screenshots, proto, package, package-mac, fetch-dlls, clean"
        exit 1
        ;;
esac
