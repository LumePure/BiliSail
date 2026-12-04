param([string]$Binary = (Join-Path $PSScriptRoot 'build/bilisaild.exe'))

$ErrorActionPreference = 'Stop'
$Binary = (Resolve-Path -LiteralPath $Binary).Path
$sample = Get-Content -Raw (Join-Path $PSScriptRoot 'examples/source-api-v1.json') | ConvertFrom-Json
$workspace = Join-Path $PSScriptRoot "build/smoke-$([Guid]::NewGuid().ToString('N'))"
$null = New-Item -ItemType Directory -Path $workspace
$database = Join-Path $workspace 'runtime.sqlite'
$token = & $Binary token
if ($LASTEXITCODE -ne 0 -or $token.Length -ne 64) {
    throw 'Could not generate a temporary credential'
}
$processEnvironment = @{
    BILISAIL_API_TOKEN = $token
    BILISAIL_PRINCIPAL_ID = 'smoke-owner'
    BILISAIL_ALLOWED_SOURCES = 'demo'
    BILISAIL_EXTENSION_DEVICE_RECORD = $null
    BILISAIL_TLS_CERT = $null
    BILISAIL_TLS_KEY = $null
}

function Start-ServiceInstance([string]$Name) {
    $stderr = Join-Path $workspace "$Name.stderr.log"
    $process = Start-Process -FilePath $Binary -ArgumentList @(
        '--listen', '127.0.0.1:0', '--db', ('"' + $database + '"')
    ) -Environment $processEnvironment -WindowStyle Hidden -RedirectStandardError $stderr -PassThru
    if ($null -eq $process) {
        throw 'Failed to launch service'
    }
    return $process, $stderr
}

function Get-ReadyURL($Process, [string]$Log) {
    $deadline = [DateTime]::UtcNow.AddSeconds(10)
    while ([DateTime]::UtcNow -lt $deadline -and -not $Process.HasExited) {
        $logText = Get-Content -Raw -LiteralPath $Log
        if ($logText -match 'listening on (127\.0\.0\.1:\d+)') {
            $baseURL = "http://$($Matches[1])"
            $health = Invoke-RestMethod -Uri "$baseURL/healthz" -NoProxy -TimeoutSec 2
            if ($health.status -eq 'ok') {
                return $baseURL
            }
        }
        Start-Sleep -Milliseconds 50
    }
    throw "Service was not ready. See $Log"
}

function Invoke-Source([string]$Method, [string]$Path, [int]$ExpectedStatus, $RequestBody = $null) {
    $request = @{
        Uri = "$baseURL$Path"
        Method = $Method
        Headers = @{ Authorization = "Bearer $token" }
        SkipHttpErrorCheck = $true
        StatusCodeVariable = 'actualStatus'
        NoProxy = $true
        TimeoutSec = 5
    }
    if ($null -ne $RequestBody) {
        $request.ContentType = 'application/json'
        $request.Body = ConvertTo-Json -InputObject $RequestBody -Depth 12 -Compress
    }
    $response = Invoke-RestMethod @request
    if ($actualStatus -ne $ExpectedStatus) {
        throw "$Method $Path returned $actualStatus. Expected $ExpectedStatus."
    }
    return $response
}

