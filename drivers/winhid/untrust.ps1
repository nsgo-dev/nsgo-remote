# Removes the certificates earlier installs made for this machine, all but
# the one named by Keep, from every store they went to.
param(
    [Parameter(Mandatory)][string]$Subject,
    [string]$Keep = ''
)
$ErrorActionPreference = 'Stop'
foreach ($name in 'Root', 'TrustedPublisher', 'My') {
    Get-ChildItem -LiteralPath "Cert:\LocalMachine\$name" |
        Where-Object { $_.Subject -eq $Subject -and $_.Thumbprint -ne $Keep } |
        ForEach-Object { Remove-Item -LiteralPath $_.PSPath -DeleteKey:($name -eq 'My') -Force }
}
