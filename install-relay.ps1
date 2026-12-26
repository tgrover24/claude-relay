# Installs claude-relay for the current Windows user (no admin needed) and points Claude Code
# and Codex at it, so T3 Code, every other Claude Code app and the Codex CLI use your proxy when
# it is reachable and your own claude.ai or ChatGPT login when it is not.
#
#   powershell -ExecutionPolicy Bypass -File install-relay.ps1 [-Url https://...] [-Key sk-cpa-...]
#
# Safe to run again to update. Undo with uninstall-relay.ps1.
param(
    [string]$Url,
    [string]$Key,
    [string]$Exe
)
$ErrorActionPreference = 'Stop'
$release = 'https://github.com/tgrover24/claude-relay/releases/download/v1.6.0'
$dir = Join-Path $env:LOCALAPPDATA 'Programs\claude-relay'
$target = Join-Path $dir 'claude-relay.exe'
$settingsFile = Join-Path $HOME '.cliproxy'
$claudeSettings = Join-Path $HOME '.claude\settings.json'
$relayUrl = 'http://127.0.0.1:8318'

# 1. Proxy address and key in ~/.cliproxy.
$lines = @()
if (Test-Path $settingsFile) { $lines = @(Get-Content $settingsFile) }
function Get-Setting($name) { ($lines | Where-Object { $_ -match "^\s*$name\s*=" } | Select-Object -Last 1) -replace "^\s*$name\s*=\s*", '' }
if (-not $Url) { $Url = Get-Setting 'CLIPROXY_URL' }
if (-not $Key) { $Key = Get-Setting 'CLIPROXY_KEY' }
if (-not $Url) { $Url = Read-Host 'Proxy address (for example https://cliproxy.your-tailnet.ts.net)' }
if (-not $Key) { $Key = Read-Host 'Proxy API key (the "API key" line of secrets.txt)' }
$keep = $lines | Where-Object { $_ -notmatch '^\s*(CLIPROXY_URL|CLIPROXY_KEY)\s*=' }
Set-Content -Path $settingsFile -Encoding ascii -Value (@($keep) + "CLIPROXY_URL=$($Url.TrimEnd('/'))" + "CLIPROXY_KEY=$Key")
icacls $settingsFile /inheritance:r /grant:r "${env:USERNAME}:(R,W)" | Out-Null
Write-Host "Saved the proxy address and key in $settingsFile"

# 2. The program itself.
Get-Process claude-relay -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Milliseconds 500
New-Item -ItemType Directory -Force $dir | Out-Null
if (-not $Exe) {
    $local = Join-Path $PSScriptRoot 'claude-relay.exe'
    if (Test-Path $local) { $Exe = $local }
}
if ($Exe) {
    Copy-Item $Exe $target -Force
} else {
    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    Invoke-WebRequest "$release/claude-relay-windows-$arch.exe" -OutFile $target -UseBasicParsing
}
Write-Host "Installed $target"

# 3. The icon by the clock starts the relay, at every login and now. The shortcuts bring it back.
$iconFile = Join-Path $dir 'claude-relay.ico'
Start-Process -FilePath $target -ArgumentList '-write-icon', "`"$iconFile`"" -Wait
$shell = New-Object -ComObject WScript.Shell
foreach ($folder in 'Desktop', 'Programs') {
    try {
        $link = $shell.CreateShortcut((Join-Path ([Environment]::GetFolderPath($folder)) 'Claude relay.lnk'))
        $link.TargetPath = $target
        $link.Arguments = '-tray'
        $link.WorkingDirectory = $HOME
        $link.IconLocation = "$iconFile,0"
        $link.Description = 'Starts claude-relay, or opens its status page'
        $link.Save()
    } catch { Write-Warning "Could not make the shortcut in ${folder}: $($_.Exception.Message)" }
}
Set-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name 'claude-relay' -Value "`"$target`" -tray"
Start-Process -FilePath $target -ArgumentList '-tray' -WorkingDirectory $HOME
$status = $null
for ($i = 0; $i -lt 20 -and -not $status; $i++) {
    Start-Sleep -Milliseconds 500
    try { $status = (Invoke-WebRequest "$relayUrl/relay/status" -UseBasicParsing -TimeoutSec 2).Content } catch { }
}
if (-not $status) { throw "claude-relay did not start. Claude Code settings were not changed. Log: $env:LOCALAPPDATA\claude-relay\relay.log" }
Write-Host $status

