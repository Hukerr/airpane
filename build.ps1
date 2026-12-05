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
Remove-Item -Force -ErrorAction SilentlyContinue "dist\AirPane*.exe"

Write-Host "[1/1] Building dist/AirPane.exe & $versionedExe (v$version) ..." -ForegroundColor Cyan
go build -trimpath -ldflags="-H=windowsgui" -o "dist\AirPane.exe" .\cmd\airpane
if ($LASTEXITCODE -ne 0) {
    throw "go build failed with exit code $LASTEXITCODE"
}
if (-not (Test-Path "dist\AirPane.exe")) {
    throw "dist\AirPane.exe was not produced"
}
Copy-Item -Force "dist\AirPane.exe" $versionedExe

Write-Host "`nBuild succeeded:" -ForegroundColor Green
Get-ChildItem dist\AirPane*.exe | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB, 2)}}, LastWriteTime | Format-Table -AutoSize
