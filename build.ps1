$ErrorActionPreference = "Stop"

$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"

New-Item -ItemType Directory -Force -Path "dist" | Out-Null
Remove-Item -Force -ErrorAction SilentlyContinue "dist\AirPane.exe"

Write-Host "[1/1] Building dist/AirPane.exe (Unified App) ..." -ForegroundColor Cyan
go build -trimpath -ldflags="-H=windowsgui" -o "dist\AirPane.exe" .\cmd\airpane
if ($LASTEXITCODE -ne 0) {
    throw "go build failed with exit code $LASTEXITCODE"
}
if (-not (Test-Path "dist\AirPane.exe")) {
    throw "dist\AirPane.exe was not produced"
}

Write-Host "`nBuild succeeded:" -ForegroundColor Green
Get-ChildItem dist\AirPane.exe | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB, 2)}}, LastWriteTime | Format-Table -AutoSize
