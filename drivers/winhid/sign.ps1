# Signs the driver package's catalog with a certificate made for this
# machine alone: its public half becomes a trusted root and publisher, and
# its private key is destroyed before the script ends. Prints the
# certificate's thumbprint.
param(
    [Parameter(Mandatory)][string]$Catalog,
    [Parameter(Mandatory)][string]$Subject
)
$ErrorActionPreference = 'Stop'

$cert = New-SelfSignedCertificate -Type CodeSigningCert -Subject $Subject `
    -CertStoreLocation Cert:\LocalMachine\My -KeyExportPolicy NonExportable `
    -KeyAlgorithm RSA -KeyLength 3072 -HashAlgorithm SHA256 -NotAfter (Get-Date).AddYears(20)
$stores = 'Root', 'TrustedPublisher'
try {
    $public = [System.Security.Cryptography.X509Certificates.X509Certificate2]::new($cert.RawData)
    foreach ($name in $stores) {
        $store = [System.Security.Cryptography.X509Certificates.X509Store]::new($name, 'LocalMachine')
        $store.Open('ReadWrite')
        $store.Add($public)
        $store.Close()
    }
    $sig = Set-AuthenticodeSignature -LiteralPath $Catalog -Certificate $cert -HashAlgorithm SHA256
    if ($sig.Status -ne 'Valid') {
        throw "signing ${Catalog}: $($sig.Status): $($sig.StatusMessage)"
    }
} catch {
    foreach ($name in $stores) {
        Remove-Item -LiteralPath "Cert:\LocalMachine\$name\$($cert.Thumbprint)" -Force -ErrorAction SilentlyContinue
    }
    throw
} finally {
    Remove-Item -LiteralPath "Cert:\LocalMachine\My\$($cert.Thumbprint)" -DeleteKey -Force
}
if (Test-Path -LiteralPath "Cert:\LocalMachine\My\$($cert.Thumbprint)") {
    throw 'the signing key outlived the signing'
}
$cert.Thumbprint
