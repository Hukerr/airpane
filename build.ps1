param([switch]$IncludeRelay)

$ErrorActionPreference = "Stop"

$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

$proto = Get-Content -Raw "internal\protocol\protocol.go"
if ($proto -notmatch 'Version\s*=\s*"([^"]+)"') {
    throw "Failed to parse protocol.Version from internal\protocol\protocol.go"
}
$version = $Matches[1]
$versionedExe = "dist\AirPane-v$version.exe"

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

Write-Host "[1/1] Building dist/AirPane.exe & $versionedExe (v$version) ..." -ForegroundColor Cyan
go build -trimpath -ldflags="-H=windowsgui" -o $versionedExe .\cmd\airpane
if ($LASTEXITCODE -ne 0) {
    throw "go build failed with exit code $LASTEXITCODE"
}
if (-not (Test-Path -LiteralPath $versionedExe)) {
    throw "dist\AirPane.exe was not produced"
}
Copy-Item -Force -LiteralPath $versionedExe -Destination "dist\AirPane.exe"

if ($IncludeRelay) {
    go build -trimpath -o "dist\AirPaneRelay-windows-amd64.exe" .\cmd\airpane-relay
    if ($LASTEXITCODE -ne 0) { throw "Windows relay build failed" }
    try {
        $env:GOOS = "linux"
        go build -trimpath -o "dist\AirPaneRelay-linux-amd64" .\cmd\airpane-relay
        if ($LASTEXITCODE -ne 0) { throw "Linux relay build failed" }
    } finally {
        $env:GOOS = "windows"
    }
}

Write-Host "`nBuild succeeded:" -ForegroundColor Green
Get-ChildItem dist\AirPane*.exe | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB, 2)}}, LastWriteTime | Format-Table -AutoSize
