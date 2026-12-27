# Builds the zero-external-DLL Windows native D3D12/DirectWrite TownCrier-blood.exe.
# Prerequisites on Windows:
#   - Blood v0.0.25 installed (install.ps1 from https://github.com/anomalyco/blood/releases)
#   - Visual Studio Build Tools (C++ desktop workload + Windows 10/11 SDK) + Clang 16+ / lld-link
$ErrorActionPreference = "Stop"

$RootDir = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$BloodDir = Join-Path $RootDir "blood"
$OutBin = Join-Path $RootDir "build\bin\TownCrier-blood.exe"
$StageDir = "C:\Users\mrpou\Documents\Projects\Builds\TownCrier\rewrite_towncrier_blood"

New-Item -ItemType Directory -Force -Path (Split-Path $OutBin) | Out-Null

Push-Location $BloodDir
try {
    Write-Host "==> Building TownCrier-blood.exe (Windows D3D12 + DirectWrite)..."
    blood build --release tc_desktop.main -o $OutBin
} finally {
    Pop-Location
}

New-Item -ItemType Directory -Force -Path $StageDir | Out-Null
Copy-Item -Force $OutBin (Join-Path $StageDir "TownCrier-blood.exe")

Write-Host "Built:  $OutBin"
Write-Host "Staged: $(Join-Path $StageDir 'TownCrier-blood.exe')"
Write-Host "Run it with: & '$OutBin'"
