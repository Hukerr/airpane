$ErrorActionPreference = "Stop"

$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

Write-Host "[1/2] Building dist/airpane-host.exe ..." -ForegroundColor Cyan
go build -trimpath -ldflags="-s -w -H=windowsgui" -o "dist\airpane-host.exe" .\cmd\airpane-host

Write-Host "[2/2] Building dist/airpane-client.exe ..." -ForegroundColor Cyan
go build -trimpath -ldflags="-s -w -H=windowsgui" -o "dist\airpane-client.exe" .\cmd\airpane-client

Write-Host "`nBuild succeeded:" -ForegroundColor Green
Get-ChildItem dist\*.exe | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB, 2)}}, LastWriteTime | Format-Table -AutoSize
