# Builds the native Windows D3D12/DirectWrite TownCrier-blood.exe.
# Prerequisites on Windows:
#   - Blood v0.0.28 installed (install.ps1 from https://github.com/anomalyco/blood/releases)
#   - Visual Studio Build Tools (C++ desktop workload + Windows 10/11 SDK) + LLVM/Clang 16+
$ErrorActionPreference = "Stop"

$BloodBin = $null
$BloodCmd = Get-Command blood -ErrorAction SilentlyContinue
if ($BloodCmd) {
    $BloodBin = $BloodCmd.Source
} else {
    $Candidates = @(
        (Join-Path $env:LOCALAPPDATA "Programs\Blood\bin\blood.exe"),
        (Join-Path $env:USERPROFILE ".blood\bin\blood.exe")
    )
    foreach ($Candidate in $Candidates) {
        if (Test-Path $Candidate) {
            $BloodBin = $Candidate
            break
        }
    }
}
if (-not $BloodBin) {
    throw "blood.exe not found on PATH or in standard Blood install directories."
}

$RootDir = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot "..\.."))
$BloodDir = Join-Path $RootDir "blood"
$OutBin = Join-Path $RootDir "build\bin\TownCrier-blood.exe"
$WorktreeName = Split-Path -Leaf $RootDir
if (-not $WorktreeName -or $WorktreeName -eq "." -or $WorktreeName -eq "..") {
    throw "Could not determine worktree name from RootDir: $RootDir"
}
$StageDir = Join-Path "C:\Users\mrpou\Documents\Projects\Builds\TownCrier" $WorktreeName
$SrcMirror = Join-Path $StageDir "_src\blood"
Write-Host "==> Worktree: $WorktreeName | StageDir: $StageDir"

New-Item -ItemType Directory -Force -Path (Split-Path $OutBin) | Out-Null
New-Item -ItemType Directory -Force -Path $StageDir | Out-Null
New-Item -ItemType Directory -Force -Path $SrcMirror | Out-Null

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
    & $BloodBin pkg fetch
    if ($LASTEXITCODE -ne 0) { throw "blood pkg fetch failed with exit code $LASTEXITCODE" }
    Write-Host "==> Loading Blood workspace store..."
    & $BloodBin load .
    if ($LASTEXITCODE -ne 0) { throw "blood load failed with exit code $LASTEXITCODE" }
    Write-Host "==> Building TownCrier-blood.exe (Windows D3D12 + DirectWrite + winmm)..."
    & $BloodBin build --release tc-desktop -o (Join-Path $StageDir "TownCrier-blood.exe")
    if ($LASTEXITCODE -ne 0) { throw "blood build failed with exit code $LASTEXITCODE" }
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
