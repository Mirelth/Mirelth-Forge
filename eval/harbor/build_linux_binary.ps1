param(
    [ValidateSet("amd64", "arm64")]
    [string]$Arch = "amd64"
)

$ErrorActionPreference = "Stop"

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$OutDir = Join-Path $RepoRoot "bin"
if (-not (Test-Path $OutDir)) {
    New-Item -ItemType Directory -Path $OutDir | Out-Null
}
$OutBin = Join-Path $OutDir "forge-linux-$Arch"

$prevCGO = $env:CGO_ENABLED
$prevGOOS = $env:GOOS
$prevGOARCH = $env:GOARCH

try {
    $env:CGO_ENABLED = "0"
    $env:GOOS = "linux"
    $env:GOARCH = $Arch

    Push-Location $RepoRoot
    Write-Host "Building $OutBin (linux/$Arch)..."
    & go build -trimpath -ldflags "-s -w" -o $OutBin ./cmd/forge
    if ($LASTEXITCODE -ne 0) {
        exit $LASTEXITCODE
    }
    Write-Host "Built $OutBin"
}
finally {
    Pop-Location
    $env:CGO_ENABLED = $prevCGO
    $env:GOOS = $prevGOOS
    $env:GOARCH = $prevGOARCH
}
