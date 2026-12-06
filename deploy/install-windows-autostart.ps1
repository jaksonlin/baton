param(
    [string]$TrayExe = (Join-Path $PSScriptRoot "..\baton-tray.exe"),
    [string]$TaskName = "BatonTrayAutoStart"
)

$resolved = Resolve-Path $TrayExe -ErrorAction Stop
$action = New-ScheduledTaskAction -Execute $resolved.Path
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
$settings = New-ScheduledTaskSettingsSet `
    -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries `
    -RestartCount 3 `
    -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit (New-TimeSpan -Days 365)

Register-ScheduledTask `
    -TaskName $TaskName `
    -Action $action `
    -Trigger $trigger `
    -Settings $settings `
    -Description "Baton cross-device sync, local UI, and MCP daemon (tray)" `
    -Force | Out-Null

Write-Output "Registered logon auto-start task '$TaskName' -> $($resolved.Path)"
