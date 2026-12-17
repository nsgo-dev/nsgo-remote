# Prints the thumbprint of the certificate that signed a catalog.
param([Parameter(Mandatory)][string]$Catalog)
(Get-AuthenticodeSignature -LiteralPath $Catalog).SignerCertificate.Thumbprint