# 4. Point Claude Code at the relay: only ANTHROPIC_BASE_URL, so the claude.ai login stays in use.
New-Item -ItemType Directory -Force (Split-Path $claudeSettings) | Out-Null
$json = [pscustomobject]@{}
if (Test-Path $claudeSettings) {
    $raw = [IO.File]::ReadAllText($claudeSettings)
    if ($raw.Trim()) {
        try { $json = $raw | ConvertFrom-Json } catch { throw "$claudeSettings is not valid JSON, so it was left alone. Fix it and run this again. ($($_.Exception.Message))" }
    }
    Copy-Item $claudeSettings "$claudeSettings.before-relay" -Force
}
if (-not $json.PSObject.Properties['env']) { $json | Add-Member -NotePropertyName env -NotePropertyValue ([pscustomobject]@{}) }
foreach ($name in 'ANTHROPIC_AUTH_TOKEN', 'ANTHROPIC_API_KEY') { $json.env.PSObject.Properties.Remove($name) }
if ($json.env.PSObject.Properties['ANTHROPIC_BASE_URL']) { $json.env.ANTHROPIC_BASE_URL = $relayUrl }
else { $json.env | Add-Member -NotePropertyName ANTHROPIC_BASE_URL -NotePropertyValue $relayUrl }
[IO.File]::WriteAllText($claudeSettings, ($json | ConvertTo-Json -Depth 50), (New-Object Text.UTF8Encoding $false))
Write-Host "Claude Code now uses $relayUrl (backup: $claudeSettings.before-relay)"

# 5. Point Codex at the relay: only openai_base_url, so the ChatGPT login stays in use. A
#    top-level key must come before the first [table], so it goes first in the file.
$codexConfig = Join-Path $HOME '.codex\config.toml'
New-Item -ItemType Directory -Force (Split-Path $codexConfig) | Out-Null
$toml = @()
if (Test-Path $codexConfig) {
    $toml = @(Get-Content $codexConfig)
    Copy-Item $codexConfig "$codexConfig.before-relay" -Force
}
$firstTable = @(0..$toml.Count | Where-Object { $_ -eq $toml.Count -or $toml[$_] -match '^\s*\[' })[0]
$top = @(); $rest = @()
if ($firstTable -gt 0) { $top = @($toml[0..($firstTable - 1)] | Where-Object { $_ -notmatch '^\s*openai_base_url\s*=' }) }
if ($firstTable -lt $toml.Count) { $rest = @($toml[$firstTable..($toml.Count - 1)]) }
$codexLines = @("openai_base_url = `"$relayUrl/backend-api/codex`"") + $top + $rest
[IO.File]::WriteAllLines($codexConfig, [string[]]$codexLines, (New-Object Text.UTF8Encoding $false))
Write-Host "Codex now uses $relayUrl/backend-api/codex (backup: $codexConfig.before-relay)"
$provider = $top | Where-Object { $_ -match '^\s*model_provider\s*=' -and $_ -notmatch '"openai"' }
if ($provider) { Write-Warning "$codexConfig has '$provider', so Codex skips the relay. Remove that line to use it." }
Write-Host 'The relay has an icon by the clock (it may be under the ^ arrow: drag it out to keep it in view).'
Write-Host 'Restart T3 Code (or start a new thread) to pick it up. For the Codex fallback, run "codex login" once.'
