param(
  [Parameter(Mandatory)]
  [ValidateSet('android-arm64', 'windows-x64', 'windows-arm64', 'macos-arm64', 'macos-x64', 'linux-x64')]
  [string]$Target
)

$ErrorActionPreference = 'Stop'
$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$backend = Join-Path $repoRoot 'backend'
$runtimeRoot = Join-Path $repoRoot "build/backend-runtime/$Target"
$mapping = switch ($Target) {
  'android-arm64' { @{ OS = 'android'; Arch = 'arm64'; File = 'bilisaild' } }
  'windows-x64' { @{ OS = 'windows'; Arch = 'amd64'; File = 'bilisaild.exe' } }
  'windows-arm64' { @{ OS = 'windows'; Arch = 'arm64'; File = 'bilisaild.exe' } }
  'macos-arm64' { @{ OS = 'darwin'; Arch = 'arm64'; File = 'bilisaild' } }
  'macos-x64' { @{ OS = 'darwin'; Arch = 'amd64'; File = 'bilisaild' } }
  'linux-x64' { @{ OS = 'linux'; Arch = 'amd64'; File = 'bilisaild' } }
}

if (!(Get-Command go -ErrorAction SilentlyContinue)) {
  throw 'Go is required to build the BiliSail backend runtime.'
}
$goVersion = & go version
if ($LASTEXITCODE -ne 0 -or $goVersion -notmatch 'go([0-9]+\.[0-9]+\.[0-9]+)') {
  throw 'Could not read the installed Go toolchain version.'
}
if ([version]$Matches[1] -lt [version]'1.26.0') {
  throw "BiliSail backend runtime requires Go 1.26 or later. Found $($Matches[1])."
}
New-Item -ItemType Directory -Path $runtimeRoot -Force | Out-Null
$output = Join-Path $runtimeRoot $mapping.File
$oldGoos = $env:GOOS
$oldGoarch = $env:GOARCH
$oldCgo = $env:CGO_ENABLED
try {
  $env:GOOS = $mapping.OS
  $env:GOARCH = $mapping.Arch
  $env:CGO_ENABLED = '0'
  Push-Location $backend
  try {
    & go build -trimpath -buildvcs=false -ldflags '-s -w' -o $output ./cmd/bilisaild
    if ($LASTEXITCODE -ne 0) { throw "Go backend build failed for $Target." }
  } finally {
    Pop-Location
  }
} finally {
  $env:GOOS = $oldGoos
  $env:GOARCH = $oldGoarch
  $env:CGO_ENABLED = $oldCgo
}

if ($Target -eq 'android-arm64') {
  $jniLibrary = Join-Path $repoRoot 'android/app/src/main/jniLibs/arm64-v8a/libbilisaild.so'
  New-Item -ItemType Directory -Path (Split-Path -Parent $jniLibrary) -Force | Out-Null
  Copy-Item -LiteralPath $output -Destination $jniLibrary -Force
}

Write-Output $output
