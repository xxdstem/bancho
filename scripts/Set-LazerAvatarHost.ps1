[CmdletBinding()]
param(
    [string]$HostsPath = (Join-Path $env:SystemRoot 'System32\drivers\etc\hosts'),
    [string]$BackupDirectory
)

$ErrorActionPreference = 'Stop'
if (-not $BackupDirectory) {
    $BackupDirectory = Join-Path $PSScriptRoot '..\data\backups'
}
$domain = 'a.ppy.sh'
$mapping = '95.216.193.66 a.ppy.sh'
$hostsFile = (Resolve-Path -LiteralPath $HostsPath).ProviderPath
$original = [IO.File]::ReadAllText($hostsFile)
$lines = New-Object 'System.Collections.Generic.List[string]'
foreach ($line in [regex]::Split($original.TrimEnd("`r", "`n"), '\r?\n')) {
    $pieces = $line -split '#', 2
    $fields = @($pieces[0].Trim() -split '\s+')
    if ($fields.Count -lt 2 -or $fields[1..($fields.Count - 1)] -notcontains $domain) {
        $lines.Add($line)
        continue
    }
    $remaining = @($fields[1..($fields.Count - 1)] | Where-Object { $_ -ne $domain })
    $comment = if ($pieces.Count -eq 2) { '#' + $pieces[1] } else { '' }
    if ($remaining.Count -gt 0) {
        $lines.Add(($fields[0] + ' ' + ($remaining -join ' ') + ' ' + $comment).TrimEnd())
    } elseif ($comment) {
        $lines.Add($comment)
    }
}
$lines.Add($mapping)
$updated = ($lines -join "`r`n") + "`r`n"
if ($updated -ne $original) {
    $null = New-Item -ItemType Directory -Path $BackupDirectory -Force
    $backupPath = Join-Path $BackupDirectory ('hosts-before-avatars-' + [DateTime]::UtcNow.ToString('yyyyMMdd-HHmmss-fff') + '.bak')
    Copy-Item -LiteralPath $hostsFile -Destination $backupPath
    [IO.File]::WriteAllText($hostsFile, $updated, (New-Object Text.UTF8Encoding($false)))
    Write-Output "Hosts updated; backup: $backupPath"
} else {
    Write-Output 'Hosts mapping already configured.'
}
Write-Output $mapping
