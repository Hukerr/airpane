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

Write-Host "[1/2] Packaging QuietShift and Node.js ..." -ForegroundColor Cyan
& "$PSScriptRoot\tools\build-bridge.ps1"
Write-Host "[2/2] Building dist/AirPane.exe & $versionedExe (v$version) ..." -ForegroundColor Cyan
if ($LASTEXITCODE -ne 0) { throw "Bridge preparation failed" }
$inputs = go list -tags quietshift -deps ./cmd/airpane
if ($LASTEXITCODE -ne 0 -or $inputs -notcontains 'airpane/dist/qsbuild' -or
    $inputs -notcontains 'airpane/dist/qsbuild/acl' -or $inputs -contains 'airpane/tools/quietshift-auto/native') {
    throw "Release must compile the native adapter selected for this bridge"
}
go build -tags quietshift -trimpath -ldflags="-H=windowsgui -X airpane/internal/updater.releaseBuild=$version" -o $versionedExe .\cmd\airpane
if ($LASTEXITCODE -ne 0) {
    throw "go build failed with exit code $LASTEXITCODE"
}
if (-not (Test-Path -LiteralPath $versionedExe)) {
    throw "$versionedExe was not produced"
}
Copy-Item -Force -LiteralPath $versionedExe -Destination "dist\AirPane.exe"

Write-Host "`nBuild succeeded:" -ForegroundColor Green
Get-Item -LiteralPath "dist\AirPane.exe", $versionedExe | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB, 2)}}, LastWriteTime | Format-Table -AutoSize
