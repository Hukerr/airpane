# Fixed trusted installer adapter. Input is data only. Recheck the signed bytes
# while holding the file open without write/delete sharing, through child exit.
$ErrorActionPreference = 'Stop'
Import-Module "$PSHOME\Modules\Microsoft.PowerShell.Security\Microsoft.PowerShell.Security.psd1"
Import-Module "$PSHOME\Modules\Microsoft.PowerShell.Utility\Microsoft.PowerShell.Utility.psd1"
$inputBytes = [Convert]::FromBase64String([Console]::In.ReadToEnd())
$request = ConvertFrom-Json -InputObject ([Text.Encoding]::UTF8.GetString($inputBytes))
$file = [string]$request.file
$stream = [IO.File]::Open($file, 'Open', 'Read', 'Read')
$hash = [Security.Cryptography.SHA256]::Create()
try {
    $digest = [BitConverter]::ToString($hash.ComputeHash($stream)).Replace('-', '')
    if ($digest -ne $request.sha256) { throw 'Installer changed' }
    $signature = Get-AuthenticodeSignature -LiteralPath $file
    if ($signature.Status -ne 'Valid' -or $signature.SignatureType -ne 'Authenticode') { throw 'Untrusted executable' }
    $signer = [BitConverter]::ToString($hash.ComputeHash($signature.SignerCertificate.RawData)).Replace('-', '')
    if ($signer -ne $request.certificateSHA256) { throw 'Unexpected signer' }
    if ($request.launch -ne $true) {
        [Console]::WriteLine('verified')
    } else {
        # Let Windows enforce the installer's requestedExecutionLevel.
        # Never request elevation of the app, shell or an arbitrary command.
        $info = New-Object System.Diagnostics.ProcessStartInfo
        $info.FileName = $file
        $info.WorkingDirectory = [Environment]::SystemDirectory
        $info.UseShellExecute = $true
        try {
            $child = [Diagnostics.Process]::Start($info)
            $child.WaitForExit()
            if ($child.ExitCode -ne 0) { throw 'Installer failed' }
            [Console]::WriteLine('installed')
        } catch {
            if ($_.Exception.GetBaseException().NativeErrorCode -ne 1223) { throw }
            [Console]::WriteLine('declined')
        }
    }
} finally {
    $stream.Dispose()
    $hash.Dispose()
}
