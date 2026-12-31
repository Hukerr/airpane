$ErrorActionPreference = 'Stop'
# The runtime is a build input, not a prerequisite on the end user's PC.
$expected = '86fc4785327db5f5c7558dc6156c543b433c313e813a222e088086222ab4afa6'
$license = 'tools\quietshift-auto\runtime-node.LICENSE'
$temp = Join-Path ([IO.Path]::GetTempPath()) ('airpane-build-' + [guid]::NewGuid())
New-Item -ItemType Directory -Path $temp | Out-Null
try {
    $node = (Get-Command node.exe -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1).Source
    if (!$node -or (Get-FileHash -LiteralPath $node).Hash -ne $expected) {
        $node = Join-Path $temp 'node.exe'
        Invoke-WebRequest 'https://nodejs.org/dist/v24.22.3/win-x64/node.exe' -OutFile $node
    }
    if ((Get-FileHash -LiteralPath $node).Hash -ne $expected -or
        (Get-FileHash $license).Hash -ne '5888dbb9a1d2b18f2c3e6c5f6af1b39de658372b402a0577b002777f14c62ace') {
        throw 'Unexpected Node.js binary or license'
    }
    $dest = Join-Path $temp 'qs-bridge'
    & $node tools/quietshift-auto bridge $dest
    if ($LASTEXITCODE -ne 0) { throw 'QuietShift bridge failed' }
    Copy-Item 'tools\component-check.cjs' (Join-Path $dest 'component-check.cjs')
    $runtime = New-Item -ItemType Directory -Path (Join-Path $dest 'runtime')
    Copy-Item -LiteralPath $node -Destination (Join-Path $runtime.FullName 'node.exe')
    Copy-Item $license (Join-Path $runtime.FullName 'LICENSE')
    & $node tools/quietshift-auto doctor --installed $dest --expect bridge --host internal/qsbridge/sdk.go --host internal/qsbridge/bridge.go --host internal/updater/sdk.go --host internal/updater/quietshift.go --host internal/hub/assets/app.js
    if ($LASTEXITCODE -ne 0) { throw 'QuietShift installation differs from the project or bootstrap' }
    go run ./tools/packbridge $dest dist/qs-bridge.zip
    if ($LASTEXITCODE -ne 0) { throw 'QuietShift packaging failed' }
} finally {
    Remove-Item -LiteralPath $temp -Recurse -Force
}
