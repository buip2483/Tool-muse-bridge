$ErrorActionPreference = "Stop"
$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$goExe = Join-Path $scriptDir "..\.tools\go\bin\go.exe"
if (-not (Test-Path $goExe)) {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if (-not $cmd) { throw "Go toolchain not found." }
    $goExe = $cmd.Source
}

$distDir = Join-Path $scriptDir "dist"
New-Item -ItemType Directory -Force -Path $distDir | Out-Null

$targets = @(
    @{ GOOS = "linux"; GOARCH = "amd64"; Ext = "" },
    @{ GOOS = "linux"; GOARCH = "arm64"; Ext = "" },
    @{ GOOS = "windows"; GOARCH = "amd64"; Ext = ".exe" }
)

Push-Location $scriptDir
try {
    foreach ($t in $targets) {
        $env:CGO_ENABLED = "0"
        $env:GOOS = $t.GOOS
        $env:GOARCH = $t.GOARCH

        $relayOut = Join-Path $distDir ("muse-bridge-relay-" + $t.GOOS + "-" + $t.GOARCH + $t.Ext)
        & $goExe build -trimpath -ldflags="-s -w" -o $relayOut ./cmd/relay
        if ($LASTEXITCODE -ne 0) { throw "Failed building $relayOut" }

        $listenerOut = Join-Path $distDir ("muse-bridge-listener-" + $t.GOOS + "-" + $t.GOARCH + $t.Ext)
        & $goExe build -trimpath -ldflags="-s -w" -o $listenerOut ./cmd/listener
        if ($LASTEXITCODE -ne 0) { throw "Failed building $listenerOut" }
    }
} finally {
    Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
    Pop-Location
}

Write-Host "Built binaries in ${distDir}:"
Get-ChildItem $distDir | Select-Object Name, Length
