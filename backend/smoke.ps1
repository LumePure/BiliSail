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
    BILISAIL_ALLOWED_SOURCES = 'demo,bilibili'
    BILISAIL_EXTENSION_DEVICE_RECORD = $null
    BILISAIL_TLS_CERT = $null
    BILISAIL_TLS_KEY = $null
}

function Start-ServiceInstance([string]$Name) {
    $stderr = Join-Path $workspace "$Name.stderr.log"
    $stdout = Join-Path $workspace "$Name.stdout.log"
    $process = Start-Process -FilePath $Binary -ArgumentList @(
        '--listen', '127.0.0.1:0', '--db', ('"' + $database + '"')
    ) -Environment $processEnvironment -WindowStyle Hidden -RedirectStandardOutput $stdout -RedirectStandardError $stderr -PassThru
    if ($null -eq $process) {
        throw 'Failed to launch service'
    }
    return $process, $stderr, $stdout
}

function Get-ReadyURL($Process, [string]$Log, [string]$OutputLog) {
    $deadline = [DateTime]::UtcNow.AddSeconds(10)
    while ([DateTime]::UtcNow -lt $deadline -and -not $Process.HasExited) {
        $outputText = if (Test-Path -LiteralPath $OutputLog) { Get-Content -Raw -LiteralPath $OutputLog } else { '' }
        if ($outputText -match 'BILISAIL_READY (127\.0\.0\.1:\d+)') {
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
    $first, $log, $stdout = Start-ServiceInstance 'start'
    $baseURL = Get-ReadyURL $first $log $stdout
    $unauthenticated = Invoke-RestMethod -Uri "$baseURL/api/v1/sources" -NoProxy -SkipHttpErrorCheck -StatusCodeVariable unauthStatus
    if ($unauthStatus -ne 401 -or $unauthenticated.error.code -ne 'unauthenticated') {
        throw 'Source discovery must require a credential'
    }
    $root = Invoke-WebRequest -Uri "$baseURL/" -NoProxy -SkipHttpErrorCheck
    if ($root.StatusCode -ne 404) { throw 'The service root unexpectedly served a page' }
    $features = Invoke-Source 'GET' '/api/v1/recommendation-features' 200
    $sources = Invoke-Source 'GET' '/api/v1/sources' 200
    if ($sources.data.sources.sourceId -notcontains 'bilibili') {
        throw 'Bilibili capabilities were not registered for the allowed source scope'
    }
    foreach ($route in @(
        @{ Method = 'GET'; Path = '/api/sources/bili/next-task' },
        @{ Method = 'GET'; Path = '/api/events' },
        @{ Method = 'GET'; Path = '/api/bilibili/cookie' },
        @{ Method = 'POST'; Path = '/api/bilibili/cookie' },
        @{ Method = 'GET'; Path = '/api/runtime-stream' },
        @{ Method = 'POST'; Path = '/api/auth/extension-token' }
    )) {
        $legacyRoute = Invoke-WebRequest -Uri "$baseURL$($route.Path)" -Method $route.Method -NoProxy -SkipHttpErrorCheck
        if ($legacyRoute.StatusCode -ne 404) {
            throw "The extension route $($route.Method) $($route.Path) must stay closed without pairing configured"
        }
    }
    $null = Invoke-Source 'PUT' '/api/v1/sources/demo/capabilities' 200 $sample.capabilities
    $null = Invoke-Source 'PUT' $scope 200 $sample.account
    $batch = Invoke-Source 'POST' "$($scope)/candidates:batch" 200 $sample.candidates
    $event = Invoke-Source 'POST' "$($scope)/events:batch" 200 $sample.events
    if ($batch.data.acceptedCount -ne 1 -or $event.data.acceptedCount -ne 1) {
        throw 'Sample rows were not committed'
    }

    $biliAccount = '/api/v1/sources/bilibili/accounts/bilibili-42'
    $null = Invoke-Source 'PUT' $biliAccount 200 @{ platformAccountId = '42' }
    $biliCandidates = Invoke-Source 'POST' "$biliAccount/candidates:batch" 200 @{
        idempotencyKey = 'bili-smoke-candidates'
        items = @(@{
            platformItemId = 'BV1xx411c7mD'
            kind = 'video'
            visibility = 'public'
            url = 'https://www.bilibili.com/video/BV1xx411c7mD'
            title = 'BiliSail smoke video'
            metadata = @{ authorName = 'UP'; durationMs = 60000; categoryName = 'woodwork' }
        })
    }
    if ($biliCandidates.data.acceptedCount -ne 1) {
        throw 'The Bilibili candidate was not stored'
    }
    $biliRun = Invoke-Source 'POST' "$biliAccount/recommendations" 201 @{ idempotencyKey = 'bili-smoke-run' }
    $biliPage = Invoke-Source 'GET' "$biliAccount/recommendations/$($biliRun.data.id)?limit=20" 200
    if ($biliPage.data.items.Count -ne 1 -or
        $biliPage.data.items[0].candidate.candidateId -ne 'bilibili:BV1xx411c7mD') {
        throw 'The integrated recommendation route did not return the Bilibili candidate'
    }
    $runPath = "$biliAccount/recommendations/$($biliRun.data.id)"
    $null = Invoke-Source 'POST' "$runPath/impressions" 200 @{ ranks = @(1) }
    $null = Invoke-Source 'PUT' "$runPath/feedback/1" 200 @{ kind = 'like' }
    $profile = Invoke-Source 'GET' "$biliAccount/profile" 200
    if ($profile.data.interests.name -notcontains 'woodwork') {
        throw 'The confirmed recommendation feedback did not reach the profile'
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

    $second, $log, $stdout = Start-ServiceInstance 'restart'
    $baseURL = Get-ReadyURL $second $log $stdout
    $profile = Invoke-Source 'GET' "$biliAccount/profile" 200
    if ($profile.data.interests.name -notcontains 'woodwork') {
        throw 'The profile did not retain the feedback after restart'
    }
    $null = Invoke-Source 'POST' "$biliAccount/candidates:batch" 200 @{
        idempotencyKey = 'bili-smoke-next-candidates'
        items = @(
            @{
                platformItemId = 'BV1AbCdEfGhJ'
                kind = 'video'
                title = 'Another video'
                url = 'https://www.bilibili.com/video/BV1AbCdEfGhJ'
                metadata = @{ categoryName = 'games'; durationMs = 60000 }
            },
            @{
                platformItemId = 'BV1qq411c7mD'
                kind = 'video'
                title = 'Another woodwork video'
                url = 'https://www.bilibili.com/video/BV1qq411c7mD'
                metadata = @{ categoryName = 'woodwork'; durationMs = 60000 }
            }
        )
    }
    $nextRun = Invoke-Source 'POST' "$biliAccount/recommendations" 201 @{ idempotencyKey = 'bili-smoke-next-run' }
    $nextPage = Invoke-Source 'GET' "$biliAccount/recommendations/$($nextRun.data.id)?limit=20" 200
    if ($nextPage.data.items[0].candidate.candidateId -ne 'bilibili:BV1qq411c7mD' -or
        $nextPage.data.items[0].reasons.code -notcontains 'interest') {
        throw 'The next run did not surface a new video from the learned topic'
    }
    $null = Invoke-Source 'DELETE' "$runPath/feedback/1" 200
    $profile = Invoke-Source 'GET' "$biliAccount/profile" 200
    if ($profile.data.interests.name -contains 'woodwork') {
        throw 'Withdrawing feedback did not remove its profile influence'
    }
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
    Write-Output 'PASS local HTTP: recommendations, exposure, feedback, profile persistence, next-run ranking, withdrawal, and source lease recovery'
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
