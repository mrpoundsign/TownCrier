# Builds the native Windows D3D12/DirectWrite TownCrier-blood.exe.
# Prerequisites on Windows:
#   - Blood v0.0.26 installed (install.ps1 from https://github.com/anomalyco/blood/releases)
#   - Visual Studio Build Tools (C++ desktop workload + Windows 10/11 SDK) + LLVM/Clang 16+
$ErrorActionPreference = "Stop"

$RootDir = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$BloodDir = Join-Path $RootDir "blood"
$OutBin = Join-Path $RootDir "build\bin\TownCrier-blood.exe"
$StageDir = "C:\Users\mrpou\Documents\Projects\Builds\TownCrier\rewrite_towncrier_blood"
$SrcMirror = Join-Path $StageDir "_src"

New-Item -ItemType Directory -Force -Path (Split-Path $OutBin) | Out-Null
New-Item -ItemType Directory -Force -Path $StageDir | Out-Null

# Keep Linux and Windows .blood/ caches separate by building from a clean NTFS mirror.
if (Get-Command robocopy -ErrorAction SilentlyContinue) {
    robocopy $BloodDir $SrcMirror /MIR /XD .blood target /NFL /NDL /NJH /NJS /NC /NS | Out-Null
    if ($LASTEXITCODE -ge 8) { throw "robocopy failed with exit code $LASTEXITCODE" }
} else {
    $SrcMirror = $BloodDir
}

Push-Location $SrcMirror
try {
    Write-Host "==> Fetching verified Blood dependencies..."
    blood pkg fetch
    Write-Host "==> Building TownCrier-blood.exe (Windows D3D12 + DirectWrite + winmm)..."
    blood build --release tc-desktop -o (Join-Path $StageDir "TownCrier-blood.exe")
} finally {
    Pop-Location
}

Copy-Item -Force (Join-Path $StageDir "TownCrier-blood.exe") $OutBin

# Copy optional local DirectML / sherpa-onnx runtime DLLs if present next to build/bin.
Get-ChildItem (Join-Path $RootDir "build\bin") -Filter "*.dll" -ErrorAction SilentlyContinue | ForEach-Object {
    Copy-Item -Force $_.FullName (Join-Path $StageDir $_.Name)
}

Write-Host "Built:  $OutBin"
Write-Host "Staged: $(Join-Path $StageDir 'TownCrier-blood.exe')"
Write-Host "Run it with: & '$(Join-Path $StageDir 'TownCrier-blood.exe')'"
