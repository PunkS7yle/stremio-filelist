# Installs or updates stremio-filelist as a Windows service. Run from an elevated PowerShell
# in the project folder, after building stremio-filelist.exe:
#
#   powershell -ExecutionPolicy Bypass -File scripts\install-service.ps1
#
# To pass -Flags (an array), call it from PowerShell instead; -File would pass the array as text:
#   & .\scripts\install-service.ps1 -DataDir D:\stremio-filelist -Flags @("-https-addr","0.0.0.0:58831","-lan-ip","192.168.1.20")
#
# The script:
# - asks which drive to keep downloads on, unless -DataDir is given
# - copies the build to Program Files\stremio-filelist
# - gives the LocalService account modify rights on the data directory only
# - allows the program through the firewall on private networks
# - registers the service ("stremio-filelist service install": LocalService, delayed automatic
#   start, restart on failure, time for a clean shutdown when Windows shuts down) and starts it
#
# -Flags are passed to the addon as-is (see README "Settings"); -data-dir and -log-file are added.
param(
    [string]$DataDir,
    [string[]]$Flags = @("-https-addr", "0.0.0.0:58831")
)
$ErrorActionPreference = "Stop"
$name  = "stremio-filelist"
$build = Join-Path (Split-Path -Parent $PSScriptRoot) "stremio-filelist.exe"
$dir   = Join-Path $env:ProgramFiles $name
$exe   = Join-Path $dir "stremio-filelist.exe"

if (-not (Test-Path $build)) { throw "build not found: $build (go build -ldflags=`"-s -w`" -o stremio-filelist.exe .)" }

if (-not $DataDir) {
    # Streams write video files into the data directory, so let the user pick a roomy drive.
    $drives = Get-PSDrive -PSProvider FileSystem | Where-Object { $_.Free -gt 0 } | Sort-Object Name
    Write-Host "Drives (free space):"
    $drives | ForEach-Object { Write-Host ("  {0}:  {1,8:N1} GB" -f $_.Name, ($_.Free / 1GB)) }
    $letter = (Read-Host "Drive letter for downloads").Trim().TrimEnd(":", "\")
    if (-not ($drives | Where-Object Name -eq $letter)) { throw "no drive $letter`:" }
    $DataDir = "${letter}:\$name"
}
$log = Join-Path $DataDir "stremio-filelist.log"

# Stop whatever runs the addon now: the service, or a copy started by hand.
if ((Get-Service -Name $name -ErrorAction SilentlyContinue).Status -eq "Running") { Stop-Service -Name $name }
Get-Process stremio-filelist -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1

New-Item -ItemType Directory -Force $dir, $DataDir | Out-Null
Copy-Item $build $exe -Force
& icacls $DataDir /grant "NT AUTHORITY\LocalService:(OI)(CI)M" /T /Q | Out-Null
if ($LASTEXITCODE -ne 0) { throw "icacls failed on $DataDir" }

Get-NetFirewallRule -DisplayName "Stremio FileList addon" -ErrorAction SilentlyContinue | Remove-NetFirewallRule
New-NetFirewallRule -DisplayName "Stremio FileList addon" -Direction Inbound -Program $exe -Action Allow -Profile Private | Out-Null

& $exe service install @Flags -data-dir $DataDir -log-file $log
if ($LASTEXITCODE -ne 0) { throw "service install failed" }
Start-Service -Name $name
Start-Sleep -Seconds 3
Get-Service -Name $name | Format-Table -AutoSize Name, Status, StartType
if (Test-Path $log) { Get-Content $log -Tail 3 }
