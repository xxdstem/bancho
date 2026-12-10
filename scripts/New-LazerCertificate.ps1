[CmdletBinding()]
param(
    [string]$OutputDirectory = 'data\tls',
    [string]$OpenSSLPath = ''
)

$ErrorActionPreference = 'Stop'

if (-not $OpenSSLPath) {
    $opensslCommand = Get-Command openssl.exe -ErrorAction SilentlyContinue
    if ($opensslCommand) {
        $OpenSSLPath = $opensslCommand.Source
    } else {
        $opensslCandidates = @(
            (Join-Path $env:LOCALAPPDATA 'Programs\Git\usr\bin\openssl.exe'),
            (Join-Path $env:ProgramFiles 'Git\usr\bin\openssl.exe')
        )
        foreach ($candidate in $opensslCandidates) {
            if (Test-Path -LiteralPath $candidate) { $OpenSSLPath = $candidate; break }
        }
    }
}
if (-not $OpenSSLPath -or -not (Test-Path -LiteralPath $OpenSSLPath)) {
    throw 'OpenSSL was not found. Install Git for Windows or pass -OpenSSLPath.'
}

$OutputDirectory = [System.IO.Path]::GetFullPath($OutputDirectory)
if (Test-Path -LiteralPath $OutputDirectory) {
    if (Get-ChildItem -LiteralPath $OutputDirectory -Force | Select-Object -First 1) {
        throw 'The output directory is not empty. Use a new directory to preserve existing certificates and keys.'
    }
}
New-Item -ItemType Directory -Force -Path $OutputDirectory | Out-Null
$privateDirectory = Join-Path $OutputDirectory 'private'
New-Item -ItemType Directory -Path $privateDirectory | Out-Null

function Invoke-OpenSSL {
    param([string[]]$CommandArguments)
    # Capture diagnostic output without ever printing a private key.
    $previousPreference = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        $commandOutput = & $OpenSSLPath @CommandArguments 2>&1
        $commandExitCode = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previousPreference
    }
    if ($commandExitCode -ne 0) {
        throw ('OpenSSL failed: ' + ($commandOutput -join [Environment]::NewLine))
    }
}

$caConfig = Join-Path $OutputDirectory 'ca.cnf'
$serverConfig = Join-Path $OutputDirectory 'server.cnf'
$caKey = Join-Path $privateDirectory 'bancho-local-ca.key'
$serverKey = Join-Path $privateDirectory 'server.key'
$caCertificate = Join-Path $OutputDirectory 'bancho-local-ca.crt'
$installCertificate = Join-Path $OutputDirectory 'bancho-local-ca.cer'
$serverCertificate = Join-Path $OutputDirectory 'server.crt'
$serverRequest = Join-Path $OutputDirectory 'server.csr'

@'
[req]
prompt = no
distinguished_name = dn
x509_extensions = v3_ca
default_md = sha256

[dn]
O = Bancho Local Development
CN = Bancho Local osu Lazer Root CA

[v3_ca]
basicConstraints = critical,CA:TRUE,pathlen:0
keyUsage = critical,keyCertSign,cRLSign
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid:always
'@ | Set-Content -LiteralPath $caConfig -Encoding ASCII

@'
[req]
prompt = no
distinguished_name = dn
req_extensions = v3_server
default_md = sha256

[dn]
O = Bancho Local Development
CN = osu.ppy.sh

[v3_server]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature,keyEncipherment
extendedKeyUsage = serverAuth
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid:always
subjectAltName = @names

[names]
DNS.1 = osu.ppy.sh
DNS.2 = spectator.osu.ppy.sh
DNS.3 = localhost
IP.1 = 127.0.0.1
'@ | Set-Content -LiteralPath $serverConfig -Encoding ASCII

Invoke-OpenSSL -CommandArguments @('genrsa', '-out', $caKey, '3072')
Invoke-OpenSSL -CommandArguments @('req', '-x509', '-new', '-key', $caKey, '-sha256', '-days', '1825', '-config', $caConfig, '-out', $caCertificate)
Invoke-OpenSSL -CommandArguments @('x509', '-in', $caCertificate, '-outform', 'DER', '-out', $installCertificate)
Invoke-OpenSSL -CommandArguments @('genrsa', '-out', $serverKey, '3072')
Invoke-OpenSSL -CommandArguments @('req', '-new', '-key', $serverKey, '-config', $serverConfig, '-out', $serverRequest)

$serialBytes = New-Object byte[] 16
$generator = [System.Security.Cryptography.RandomNumberGenerator]::Create()
try { $generator.GetBytes($serialBytes) } finally { $generator.Dispose() }
$serial = '0x' + ([BitConverter]::ToString($serialBytes).Replace('-', ''))
Invoke-OpenSSL -CommandArguments @('x509', '-req', '-in', $serverRequest, '-CA', $caCertificate, '-CAkey', $caKey, '-set_serial', $serial, '-days', '397', '-sha256', '-extfile', $serverConfig, '-extensions', 'v3_server', '-out', $serverCertificate)

foreach ($hostname in @('osu.ppy.sh', 'spectator.osu.ppy.sh', 'localhost')) {
    Invoke-OpenSSL -CommandArguments @('verify', '-CAfile', $caCertificate, '-purpose', 'sslserver', '-verify_hostname', $hostname, $serverCertificate)
}
Invoke-OpenSSL -CommandArguments @('verify', '-CAfile', $caCertificate, '-purpose', 'sslserver', '-verify_ip', '127.0.0.1', $serverCertificate)

$rootCertificate = [System.Security.Cryptography.X509Certificates.X509Certificate2]::new($installCertificate)
try {
    [pscustomobject]@{
        InstallCertificate = $installCertificate
        RootThumbprint = $rootCertificate.Thumbprint
        RootExpires = $rootCertificate.NotAfter.ToString('yyyy-MM-dd')
        ServerCertificate = $serverCertificate
        ServerKey = $serverKey
        Names = 'osu.ppy.sh, spectator.osu.ppy.sh, localhost, 127.0.0.1'
    }
} finally { $rootCertificate.Dispose() }
