#Requires -Version 5.1
<#
.SYNOPSIS
    Install smoke for a packaged Forge binary.

.DESCRIPTION
    Runs `forge --version` and one offline single-turn demo prompt against the
    unpacked release binary. Uses an isolated FORGE_HOME so the caller's
    configuration and network are never touched.

.EXAMPLE
    ./scripts/release_smoke.ps1 -ForgeBinary ./forge.exe -ExpectedVersion 0.7.0
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true, Position = 0)]
    [string]$ForgeBinary,

    [Parameter(Position = 1)]
    [string]$ExpectedVersion = $env:FORGE_SMOKE_VERSION
)

$ErrorActionPreference = 'Stop'

if (-not (Test-Path -LiteralPath $ForgeBinary -PathType Leaf)) {
    throw "release-smoke: binary not found: $ForgeBinary"
}

$work = Join-Path ([System.IO.Path]::GetTempPath()) ("forge-smoke-" + [guid]::NewGuid().ToString('N'))
$homeDir = Join-Path $work 'home'
$cwd = Join-Path $work 'cwd'
New-Item -ItemType Directory -Path $homeDir, $cwd -Force | Out-Null

try {
    $env:FORGE_HOME = $homeDir
    $env:XDG_CACHE_HOME = Join-Path $work 'cache'
    $env:XDG_CONFIG_HOME = Join-Path $work 'config'

    Write-Host '==> forge --version'
    $versionOut = & $ForgeBinary --version 2>&1 | Out-String
    if ($LASTEXITCODE -ne 0) {
        throw "release-smoke: --version exited with $LASTEXITCODE"
    }
    Write-Host $versionOut.Trim()
    if ($versionOut -notmatch 'forge') {
        throw 'release-smoke: --version output does not mention forge'
    }
    if ($ExpectedVersion -and ($versionOut -notmatch [regex]::Escape($ExpectedVersion))) {
        throw "release-smoke: --version output does not contain expected version $ExpectedVersion"
    }

    Write-Host '==> forge --provider demo -p (offline single turn)'
    $demoOut = & $ForgeBinary --provider demo --cwd $cwd --approval never -y -p 'hello from release smoke' 2>&1 | Out-String
    if ($LASTEXITCODE -ne 0) {
        throw "release-smoke: demo turn exited with $LASTEXITCODE"
    }
    Write-Host $demoOut.Trim()
    if ([string]::IsNullOrWhiteSpace($demoOut)) {
        throw 'release-smoke: demo turn produced no output'
    }

    Write-Host 'release-smoke: OK'
}
finally {
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
}
