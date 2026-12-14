<#
.SYNOPSIS
  Install or upgrade the Hostlier CLI on Windows from a verified GitHub Release archive.

.DESCRIPTION
  Downloads hostlier-cli-windows-<arch>.zip and its .sha256 file, verifies the checksum,
  installs hostlier.exe with its companion files, and adds the install directory to your
  user PATH. Works in Windows PowerShell 5.1 and PowerShell 7.

  One-line install (options come from HOSTLIER_* environment variables):
    irm https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.ps1 | iex

  With options:
    & ([scriptblock]::Create((irm https://raw.githubusercontent.com/Hostlier/hostlier/main/scripts/install-cli.ps1))) -Version v0.1.20

.PARAMETER Version
  Release tag to install (default: latest, e.g. v0.1.11). Env: HOSTLIER_VERSION.
.PARAMETER InstallDir
  Directory for hostlier.exe and companion files (default: %LOCALAPPDATA%\Programs\Hostlier). Env: HOSTLIER_INSTALL_DIR.
.PARAMETER Repo
  GitHub repository (default: Hostlier/hostlier). Env: HOSTLIER_REPO.
.PARAMETER NoPath
  Do not add the install directory to your user PATH.
#>
[CmdletBinding()]
param(
  [string]$Version = $(if ($env:HOSTLIER_VERSION) { $env:HOSTLIER_VERSION } else { 'latest' }),
  [string]$InstallDir = $(if ($env:HOSTLIER_INSTALL_DIR) { $env:HOSTLIER_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\Hostlier' }),
  [string]$Repo = $(if ($env:HOSTLIER_REPO) { $env:HOSTLIER_REPO } else { 'Hostlier/hostlier' }),
  [switch]$NoPath
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue' # Invoke-WebRequest is far slower with the progress bar in Windows PowerShell 5.1.

# Throw rather than exit: under `irm | iex` an exit would close the user's PowerShell window.
function Fail([string]$Message) {
  throw "install-cli: $Message"
}

# Validate inputs the same way install-cli.sh does, rejecting '.' and '..' path segments.
if ($Repo -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$') { Fail "invalid repository: $Repo" }
$repoParts = $Repo -split '/'
if ($repoParts.Count -ne 2 -or $repoParts[0] -in @('.', '..') -or $repoParts[1] -in @('.', '..') -or $Repo.Contains('..')) {
  Fail "invalid repository: $Repo"
}
if ($Version -ne 'latest' -and ($Version -notmatch '^v[0-9][A-Za-z0-9._-]*$' -or $Version.Contains('..'))) {
  Fail "release version must be 'latest' or a tag like v0.1.11"
}
if ([string]::IsNullOrWhiteSpace($InstallDir) -or -not [System.IO.Path]::IsPathRooted($InstallDir)) { Fail "invalid install directory: $InstallDir" }
$InstallDir = [System.IO.Path]::GetFullPath($InstallDir)
if ($InstallDir -eq [System.IO.Path]::GetPathRoot($InstallDir)) { Fail "invalid install directory: $InstallDir" }

# Detect the machine architecture, not the PowerShell process's (32-bit PowerShell on 64-bit Windows reports x86).
$machine = $env:PROCESSOR_ARCHITEW6432
if (-not $machine) { $machine = $env:PROCESSOR_ARCHITECTURE }
switch ($machine) {
  'AMD64' { $arch = 'amd64' }
  'ARM64' { $arch = 'arm64' }
  default { Fail "unsupported architecture: $machine (supported: amd64, arm64)" }
}

# Enforce TLS 1.2+ exclusively (never OR with legacy defaults that may include SSL3/TLS1.0/TLS1.1).
$tlsProtocols = [Net.SecurityProtocolType]::Tls12
if ([Enum]::GetNames([Net.SecurityProtocolType]) -contains 'Tls13') {
  $tlsProtocols = $tlsProtocols -bor [Net.SecurityProtocolType]::Tls13
}
[Net.ServicePointManager]::SecurityProtocol = $tlsProtocols

$archive = "hostlier-cli-windows-$arch.zip"
if ($env:HOSTLIER_RELEASE_BASE_URL) {
  $baseUrl = $env:HOSTLIER_RELEASE_BASE_URL.TrimEnd('/')
  $parsedBase = $null
  if (-not [Uri]::TryCreate($baseUrl, [UriKind]::Absolute, [ref]$parsedBase)) {
    Fail "invalid release base URL: $baseUrl"
  }
  $isLocalTest = ($parsedBase.Scheme -eq 'http') -and ($parsedBase.Host -in @('127.0.0.1', 'localhost')) -and ($env:HOSTLIER_ALLOW_INSECURE_TEST_URL -eq '1')
  if ($parsedBase.Scheme -ne 'https' -and -not $isLocalTest) {
    Fail "release base URL must use https://: $baseUrl"
  }
} elseif ($Version -eq 'latest') {
  $baseUrl = "https://github.com/$Repo/releases/latest/download"
} else {
  $baseUrl = "https://github.com/$Repo/releases/download/$Version"
}

function Expand-VerifiedZip([string]$ZipPath, [string]$DestinationDir) {
  Add-Type -AssemblyName System.IO.Compression.FileSystem
  New-Item -ItemType Directory -Force -Path $DestinationDir | Out-Null
  $rootFull = [System.IO.Path]::GetFullPath($DestinationDir).TrimEnd('\', '/') + [System.IO.Path]::DirectorySeparatorChar
  $zip = [System.IO.Compression.ZipFile]::OpenRead($ZipPath)
  try {
    foreach ($entry in $zip.Entries) {
      $relative = $entry.FullName -replace '/', [System.IO.Path]::DirectorySeparatorChar
      if ([string]::IsNullOrEmpty($relative)) { continue }
      if ([System.IO.Path]::IsPathRooted($relative)) { Fail "unsafe archive entry: $($entry.FullName)" }
      $destPath = [System.IO.Path]::GetFullPath((Join-Path $rootFull $relative))
      if (-not $destPath.StartsWith($rootFull, [StringComparison]::OrdinalIgnoreCase)) {
        Fail "archive entry escapes destination: $($entry.FullName)"
      }
      if ($entry.FullName.EndsWith('/') -or $entry.FullName.EndsWith('\')) {
        New-Item -ItemType Directory -Force -Path $destPath | Out-Null
        continue
      }
      $parent = [System.IO.Path]::GetDirectoryName($destPath)
      if ($parent) { New-Item -ItemType Directory -Force -Path $parent | Out-Null }
      [System.IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $destPath, $false)
    }
  } finally {
    $zip.Dispose()
  }
}

$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("hostlier-install-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Write-Host "Downloading $archive ($Version)..."
  $archivePath = Join-Path $tmp $archive
  $checksumPath = "$archivePath.sha256"
  try { Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/$archive" -OutFile $archivePath } catch { Fail "failed to download $baseUrl/$archive" }
  try { Invoke-WebRequest -UseBasicParsing -Uri "$baseUrl/$archive.sha256" -OutFile $checksumPath } catch { Fail "failed to download $baseUrl/$archive.sha256" }

  Write-Host 'Verifying SHA-256 checksum...'
  # The checksum file is sha256sum output: "<hex>  <filename>".
  $fields = ((Get-Content -LiteralPath $checksumPath -TotalCount 1) -split '\s+') | Where-Object { $_ }
  if ($fields.Count -lt 2) { Fail 'checksum file is malformed' }
  $expectedName = $fields[1].TrimStart('*')
  if ($expectedName -ne $archive) { Fail "checksum file does not match $archive" }
  $actual = (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash
  if ($actual -ne $fields[0].ToUpperInvariant()) { Fail "checksum mismatch for $archive" }

  $extract = Join-Path $tmp 'extract'
  Expand-VerifiedZip -ZipPath $archivePath -DestinationDir $extract
  if (-not (Test-Path -LiteralPath (Join-Path $extract 'hostlier.exe') -PathType Leaf)) { Fail 'archive is missing hostlier.exe' }

  New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
  # Replace the managed CLI payload cleanly so upgrades never leave stale framework files.
  foreach ($name in 'hostlier.exe', 'minion', 'packages') {
    $target = Join-Path $InstallDir $name
    if (Test-Path -LiteralPath $target) {
      try { Remove-Item -LiteralPath $target -Recurse -Force } catch { Fail "cannot replace $target; close any running hostlier and try again" }
    }
    $source = Join-Path $extract $name
    if (Test-Path -LiteralPath $source) { Move-Item -LiteralPath $source -Destination $target }
  }
} finally {
  Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host "Installed Hostlier CLI to $InstallDir"

$onPath = ($env:Path -split ';') | Where-Object { $_ -and ($_.TrimEnd('\') -ieq $InstallDir) }
if (-not $onPath) {
  if ($NoPath) {
    Write-Host "`nAdd $InstallDir to your PATH to run hostlier from any shell."
  } else {
    # Update the user PATH in the registry so new terminals find hostlier; keep existing entries untouched.
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $entries = @($userPath -split ';' | Where-Object { $_ })
    if (-not ($entries | Where-Object { $_.TrimEnd('\') -ieq $InstallDir })) {
      [Environment]::SetEnvironmentVariable('Path', (($entries + $InstallDir) -join ';'), 'User')
    }
    $env:Path = "$env:Path;$InstallDir"
    Write-Host "Added $InstallDir to your user PATH. Open a new terminal for other windows to pick it up."
  }
}
Write-Host "`nNext step:`n  hostlier connect https://hostlier.<your-domain> --name production"
