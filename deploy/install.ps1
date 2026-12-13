<#
.SYNOPSIS
  Install agent-fleet (fleet-hub.exe + fleet-daemon.exe) from GitHub Releases.

.DESCRIPTION
  irm https://raw.githubusercontent.com/hwhkit/hwh-agent-fleet/main/deploy/install.ps1 | iex

  Downloads the Windows archive for this CPU, verifies it against the
  release's SHA256SUMS, extracts it to $InstallDir (default
  %LOCALAPPDATA%\agent-fleet) and adds its bin folder to the user PATH.
  No administrator rights needed. Set $env:VERSION = "v0.6.0" first to pick a
  release; the default is the latest final release.
#>
param(
  [string] $Version = $env:VERSION,
  [string] $Repo = $(if ($env:REPO) { $env:REPO } else { "hwhkit/hwh-agent-fleet" }),
  [string] $InstallDir = (Join-Path $env:LOCALAPPDATA "agent-fleet")
)
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
if (-not $Version) {
  $Version = (Invoke-RestMethod "https://api.github.com/repos/$Repo/releases/latest").tag_name
  if (-not $Version) { throw "cannot find the latest release (set `$env:VERSION to pick one)" }
}
$name = "agent-fleet_${Version}_windows_$arch"
$base = "https://github.com/$Repo/releases/download/$Version"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("agent-fleet-" + [Guid]::NewGuid())
New-Item -ItemType Directory $tmp | Out-Null
try {
  Write-Host "downloading $name.zip ($Version)"
  Invoke-WebRequest "$base/$name.zip" -OutFile "$tmp\$name.zip" -UseBasicParsing
  Invoke-WebRequest "$base/SHA256SUMS" -OutFile "$tmp\SHA256SUMS" -UseBasicParsing

  $line = Get-Content "$tmp\SHA256SUMS" | Where-Object { $_ -match "[ *]$([regex]::Escape("$name.zip"))$" } | Select-Object -First 1
  if (-not $line) { throw "$name.zip is not listed in SHA256SUMS" }
  $want = ($line -split "\s+")[0].ToLower()
  $got = (Get-FileHash "$tmp\$name.zip" -Algorithm SHA256).Hash.ToLower()
  if ($want -ne $got) { throw "checksum mismatch: want $want, got $got" }

  Expand-Archive "$tmp\$name.zip" -DestinationPath $tmp -Force
  $bin = Join-Path $InstallDir "bin"
  New-Item -ItemType Directory -Force $bin | Out-Null
  foreach ($b in "fleet-hub.exe", "fleet-daemon.exe") {
    Copy-Item -Force (Join-Path "$tmp\$name" $b) (Join-Path $bin $b)
  }
  Copy-Item -Recurse -Force "$tmp\$name\deploy", "$tmp\$name\README.md" $InstallDir

  $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
  if (($userPath -split ";") -notcontains $bin) {
    [Environment]::SetEnvironmentVariable("Path", ($userPath.TrimEnd(";") + ";" + $bin).TrimStart(";"), "User")
    Write-Host "added $bin to the user PATH (open a new terminal)"
  }
  Write-Host "installed $Version to $bin"
  Write-Host ""
  Write-Host "node (a machine to manage):"
  Write-Host "  fleet-daemon enroll --hub https://<hub address> --token <one-time token from the console>"
  Write-Host "  fleet-daemon install --observe"
  Write-Host "hub (elevated PowerShell): $InstallDir\deploy\windows\install-hub.ps1 -Exe $bin\fleet-hub.exe -PublicHost <public IP or domain>"
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