$scope = '/api/v1/sources/demo/accounts/reader-1'
$first = $null
$second = $null
try {
    $first, $log = Start-ServiceInstance 'start'
    $baseURL = Get-ReadyURL $first $log
    $unauthenticated = Invoke-RestMethod -Uri "$baseURL/api/v1/sources" -NoProxy -SkipHttpErrorCheck -StatusCodeVariable unauthStatus
    if ($unauthStatus -ne 401 -or $unauthenticated.error.code -ne 'unauthenticated') {
        throw 'Source discovery must require a credential'
    }
    $root = Invoke-WebRequest -Uri "$baseURL/" -NoProxy -SkipHttpErrorCheck
    if ($root.StatusCode -ne 404) { throw 'The service root unexpectedly served a page' }
    $null = Invoke-Source 'PUT' '/api/v1/sources/demo/capabilities' 200 $sample.capabilities
    $null = Invoke-Source 'PUT' $scope 200 $sample.account
    $batch = Invoke-Source 'POST' "$($scope)/candidates:batch" 200 $sample.candidates
    $event = Invoke-Source 'POST' "$($scope)/events:batch" 200 $sample.events
    if ($batch.data.acceptedCount -ne 1 -or $event.data.acceptedCount -ne 1) {
        throw 'Sample rows were not committed'
    }
    $created = Invoke-Source 'POST' "$scope/tasks" 202 $sample.task
    $leased = Invoke-Source 'POST' "$($scope)/tasks:claim" 200 $sample.claim
    $taskID = $created.data.task.taskId
    if ($leased.data.task.taskId -ne $taskID -or $leased.data.attempt -ne 1) {
        throw 'Expected the first lease to be active when the process stops'
    }
    $renewal = Invoke-Source 'POST' "$scope/tasks/$taskID/renew" 200 @{
        leaseToken = $leased.data.leaseToken
        leaseDurationMs = 3000
    }
    if ($renewal.data.taskId -ne $taskID -or $renewal.data.attempt -ne 1 -or
        $renewal.data.leaseExpiresAtMs -le $leased.data.leaseExpiresAtMs) {
        throw 'Renewal did not extend the current attempt'
    }
    $first.Kill()
    if (-not $first.WaitForExit(5000)) { throw 'First process did not stop' }

    $second, $log = Start-ServiceInstance 'restart'
    $baseURL = Get-ReadyURL $second $log
    $account = Invoke-Source 'GET' $scope 200
    $replay = Invoke-Source 'POST' "$($scope)/candidates:batch" 200 $sample.candidates
    $events = Invoke-Source 'GET' "$scope/events" 200
    if ($account.data.account.platformAccountId -cne '9007199254740993' -or
        $replay.data.receiptId -ne $batch.data.receiptId -or -not $replay.data.replayed -or
        $events.data.items.Count -ne 1) {
        throw 'Persistent mapping, receipt or events did not survive restart'
    }
    $retryAt = [DateTimeOffset]::FromUnixTimeMilliseconds($renewal.data.leaseExpiresAtMs + 1000)
    $remaining = [Math]::Max(0, [int][Math]::Ceiling(($retryAt - [DateTimeOffset]::UtcNow).TotalMilliseconds))
    if ($remaining -gt 0) { Start-Sleep -Milliseconds ($remaining + 25) }
    $retried = Invoke-Source 'POST' "$($scope)/tasks:claim" 200 $sample.claim
    if ($retried.data.task.taskId -ne $taskID -or $retried.data.attempt -ne 2) {
        throw 'Restart did not recover the expired lease'
    }
    $sample.outcome | Add-Member -NotePropertyName leaseToken -NotePropertyValue $leased.data.leaseToken
    $late = Invoke-Source 'POST' "$scope/tasks/$taskID/result" 409 $sample.outcome
    if ($late.error.code -ne 'stale_lease') { throw 'Earlier attempt was not classified as stale' }
    $sample.outcome.leaseToken = $retried.data.leaseToken
    $null = Invoke-Source 'POST' "$scope/tasks/$taskID/result" 200 $sample.outcome
    $task = Invoke-Source 'GET' "$scope/tasks/$taskID" 200
    if ($task.data.status -ne 'succeeded' -or $task.data.result.found -ne 1) {
        throw 'The current attempt did not commit its result'
    }
    Write-Output 'PASS local HTTP: health, bearer, no web page, SQLite restart, receipts, renewed and expired lease, and stale result'
    Write-Output "Logs and isolated database: $workspace"
} finally {
    foreach ($process in @($first, $second)) {
        if ($null -ne $process) {
            if (-not $process.HasExited) {
                $process.Kill()
                $null = $process.WaitForExit(5000)
            }
            $process.Dispose()
        }
    }
}
