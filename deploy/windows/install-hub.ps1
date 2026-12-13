<#
.SYNOPSIS
  Install fleet-hub on Windows as a startup service (V0.5).

.DESCRIPTION
  Copies fleet-hub.exe under $Root\bin, creates or resets an operator
  account, registers the scheduled task "agent-fleet-hub" (runs as SYSTEM at
  boot, restarts on failure), opens the HTTPS port in Windows Firewall and
  starts the hub.

  The hub serves plain HTTP on 127.0.0.1:$LocalPort (nodes on this machine)
  and HTTPS on :$HttpsPort for everyone else. Without -CertFile it creates a
  self-signed certificate for $PublicHost: browsers warn once, traffic is
  still encrypted. Behind a real domain, prefer Caddy (deploy/hub/Caddyfile).

  Run from an elevated PowerShell:
    .\install-hub.ps1 -Exe .\fleet-hub.exe -PublicHost 203.0.113.7 -AdminUser admin
  The password is read from -AdminPassword or prompted for.
#>
param(
  [Parameter(Mandatory)] [string] $Exe,
  [Parameter(Mandatory)] [string] $PublicHost,
  [string] $AdminUser = "admin",
  [string] $AdminPassword,
  [int] $HttpsPort = 443,
  [int] $LocalPort = 8080,
  [string] $Root = "$env:ProgramData\agent-fleet",
  [string] $CertFile,
  [string] $KeyFile
)
$ErrorActionPreference = "Stop"
$TaskName = "agent-fleet-hub"

$bin = Join-Path $Root "bin"
$data = Join-Path $Root "hub"
New-Item -ItemType Directory -Force $bin, $data | Out-Null
# The database holds conversations and credential hashes: SYSTEM and
# administrators only (ProgramData lets every local user read by default).
icacls $data /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" | Out-Null
$hubExe = Join-Path $bin "fleet-hub.exe"
$db = Join-Path $data "fleet-hub.db"

cmd /c "schtasks /End /TN $TaskName >nul 2>&1"  # stop a previous install, if any
Get-Process fleet-hub -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $hubExe } | Stop-Process -Force
Start-Sleep -Seconds 1
Copy-Item -Force $Exe $hubExe

if (-not $AdminPassword) {
  $sec = Read-Host -AsSecureString "password for operator '$AdminUser'"
  $AdminPassword = [Runtime.InteropServices.Marshal]::PtrToStringAuto([Runtime.InteropServices.Marshal]::SecureStringToBSTR($sec))
}
$env:FLEET_PASSWORD = $AdminPassword
& $hubExe user -db $db -name $AdminUser
$code = $LASTEXITCODE
Remove-Item Env:FLEET_PASSWORD
if ($code -ne 0) { throw "creating operator failed" }

$scheme = if ($HttpsPort -eq 443) { "https://$PublicHost" } else { "https://${PublicHost}:$HttpsPort" }
$hubArgs = @("-listen", "127.0.0.1:$LocalPort", "-tls-listen", ":$HttpsPort", "-public-url", $scheme,
  "-db", "`"$db`"", "-log", "`"$(Join-Path $data 'hub.log')`"")
if ($CertFile) { $hubArgs += @("-tls-cert", "`"$CertFile`"", "-tls-key", "`"$KeyFile`"") }
else { $hubArgs += @("-tls-hosts", $PublicHost) }

# schtasks.exe + XML instead of the ScheduledTasks cmdlets: those need WMI,
# which is unavailable in some locked-down or remote shells.
function Escape-Xml([string] $s) { [Security.SecurityElement]::Escape($s) }
$xml = @"
<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>agent-fleet hub</Description></RegistrationInfo>
  <Triggers><BootTrigger><Enabled>true</Enabled></BootTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author"><Exec>
    <Command>$(Escape-Xml $hubExe)</Command>
    <Arguments>$(Escape-Xml ($hubArgs -join " "))</Arguments>
    <WorkingDirectory>$(Escape-Xml $data)</WorkingDirectory>
  </Exec></Actions>
</Task>
"@
$xmlFile = Join-Path $env:TEMP "agent-fleet-hub-task.xml"
[IO.File]::WriteAllText($xmlFile, $xml, [Text.Encoding]::Unicode)
schtasks.exe /Create /TN $TaskName /XML $xmlFile /F | Out-Null
$code = $LASTEXITCODE
Remove-Item $xmlFile
if ($code -ne 0) { throw "schtasks /Create failed ($code)" }

$rule = "agent-fleet hub HTTPS ($HttpsPort)"
cmd /c "netsh advfirewall firewall delete rule name=`"$rule`" >nul 2>&1"
netsh advfirewall firewall add rule name="$rule" dir=in action=allow protocol=TCP localport=$HttpsPort | Out-Null
if ($LASTEXITCODE -ne 0) { throw "opening firewall port $HttpsPort failed" }

schtasks.exe /Run /TN $TaskName | Out-Null
Write-Host "fleet-hub installed: $scheme  (local nodes: http://127.0.0.1:$LocalPort)"
Write-Host "operator: $AdminUser    data: $data"
Write-Host "cloud firewalls (e.g. an AWS security group) must also allow TCP $HttpsPort inbound."
