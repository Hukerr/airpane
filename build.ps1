$ErrorActionPreference = "Stop"

$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

Write-Host "[1/1] Building dist/AirPane.exe (Unified App) ..." -ForegroundColor Cyan
go build -trimpath -ldflags="-s -w -H=windowsgui" -o "dist\AirPane.exe" .\cmd\airpane

Write-Host "`nBuild succeeded:" -ForegroundColor Green
Get-ChildItem dist\AirPane.exe | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB, 2)}}, LastWriteTime | Format-Table -AutoSize
