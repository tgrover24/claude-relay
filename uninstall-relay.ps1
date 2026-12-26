# Removes claude-relay and points Claude Code and Codex back at Anthropic and ChatGPT directly.
# Keeps ~/.cliproxy.
$ErrorActionPreference = 'Stop'
$claudeSettings = Join-Path $HOME '.claude\settings.json'
if (Test-Path $claudeSettings) {
    $json = [IO.File]::ReadAllText($claudeSettings) | ConvertFrom-Json
    if ($json.env -and $json.env.ANTHROPIC_BASE_URL -eq 'http://127.0.0.1:8318') {
        Copy-Item $claudeSettings "$claudeSettings.before-relay-uninstall" -Force
        $json.env.PSObject.Properties.Remove('ANTHROPIC_BASE_URL')
        [IO.File]::WriteAllText($claudeSettings, ($json | ConvertTo-Json -Depth 50), (New-Object Text.UTF8Encoding $false))
        Write-Host 'Claude Code points at Anthropic directly again.'
    }
}
$codexConfig = Join-Path $HOME '.codex\config.toml'
if (Test-Path $codexConfig) {
    $toml = @(Get-Content $codexConfig)
    $keep = @($toml | Where-Object { $_ -notmatch '^\s*openai_base_url\s*=\s*"http://127\.0\.0\.1:8318/' })
    if ($keep.Count -ne $toml.Count) {
        Copy-Item $codexConfig "$codexConfig.before-relay-uninstall" -Force
        [IO.File]::WriteAllLines($codexConfig, [string[]]$keep, (New-Object Text.UTF8Encoding $false))
        Write-Host 'Codex points at ChatGPT directly again.'
    }
}
Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name 'claude-relay' -ErrorAction SilentlyContinue
foreach ($folder in 'Desktop', 'Programs') {
    Remove-Item (Join-Path ([Environment]::GetFolderPath($folder)) 'Claude relay.lnk') -ErrorAction SilentlyContinue
}
Get-Process claude-relay -ErrorAction SilentlyContinue | Stop-Process -Force
Remove-Item -Recurse -Force (Join-Path $env:LOCALAPPDATA 'Programs\claude-relay') -ErrorAction SilentlyContinue
Write-Host 'claude-relay removed. Start a new T3 Code thread (or restart Claude Code).'
