param(
    [string]$ApiBase = "http://localhost:8080",
    [string]$Username = "admin",
    [string]$Password = "Admin!2026",
    [string]$Query = "opencode",
    [int]$Limit = 50,
    [string]$SourceName = "intuneautorepo-https",
    [string[]]$ExcludeIds = @(),
    [switch]$UseQuerySync
)

$ErrorActionPreference = "Stop"

$loginBody = @{ username = $Username; password = $Password } | ConvertTo-Json
$login = Invoke-RestMethod -Uri "$ApiBase/auth/login" -Method POST -ContentType "application/json" -Body $loginBody
$headers = @{ Authorization = "Bearer $($login.token)" }

$purge = Invoke-RestMethod -Uri "$ApiBase/winget/repo" -Method DELETE -Headers $headers
if ($UseQuerySync) {
    $syncBody = @{ query = $Query; limit = $Limit } | ConvertTo-Json
    $sync = Invoke-RestMethod -Uri "$ApiBase/winget/repo/sync" -Method POST -Headers $headers -ContentType "application/json" -Body $syncBody
} else {
    $sync = Invoke-RestMethod -Uri "$ApiBase/winget/repo/sync/managed" -Method POST -Headers $headers
}

$normalizedExcludeIds = @()
foreach ($raw in $ExcludeIds) {
    if ([string]::IsNullOrWhiteSpace($raw)) {
        continue
    }
    $parts = $raw -split '[,;]'
    foreach ($part in $parts) {
        $t = $part.Trim()
        if (-not [string]::IsNullOrWhiteSpace($t)) {
            $normalizedExcludeIds += $t
        }
    }
}

$excludedDeleted = 0
foreach ($id in $normalizedExcludeIds) {
    $trimmed = ($id | ForEach-Object { $_.Trim() })
    if ([string]::IsNullOrWhiteSpace($trimmed)) {
        continue
    }

    $encoded = [System.Uri]::EscapeDataString($trimmed)
    try {
        Invoke-RestMethod -Uri "$ApiBase/winget/repo/$encoded" -Method DELETE -Headers $headers | Out-Null
        $excludedDeleted++
    } catch {
        Write-Host "EXCLUDE_SKIP=$trimmed"
    }
}

$repo = Invoke-RestMethod -Uri "$ApiBase/winget/repo?limit=$Limit" -Method GET -Headers $headers

Write-Host "PURGED=$($purge.deleted)"
if ($UseQuerySync) {
    Write-Host "SYNC_MODE=query"
    Write-Host "SYNC_FOUND=$($sync.found) SYNCED=$($sync.synced) FAILURES=$($sync.failures.Count)"
} else {
    Write-Host "SYNC_MODE=managed"
    Write-Host "TRACKED=$($sync.tracked) SYNCED=$($sync.synced) FAILURES=$($sync.failures.Count)"
}
Write-Host "EXCLUDED_DELETED=$excludedDeleted"
Write-Host "REPO_ITEMS=$($repo.items.Count)"

winget search --source $SourceName $Query
