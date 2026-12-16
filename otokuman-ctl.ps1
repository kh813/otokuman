<#
.SYNOPSIS
    otokuman Windows Native セットアップ・更新・サービス管理・アンインストールスクリプト（冪等）
.DESCRIPTION
    仕様書第 11.2 章に基づき、INSTALL_DIR と DATA_DIR を分離して導入・修復・更新・サービス管理・アンインストールを行います。
    - 既定で既存の DB・設定・画像には一切触れません。
    - -Uninstall (または uninstall) は本アプリ専用のサービス・タスク・ファイアウォール規則・実行ファイルのみを解除し、既定でデータを保持します。
    - -Uninstall -PurgeData は確認プロンプトおよび安全なパス検証の後に DATA_DIR を削除します。
    - Ollama・取得済みモデル・cloudflared・Cloudflare Tunnel 自体は共有利用のため自動削除しません。
#>

[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'Medium', PositionalBinding = $false)]
param(
    [Alias('-uninstall')]
    [switch]$Uninstall,
    [Alias('-keep-data', 'keep-data')]
    [switch]$KeepData,
    [Alias('-purge-data', 'purge-data')]
    [switch]$PurgeData,
    [Alias('-upgrade')]
    [switch]$Upgrade,
    [Alias('-force-upgrade', 'force-upgrade')]
    [switch]$ForceUpgrade,
    [Alias('-reset-config', 'reset-config')]
    [switch]$ResetConfig,
    [Alias('-reload-config', 'reload-config')]
    [switch]$ReloadConfig,
    [Alias('-no-tray', 'no-tray')]
    [switch]$NoTray,
    [Alias('-setup-ocr', 'setup-ocr')]
    [switch]$SetupOcr,
    [Alias('-setup-rapidocr', 'setup-rapidocr')]
    [switch]$SetupRapidOcr,
    [Alias('-restart')]
    [switch]$Restart,
    [Alias('-start')]
    [switch]$Start,
    [Alias('-stop')]
    [switch]$Stop,
    [Alias('-status')]
    [switch]$Status,
    [Alias('-help', 'h')]
    [switch]$Help,
    [Alias('-version')]
    [switch]$Version,
    [string]$OcrModel = "",
    [string]$TargetVersion = "",
    [string]$InstallDir = "",
    [string]$DataDir = "$env:ProgramData\otokuman",
    [string]$ServiceAccount = "NT AUTHORITY\LocalService",
    [string]$OllamaModelsDir = "$env:ProgramData\otokuman-ollama-models",
    [string]$BinarySourceDir = "",
    [Alias('-skip-ollama', 'skip-ollama')]
    [switch]$SkipOllama,
    [Alias('-skip-service', 'skip-service')]
    [switch]$SkipService,
    [switch]$ForcePurgeConfirm,
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$UnknownArgs
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$ScriptVersion = "v0.1.4"
$AppName = "otokuman"
$WebappServiceName = "otokuman"
$UpdaterServiceName = "otokuman-updater"
$OllamaTaskName = "otokuman-ollama-autostart"
$FirewallRuleName = "otokuman-allow-lan-8080"
$LegacyBlockFirewallRule = "otokuman-block-external-8080"

# Unified single-deploy-directory default (matches macOS/Linux):
# Default INSTALL_DIR is the directory containing this otokuman-ctl.ps1 script itself.
if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    if ($PSScriptRoot) {
        $InstallDir = $PSScriptRoot
    } elseif ($env:ProgramFiles) {
        $InstallDir = Join-Path $env:ProgramFiles $AppName
    } else {
        $InstallDir = "C:\Program Files\$AppName"
    }
}

function Show-SetupUsage {
    Write-Host ""
    Write-Host "otokuman otokuman-ctl.ps1 ($ScriptVersion) 有効なオプション一覧:" -ForegroundColor Yellow
    Write-Host "  (オプションなし)        新規導入 / 修復（既存データは保持・完了後にサービス自動再起動）"
    Write-Host "  -Upgrade                サービスを一時停止して最新版バイナリへ入れ替え、サービスを再起動 (別名: --upgrade, upgrade)"
    Write-Host "  -ForceUpgrade           バイナリ破損・サービス未起動/異常時でも強制的に置換・再登録して起動 (別名: --force-upgrade, force-upgrade)"
    Write-Host "  -Restart                otokuman / otokuman-updater サービスを再起動 (別名: restart)"
    Write-Host "  -Start                  otokuman / otokuman-updater サービスを起動 (別名: start)"
    Write-Host "  -Stop                   otokuman / otokuman-updater サービスおよび手動プロセスを停止 (別名: stop)"
    Write-Host "  -Status                 サービス状態・稼働プロセス・稼働バージョン・URL を表示 (別名: status / 一般権限可)"
    Write-Host "  -ReloadConfig           config.yaml を check で検証し、問題なければサービス再起動で反映 (別名: --reload-config)"
    Write-Host "  -NoTray                 タスクトレイ常駐アプリ (otokuman-tray.exe) の自動起動登録・起動をスキップ"
    Write-Host "  -ResetConfig            config.yaml を最新の config.yaml.example で上書き"
    Write-Host "  -SetupRapidOcr          Python RapidOCR + 軽量 Ollama テキスト分析モデルを自動導入・設定 (別名: --setup-rapidocr)"
    Write-Host "  -SetupOcr               PC スペック診断とおすすめ Ollama OCR モデルの自動セットアップ (別名: setup-ocr)"
    Write-Host "  -OcrModel <名前>        使用する Ollama モデル名を手動指定"
    Write-Host "  -TargetVersion <タグ>   -ForceUpgrade 時の対象バージョンを指定 (例: v0.0.15)"
    Write-Host "  -SkipOllama             Ollama 導入・OCR 設定をスキップ"
    Write-Host "  -Uninstall              アプリ専用サービスと実行ファイルを解除・データは保持 (別名: uninstall)"
    Write-Host "  -KeepData               -Uninstall 時にデータ保持を明示"
    Write-Host "  -PurgeData              -Uninstall 時に確認後 DATA_DIR も削除"
    Write-Host "  -Version                otokuman-ctl.ps1 と導入済み otokuman.exe のバージョンを表示 (別名: version / 一般権限可)"
    Write-Host "  -Help                   このヘルプを表示 (別名: help / 一般権限可)"
    Write-Host "  -WhatIf                 変更せず実行内容のみ事前確認"
    Write-Host ""
}

function Fail-InvalidOption {
    param([string]$Reason)
    $loc = if ($PSCommandPath) { " @ $PSCommandPath" } else { "" }
    Write-Host "【エラー】(otokuman-ctl.ps1 $ScriptVersion$loc) $Reason" -ForegroundColor Red
    Show-SetupUsage
    exit 2
}

# Normalize recognized subcommand-style and GNU-style (--...) tokens while strictly
# rejecting ANY unknown options, typos, or extra positional arguments.
function Resolve-SetupArguments {
    param([string[]]$RemainingArgs)

    $result = [PSCustomObject]@{
        Uninstall     = [bool]$Uninstall
        KeepData      = [bool]$KeepData
        PurgeData     = [bool]$PurgeData
        Upgrade       = [bool]$Upgrade
        ForceUpgrade  = [bool]$ForceUpgrade
        ResetConfig   = [bool]$ResetConfig
        ReloadConfig  = [bool]$ReloadConfig
        NoTray        = [bool]$NoTray
        SetupOcr      = [bool]$SetupOcr
        SetupRapidOcr = [bool]$SetupRapidOcr
        SkipOllama    = [bool]$SkipOllama
        SkipService   = [bool]$SkipService
        Restart       = [bool]$Restart
        Start         = [bool]$Start
        Stop          = [bool]$Stop
        Status        = [bool]$Status
        Help          = [bool]$Help
        Version       = [bool]$Version
        OcrModel      = "$OcrModel"
        TargetVersion = "$TargetVersion"
        Error         = ""
    }

    if ($RemainingArgs -and $RemainingArgs.Count -gt 0) {
        $i = 0
        while ($i -lt $RemainingArgs.Count) {
            $rawTok = "$($RemainingArgs[$i])".Trim()
            $tok = $rawTok.ToLowerInvariant()
            switch ($tok) {
                "uninstall"       { $result.Uninstall = $true }
                "--uninstall"     { $result.Uninstall = $true }
                "-uninstall"      { $result.Uninstall = $true }
                "--keep-data"     { $result.KeepData = $true }
                "-keep-data"      { $result.KeepData = $true }
                "--purge-data"    { $result.PurgeData = $true }
                "-purge-data"     { $result.PurgeData = $true }
                "upgrade"         { $result.Upgrade = $true }
                "--upgrade"       { $result.Upgrade = $true }
                "-upgrade"        { $result.Upgrade = $true }
                "force-upgrade"   { $result.ForceUpgrade = $true }
                "--force-upgrade" { $result.ForceUpgrade = $true }
                "-force-upgrade"  { $result.ForceUpgrade = $true }
                "--reset-config"  { $result.ResetConfig = $true }
                "-reset-config"   { $result.ResetConfig = $true }
                "reload-config"   { $result.ReloadConfig = $true }
                "--reload-config" { $result.ReloadConfig = $true }
                "-reload-config"  { $result.ReloadConfig = $true }
                "--no-tray"       { $result.NoTray = $true }
                "-no-tray"        { $result.NoTray = $true }
                "restart"         { $result.Restart = $true }
                "--restart"       { $result.Restart = $true }
                "-restart"        { $result.Restart = $true }
                "start"           { $result.Start = $true }
                "--start"         { $result.Start = $true }
                "-start"          { $result.Start = $true }
                "stop"            { $result.Stop = $true }
                "--stop"          { $result.Stop = $true }
                "-stop"           { $result.Stop = $true }
                "status"          { $result.Status = $true }
                "--status"        { $result.Status = $true }
                "-status"         { $result.Status = $true }
                "setup-ocr"        { $result.SetupOcr = $true }
                "--setup-ocr"      { $result.SetupOcr = $true }
                "-setup-ocr"       { $result.SetupOcr = $true }
                "setup-rapidocr"   { $result.SetupRapidOcr = $true }
                "--setup-rapidocr" { $result.SetupRapidOcr = $true }
                "-setup-rapidocr"  { $result.SetupRapidOcr = $true }
                "--skip-ollama"    { $result.SkipOllama = $true }
                "-skip-ollama"     { $result.SkipOllama = $true }
                "--skip-service"   { $result.SkipService = $true }
                "-skip-service"    { $result.SkipService = $true }
                "help"            { $result.Help = $true }
                "--help"          { $result.Help = $true }
                "-help"           { $result.Help = $true }
                "version"         { $result.Version = $true }
                "--version"       { $result.Version = $true }
                "-version"        { $result.Version = $true }
                "--ocr-model" {
                    if ($i + 1 -ge $RemainingArgs.Count) {
                        $result.Error = "--ocr-model の後にモデル名を指定してください。"
                        return $result
                    }
                    $i++
                    $result.OcrModel = "$($RemainingArgs[$i])".Trim()
                }
                "--target-version" {
                    if ($i + 1 -ge $RemainingArgs.Count) {
                        $result.Error = "--target-version の後にバージョンタグを指定してください。"
                        return $result
                    }
                    $i++
                    $result.TargetVersion = "$($RemainingArgs[$i])".Trim()
                }
                default {
                    $result.Error = "無効なオプションまたは不明な引数が指定されました: $rawTok"
                    return $result
                }
            }
            $i++
        }
    }

    $isAnyUpgrade = ($result.Upgrade -or $result.ForceUpgrade)
    if ($result.Upgrade -and $result.ForceUpgrade) {
        $result.Error = "-Upgrade と -ForceUpgrade は同時に指定できません。どちらか一方を指定してください。"
        return $result
    }
    $svcActionCount = @($result.Restart, $result.Start, $result.Stop, $result.Status, $result.ReloadConfig | Where-Object { $_ }).Count
    if ($svcActionCount -gt 1) {
        $result.Error = "-Restart / -Start / -Stop / -Status / -ReloadConfig はいずれか 1 つだけ指定してください。"
        return $result
    }
    if ($result.KeepData -and $result.PurgeData) {
        $result.Error = "-KeepData と -PurgeData は同時に指定できません。"
        return $result
    }
    if ($result.PurgeData -and (-not $result.Uninstall)) {
        $result.Error = "-PurgeData は -Uninstall と併用してください。"
        return $result
    }
    if ($result.KeepData -and (-not $result.Uninstall)) {
        $result.Error = "-KeepData は -Uninstall と併用してください。"
        return $result
    }
    if ($isAnyUpgrade -and $result.Uninstall) {
        $result.Error = "-Upgrade / -ForceUpgrade と -Uninstall は同時に指定できません。"
        return $result
    }
    if (($result.Restart -or $result.Start -or $result.Stop -or $result.Status -or $result.ReloadConfig) -and $result.Uninstall) {
        $result.Error = "サービス操作オプション (-Restart/-Start/-Stop/-Status/-ReloadConfig) と -Uninstall は同時に指定できません。"
        return $result
    }
    if (($result.Stop -or $result.Status) -and $isAnyUpgrade) {
        $result.Error = "-Stop / -Status と -Upgrade / -ForceUpgrade は同時に指定できません。"
        return $result
    }
    if (($result.Stop -or $result.Status) -and ($result.SetupOcr -or $result.SetupRapidOcr -or $result.OcrModel)) {
        $result.Error = "-Stop / -Status と -SetupOcr / -SetupRapidOcr / -OcrModel は同時に指定できません。"
        return $result
    }
    if ($result.SetupRapidOcr -and $result.SetupOcr) {
        $result.Error = "-SetupRapidOcr と -SetupOcr は同時に指定できません（どちらか一方を選んでください）。"
        return $result
    }
    if (($result.Stop -or $result.Status) -and $result.ResetConfig) {
        $result.Error = "-Stop / -Status と -ResetConfig は同時に指定できません。"
        return $result
    }
    if ($result.ResetConfig -and $result.Uninstall) {
        $result.Error = "-ResetConfig と -Uninstall は同時に指定できません。"
        return $result
    }
    if (($result.SetupOcr -or $result.SetupRapidOcr -or $result.OcrModel) -and $result.Uninstall) {
        $result.Error = "-SetupOcr / -SetupRapidOcr / -OcrModel と -Uninstall は同時に指定できません。"
        return $result
    }
    if ($result.SkipOllama -and ($result.SetupOcr -or $result.OcrModel)) {
        $result.Error = "-SkipOllama と -SetupOcr / -OcrModel は同時に指定できません。"
        return $result
    }
    if ($result.TargetVersion -and (-not $isAnyUpgrade)) {
        $result.Error = "-TargetVersion は -Upgrade または -ForceUpgrade と併用してください。"
        return $result
    }

    return $result
}

function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Write-SetupLog {
    param([string]$Level, [string]$Message)
    $ts = (Get-Date).ToString("yyyy-MM-ddTHH:mm:ss+09:00")
    # Never log secret tokens or webhook URLs
    $safe = $Message -replace 'https?://(hooks\.slack\.com|chat\.googleapis\.com)/\S+', '[REDACTED]'
    $line = "[$ts] [$Level] $safe"
    if ($Level -eq "ERROR") {
        Write-Host $line -ForegroundColor Red
    } elseif ($Level -eq "WARN") {
        Write-Host $line -ForegroundColor Yellow
    } else {
        Write-Host $line
    }
    $logDir = Join-Path $DataDir "logs"
    if (-not $WhatIfPreference -and (Test-Path $logDir)) {
        $logFile = Join-Path $logDir ("setup-" + (Get-Date -Format "yyyyMMdd") + ".log")
        try {
            Add-Content -Path $logFile -Value $line -Encoding UTF8 -ErrorAction SilentlyContinue
        } catch {}
    }
}

function Test-IsInteractiveConsole {
    try {
        return (-not [Console]::IsOutputRedirected)
    } catch {
        return $false
    }
}

function Invoke-DownloadWithProgress {
    param(
        [string]$Url,
        [string]$OutFile,
        [string]$Label = "ダウンロード中",
        [string]$UserAgent = "otokuman-setup"
    )
    $isTty = Test-IsInteractiveConsole
    $curlExe = Get-Command curl.exe -ErrorAction SilentlyContinue
    if ($curlExe) {
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        if ($isTty) {
            Write-Host "  -> $Label" -ForegroundColor DarkCyan
            & $curlExe.Source -fL --progress-bar --connect-timeout 30 --speed-limit 1024 --speed-time 60 --retry 3 --retry-delay 5 -A $UserAgent -o $OutFile $Url
        } else {
            & $curlExe.Source -fsSL --connect-timeout 30 --speed-limit 1024 --speed-time 60 --retry 3 --retry-delay 5 -A $UserAgent -o $OutFile $Url
        }
        $code = $LASTEXITCODE
        $ErrorActionPreference = $prevEAP
        if ($code -ne 0) {
            throw "ダウンロードに失敗しました ($Label, curl exit code: $code)"
        }
        return
    }
    $prevProg = $ProgressPreference
    $ProgressPreference = if ($isTty) { 'Continue' } else { 'SilentlyContinue' }
    try {
        Invoke-WebRequest -Uri $Url -OutFile $OutFile -Headers @{ "User-Agent" = $UserAgent } -TimeoutSec 120 -UseBasicParsing
    } finally {
        $ProgressPreference = $prevProg
    }
}

function Wait-ProcessWithSpinner {
    param(
        [System.Diagnostics.Process]$Process,
        [string]$Label = "処理中",
        [int]$TimeoutSec = 0
    )
    # Cache process handle before exit so Windows PowerShell 5.1 always populates $Process.ExitCode
    try { $null = $Process.Handle } catch {}
    $isTty = Test-IsInteractiveConsole
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $frames = @('|', '/', '-', '\')
    $idx = 0
    $timedOut = $false
    while (-not $Process.HasExited) {
        $sec = [int]$sw.Elapsed.TotalSeconds
        if ($TimeoutSec -gt 0 -and $sec -ge $TimeoutSec) {
            $timedOut = $true
            try { $Process.Kill() } catch {}
            break
        }
        if ($isTty) {
            $ch = $frames[$idx % $frames.Count]
            Write-Host -NoNewline ("`r  [$ch] $Label... (経過: ${sec}秒)   ") -ForegroundColor DarkCyan
            $idx++
        }
        Start-Sleep -Milliseconds 250
    }
    if ($timedOut) {
        $sw.Stop()
        if ($isTty) { Write-Host "" }
        throw "$Label がタイムアウトしました (${TimeoutSec}秒超過)。ネットワークやセキュリティソフトの干渉を確認してください。"
    }
    $Process.WaitForExit()
    try { $Process.Refresh() } catch {}
    $sw.Stop()
    $totalSec = [int][Math]::Round($sw.Elapsed.TotalSeconds)
    if ($isTty) {
        Write-Host ("`r  [OK] $Label 完了 (所要: ${totalSec}秒)          ") -ForegroundColor Green
    } else {
        Write-SetupLog "INFO" "$Label 完了 (所要: ${totalSec}秒)"
    }
    if ($null -eq $Process.ExitCode) { return 0 }
    return [int]$Process.ExitCode
}

function Test-OllamaModelInstalled {
    param(
        [string]$ModelName,
        [string]$BaseUrl = "http://127.0.0.1:11434"
    )
    if ([string]::IsNullOrWhiteSpace($ModelName)) { return $false }
    try {
        $resp = Invoke-RestMethod -Uri "$BaseUrl/api/tags" -TimeoutSec 5 -ErrorAction Stop
        if (-not $resp -or -not $resp.models) { return $false }
        $want = $ModelName.Trim().ToLowerInvariant()
        foreach ($m in @($resp.models)) {
            $mName = "$($m.name)".Trim().ToLowerInvariant()
            if ($mName -eq $want -or $mName -eq "${want}:latest") {
                return $true
            }
        }
    } catch {}
    return $false
}

function Resolve-RapidOcrTextModel {
    param(
        [string]$RequestedModel = "",
        [string]$ExistingModel = "",
        [bool]$ExistingInstalled = $false,
        [double]$RamGB = 0.0,
        [double]$VramGB = 0.0
    )
    if (-not [string]::IsNullOrWhiteSpace($RequestedModel)) {
        return $RequestedModel.Trim()
    }
    # Reuse existing configured model ONLY if it is already installed OR is not a heavy vision (*vl*) model
    if (-not [string]::IsNullOrWhiteSpace($ExistingModel)) {
        $ex = $ExistingModel.Trim()
        if ($ExistingInstalled -or ($ex -notmatch '(?i)(vl:|vision|llava|minicpm-v)')) {
            return $ex
        }
    }
    if ($RamGB -ge 12.0 -or $VramGB -ge 4.0) {
        return "qwen2.5:3b"
    }
    return "qwen2.5:1.5b"
}

function Test-SafePathForPurge {
    param([string]$TargetPath)
    if ([string]::IsNullOrWhiteSpace($TargetPath)) {
        return $false
    }
    $full = [System.IO.Path]::GetFullPath($TargetPath).TrimEnd('\')
    if ([string]::IsNullOrWhiteSpace($full) -or $full.Length -lt 6) {
        return $false
    }
    $forbidden = @(
        "C:",
        $env:SystemRoot,
        $env:ProgramFiles,
        ${env:ProgramFiles(x86)},
        $env:ProgramData,
        $env:USERPROFILE,
        "C:\Users"
    ) | Where-Object { $_ } | ForEach-Object { [System.IO.Path]::GetFullPath($_).TrimEnd('\') }

    foreach ($f in $forbidden) {
        if ($full.Equals($f, [System.StringComparison]::OrdinalIgnoreCase)) {
            return $false
        }
    }
    # Require the final leaf name to contain otokuman
    $leaf = Split-Path -Leaf $full
    if ($leaf -notmatch 'otokuman') {
        return $false
    }
    return $true
}

function Get-ConfiguredPort {
    param([string]$CfgPath)
    $port = "8080"
    if ($CfgPath -and (Test-Path $CfgPath)) {
        $listenLine = Select-String -Path $CfgPath -Pattern '^\s*listen:\s*"?([^"#\s]+)"?' | Select-Object -First 1
        if ($listenLine -and $listenLine.Matches.Count -gt 0 -and $listenLine.Matches[0].Groups.Count -gt 1) {
            $addrVal = $listenLine.Matches[0].Groups[1].Value
            if ($addrVal -match ':(\d+)$') {
                $port = $Matches[1]
            }
        }
    }
    return $port
}

function Parse-OtokumanVersionString {
    param([string]$RawOutput)
    if ([string]::IsNullOrWhiteSpace($RawOutput)) {
        return "(取得失敗)"
    }
    $trimmed = $RawOutput.Trim()
    if ($trimmed -match '^otokuman\s+(\S+)') {
        return $Matches[1]
    }
    return $trimmed
}

function Get-InstalledOtokumanVersion {
    param([string]$Dir = $InstallDir)
    $exe = Join-Path $Dir "otokuman.exe"
    if (-not (Test-Path $exe)) {
        return "(未導入)"
    }
    try {
        $out = (& $exe version 2>$null | Out-String).Trim()
        return Parse-OtokumanVersionString -RawOutput $out
    } catch {}
    return "(取得失敗)"
}

function Test-ServiceImagePathMatches {
    param([string]$ServicePathName, [string]$ExpectedExePath)
    if ([string]::IsNullOrWhiteSpace($ServicePathName) -or [string]::IsNullOrWhiteSpace($ExpectedExePath)) {
        return $false
    }
    $raw = $ServicePathName.Trim()
    $actualExe = ""
    if ($raw.StartsWith('"')) {
        $endIdx = $raw.IndexOf('"', 1)
        if ($endIdx -gt 1) {
            $actualExe = $raw.Substring(1, $endIdx - 1)
        }
    } else {
        # Match up to .exe if unquoted path contains spaces
        if ($raw -match '^(.+?\.exe)(\s|$)') {
            $actualExe = $Matches[1]
        } else {
            $actualExe = ($raw -split '\s+')[0]
        }
    }
    if ([string]::IsNullOrWhiteSpace($actualExe)) {
        return $false
    }
    try {
        $normActual = [System.IO.Path]::GetFullPath($actualExe).TrimEnd('\')
        $normExpected = [System.IO.Path]::GetFullPath($ExpectedExePath).TrimEnd('\')
        return $normActual.Equals($normExpected, [System.StringComparison]::OrdinalIgnoreCase)
    } catch {
        return $actualExe.Equals($ExpectedExePath, [System.StringComparison]::OrdinalIgnoreCase)
    }
}

function Get-ServiceBinaryPath {
    param([string]$SvcName)
    try {
        $cim = Get-CimInstance -ClassName Win32_Service -Filter "Name='$SvcName'" -ErrorAction Stop
        if ($cim -and $cim.PathName) {
            return $cim.PathName
        }
    } catch {}
    try {
        $regPath = "HKLM:\SYSTEM\CurrentControlSet\Services\$SvcName"
        if (Test-Path $regPath) {
            $props = Get-ItemProperty -Path $regPath -ErrorAction Stop
            if ($props -and $props.ImagePath) {
                return "$($props.ImagePath)"
            }
        }
    } catch {}
    return ""
}

function Get-ExeDirFromServicePath {
    param([string]$ServicePathName)
    if ([string]::IsNullOrWhiteSpace($ServicePathName)) {
        return ""
    }
    $raw = $ServicePathName.Trim()
    $actualExe = ""
    if ($raw.StartsWith('"')) {
        $endIdx = $raw.IndexOf('"', 1)
        if ($endIdx -gt 1) {
            $actualExe = $raw.Substring(1, $endIdx - 1)
        }
    } else {
        if ($raw -match '^(.+?\.exe)(\s|$)') {
            $actualExe = $Matches[1]
        } else {
            $actualExe = ($raw -split '\s+')[0]
        }
    }
    if ([string]::IsNullOrWhiteSpace($actualExe)) {
        return ""
    }
    try {
        return [System.IO.Path]::GetDirectoryName([System.IO.Path]::GetFullPath($actualExe)).TrimEnd('\')
    } catch {
        return (Split-Path -Parent $actualExe).TrimEnd('\')
    }
}

function Test-PathsEqual {
    param([string]$PathA, [string]$PathB)
    if ([string]::IsNullOrWhiteSpace($PathA) -or [string]::IsNullOrWhiteSpace($PathB)) {
        return $false
    }
    try {
        $a = [System.IO.Path]::GetFullPath($PathA).TrimEnd('\', '/')
        $b = [System.IO.Path]::GetFullPath($PathB).TrimEnd('\', '/')
        return $a.Equals($b, [System.StringComparison]::OrdinalIgnoreCase)
    } catch {
        return $PathA.TrimEnd('\', '/').Equals($PathB.TrimEnd('\', '/'), [System.StringComparison]::OrdinalIgnoreCase)
    }
}

function Update-PathEntryList {
    param(
        [string]$CurrentPath,
        [string]$Entry,
        [ValidateSet('Add', 'Remove')]
        [string]$Action = 'Add'
    )
    if ([string]::IsNullOrWhiteSpace($Entry)) {
        return "$CurrentPath"
    }
    $normTarget = $Entry.Trim().TrimEnd('\', '/')
    try { $normTarget = [System.IO.Path]::GetFullPath($normTarget).TrimEnd('\', '/') } catch {}

    $parts = New-Object System.Collections.Generic.List[string]
    $found = $false
    if (-not [string]::IsNullOrWhiteSpace($CurrentPath)) {
        foreach ($seg in ($CurrentPath -split ';')) {
            $clean = $seg.Trim()
            if ([string]::IsNullOrWhiteSpace($clean)) { continue }
            $normSeg = $clean.TrimEnd('\', '/')
            try { $normSeg = [System.IO.Path]::GetFullPath($normSeg).TrimEnd('\', '/') } catch {}
            if ($normSeg.Equals($normTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
                $found = $true
                if ($Action -eq 'Remove') {
                    continue
                }
            }
            $parts.Add($clean)
        }
    }
    if ($Action -eq 'Add' -and (-not $found)) {
        $parts.Add($normTarget)
    }
    return ($parts -join ';')
}

function Ensure-CliShimAndPath {
    param([string]$TargetDir = $InstallDir)
    if ([string]::IsNullOrWhiteSpace($TargetDir) -or (-not (Test-Path $TargetDir))) {
        return
    }
    $cmdPath = Join-Path $TargetDir "otokuman-ctl.cmd"
    $cmdContent = "@echo off`r`npowershell.exe -NoProfile -ExecutionPolicy Bypass -File `"%~dp0otokuman-ctl.ps1`" %*`r`nexit /b %ERRORLEVEL%`r`n"
    if ($PSCmdlet.ShouldProcess($cmdPath, "CLI ラッパー作成 (otokuman-ctl.cmd)")) {
        [System.IO.File]::WriteAllText($cmdPath, $cmdContent, [System.Text.Encoding]::ASCII)
    }
    $curMachinePath = [System.Environment]::GetEnvironmentVariable("Path", [System.EnvironmentVariableTarget]::Machine)
    $newMachinePath = Update-PathEntryList -CurrentPath $curMachinePath -Entry $TargetDir -Action Add
    if ($newMachinePath -ne $curMachinePath) {
        if ($PSCmdlet.ShouldProcess("Machine PATH (+ $TargetDir)", "システム PATH 登録")) {
            [System.Environment]::SetEnvironmentVariable("Path", $newMachinePath, [System.EnvironmentVariableTarget]::Machine)
            Write-SetupLog "INFO" "システム PATH に $TargetDir を登録しました（新しい PowerShell からどこでも 'otokuman-ctl --status' 等を実行できます）。"
        }
    }
}

function Remove-CliShimAndPath {
    param([string]$TargetDir = $InstallDir)
    $cmdPath = Join-Path $TargetDir "otokuman-ctl.cmd"
    if (Test-Path $cmdPath) {
        if ($PSCmdlet.ShouldProcess($cmdPath, "CLI ラッパー削除 (otokuman-ctl.cmd)")) {
            Remove-Item -Path $cmdPath -Force -ErrorAction SilentlyContinue
        }
    }
    $curMachinePath = [System.Environment]::GetEnvironmentVariable("Path", [System.EnvironmentVariableTarget]::Machine)
    $newMachinePath = Update-PathEntryList -CurrentPath $curMachinePath -Entry $TargetDir -Action Remove
    if ($newMachinePath -ne $curMachinePath) {
        if ($PSCmdlet.ShouldProcess("Machine PATH (- $TargetDir)", "システム PATH 解除")) {
            [System.Environment]::SetEnvironmentVariable("Path", $newMachinePath, [System.EnvironmentVariableTarget]::Machine)
        }
    }
}

function Register-TrayAutoStart {
    param([string]$TargetDir = $InstallDir)
    if ($NoTray) { return }
    $trayExe = Join-Path $TargetDir "otokuman-tray.exe"
    if (-not (Test-Path $trayExe)) { return }
    $runKey = "HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Run"
    $val = "`"$trayExe`""
    if ($PSCmdlet.ShouldProcess("$runKey\otokuman-tray", "タスクトレイ自動起動登録 ($val)")) {
        if (-not (Test-Path $runKey)) {
            New-Item -Path $runKey -Force | Out-Null
        }
        Set-ItemProperty -Path $runKey -Name "otokuman-tray" -Value $val
        Write-SetupLog "INFO" "タスクトレイ常駐アプリ (otokuman-tray.exe) を Windows ログオン時自動起動に登録しました。"
    }
}

function Unregister-TrayAutoStart {
    $runKey = "HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Run"
    if (Test-Path $runKey) {
        $prop = Get-ItemProperty -Path $runKey -Name "otokuman-tray" -ErrorAction SilentlyContinue
        if ($prop) {
            if ($PSCmdlet.ShouldProcess("$runKey\otokuman-tray", "タスクトレイ自動起動解除")) {
                Remove-ItemProperty -Path $runKey -Name "otokuman-tray" -ErrorAction SilentlyContinue
                Write-SetupLog "INFO" "タスクトレイ常駐アプリの自動起動登録を解除しました。"
            }
        }
    }
}

function Start-OtokumanTray {
    param([string]$TargetDir = $InstallDir)
    if ($NoTray -or $WhatIfPreference) { return }
    if ($env:GITHUB_ACTIONS -or $env:CI) { return }
    if (-not [Environment]::UserInteractive) { return }
    $trayExe = Join-Path $TargetDir "otokuman-tray.exe"
    if (-not (Test-Path $trayExe)) { return }
    $running = @(Get-Process -Name "otokuman-tray" -ErrorAction SilentlyContinue)
    if ($running.Count -gt 0) { return }
    try {
        Start-Process -FilePath $trayExe -WorkingDirectory $TargetDir | Out-Null
        Write-SetupLog "INFO" "タスクトレイ常駐アプリを起動しました ($trayExe)。"
    } catch {
        Write-SetupLog "WARN" "タスクトレイ常駐アプリの起動に失敗しました: $($_.Exception.Message)"
    }
}

function Warn-IfUserProfileInstallDir {
    param([string]$TargetDir = $InstallDir)
    if ([string]::IsNullOrWhiteSpace($TargetDir)) { return }
    $norm = $TargetDir.TrimEnd('\', '/')
    try { $norm = [System.IO.Path]::GetFullPath($norm).TrimEnd('\', '/') } catch {}
    $riskyPrefixes = @()
    if ($env:USERPROFILE) { $riskyPrefixes += $env:USERPROFILE }
    if ($env:TEMP) { $riskyPrefixes += $env:TEMP }
    foreach ($p in $riskyPrefixes) {
        try {
            $np = [System.IO.Path]::GetFullPath($p).TrimEnd('\', '/')
            if ($norm.Equals($np, [System.StringComparison]::OrdinalIgnoreCase) -or $norm.StartsWith($np + '\', [System.StringComparison]::OrdinalIgnoreCase)) {
                Write-SetupLog "WARN" "配置先 ($TargetDir) がユーザープロファイルまたは一時フォルダ配下です。Windows サービス ($ServiceAccount) からアクセスできない場合があるため、C:\Program Files\otokuman 等の共有可能なパスへの配置を推奨します。"
                break
            }
        } catch {}
    }
}

function Assert-NoConflictingServiceInstallDir {
    $svcPath = Get-ServiceBinaryPath -SvcName $WebappServiceName
    if ([string]::IsNullOrWhiteSpace($svcPath)) { return }
    $svcDir = Get-ExeDirFromServicePath -ServicePathName $svcPath
    if ([string]::IsNullOrWhiteSpace($svcDir)) { return }
    if (-not (Test-PathsEqual -PathA $svcDir -PathB $InstallDir)) {
        Write-Host ""
        Write-Host "【エラー】すでに別フォルダ ($svcDir) で otokuman サービスが稼働・登録されています。" -ForegroundColor Red
        Write-Host "  実行ファイルや管理スクリプトが複数箇所に増殖するのを防ぐため、現在のフォルダ ($InstallDir) での実行を中止しました。" -ForegroundColor Red
        Write-Host ""
        Write-Host "  ・既存の環境を更新・管理する場合:" -ForegroundColor Yellow
        Write-Host "      cd `"$svcDir`"" -ForegroundColor Yellow
        Write-Host "      .\otokuman-ctl.ps1 --upgrade" -ForegroundColor Yellow
        Write-Host "  ・配置先を $InstallDir へ移行する場合（データは C:\ProgramData\otokuman に保持されます）:" -ForegroundColor Yellow
        Write-Host "      1. まず旧環境でアンインストールを実行:  & `"$svcDir\otokuman-ctl.ps1`" --uninstall" -ForegroundColor Yellow
        Write-Host "      2. その後、新しい配置先 ($InstallDir) で再セットアップを実行してください。" -ForegroundColor Yellow
        Write-Host ""
        exit 1
    }
}

function Sync-UpdateStateAfterUpgrade {
    param([string]$StateFilePath, [string]$InstalledTag)
    if ([string]::IsNullOrWhiteSpace($StateFilePath) -or [string]::IsNullOrWhiteSpace($InstalledTag)) {
        return
    }
    $dir = Split-Path -Parent $StateFilePath
    if ($dir -and -not (Test-Path $dir)) {
        return
    }
    $nowStr = (Get-Date).ToString("yyyy-MM-ddTHH:mm:ss+09:00")
    $state = [ordered]@{
        status         = "committed"
        maintenance    = $false
        target_version = $InstalledTag
        latest_version = $InstalledTag
        last_check_at  = $nowStr
        last_result    = "otokuman-ctl.ps1 -ForceUpgrade により $InstalledTag へ更新しました"
        updated_at     = $nowStr
    }
    $json = $state | ConvertTo-Json -Depth 4
    [System.IO.File]::WriteAllText($StateFilePath, $json, (New-Object System.Text.UTF8Encoding($false)))
}

function Get-PortListeners {
    param([int]$Port)
    $results = @()
    if (Get-Command Get-NetTCPConnection -ErrorAction SilentlyContinue) {
        try {
            $conns = @(Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)
            $pids = @($conns | Select-Object -ExpandProperty OwningProcess -Unique | Where-Object { $_ -and $_ -gt 0 })
            foreach ($procId in $pids) {
                $pName = "(不明)"
                $pPath = "(取得不可)"
                try {
                    $p = Get-Process -Id $procId -ErrorAction Stop
                    $pName = $p.ProcessName
                    try { if ($p.Path) { $pPath = $p.Path } } catch {}
                } catch {}
                $results += [PSCustomObject]@{
                    PID  = $procId
                    Name = $pName
                    Path = $pPath
                }
            }
        } catch {}
    }
    return $results
}

function Test-IsOtokumanProcess {
    param(
        [string]$ProcessName,
        [string]$ProcessPath = "",
        [string]$TargetInstallDir = $InstallDir,
        [string]$ScriptRootDir = "",
        [switch]$IncludeTray
    )
    if ([string]::IsNullOrWhiteSpace($ProcessName)) { return $false }

    # Keep otokuman-tray running during normal -Stop / -Restart so tray UI stays alive;
    # stop it only when -IncludeTray is explicitly requested (upgrade / uninstall / deploy).
    if ($ProcessName -ieq 'otokuman-tray') {
        return [bool]$IncludeTray
    }

    # otokuman* is unique to this application
    if ($ProcessName -match '^otokuman([-_].*)?$') {
        return $true
    }

    # updater* is a generic name used by third-party software (e.g. Acronis, Adobe, Google);
    # ONLY match updater processes whose executable path belongs to otokuman.
    if ($ProcessName -match '^updater([-_].*)?$') {
        if ([string]::IsNullOrWhiteSpace($ProcessPath)) {
            return $false
        }
        $normPath = $ProcessPath.Trim()
        try { $normPath = [System.IO.Path]::GetFullPath($normPath) } catch {}

        $allowedDirs = @()
        if (-not [string]::IsNullOrWhiteSpace($TargetInstallDir)) { $allowedDirs += $TargetInstallDir }
        if (-not [string]::IsNullOrWhiteSpace($ScriptRootDir)) { $allowedDirs += $ScriptRootDir }
        foreach ($d in $allowedDirs) {
            try {
                $normDir = [System.IO.Path]::GetFullPath($d).TrimEnd('\') + '\'
                if ($normPath.StartsWith($normDir, [System.StringComparison]::OrdinalIgnoreCase)) {
                    return $true
                }
            } catch {}
        }
        if ($normPath -match '(?i)[\\/]otokuman([^\\/]*[\\/]|$)') {
            return $true
        }
        return $false
    }

    return $false
}

function Get-OtokumanProcesses {
    param(
        [string]$FilterName = "",
        [switch]$IncludeTray
    )
    $rootDir = if ($PSScriptRoot) { $PSScriptRoot } else { "" }
    $matched = @()
    $all = @(Get-Process -ErrorAction SilentlyContinue | Where-Object {
        $_.ProcessName -match '^(otokuman|updater)([-_].*)?$'
    })
    foreach ($p in $all) {
        if ($FilterName -and ($p.ProcessName -notmatch "^${FilterName}([-_].*)?$")) {
            continue
        }
        $pPath = ""
        try { if ($p.Path) { $pPath = $p.Path } } catch {}
        if (Test-IsOtokumanProcess -ProcessName $p.ProcessName -ProcessPath $pPath -TargetInstallDir $InstallDir -ScriptRootDir $rootDir -IncludeTray:$IncludeTray) {
            $matched += $p
        }
    }
    return $matched
}

function Stop-OtokumanRuntime {
    param(
        [string]$CfgPath = (Join-Path $DataDir "config.yaml"),
        [switch]$IncludeTray
    )

    foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if ($svcObj -and ($svcObj.Status -ne 'Stopped')) {
            if ($PSCmdlet.ShouldProcess($svcName, "Windows サービス停止")) {
                Write-SetupLog "INFO" "サービス ($svcName) を停止します..."
                Stop-Service -Name $svcName -Force -ErrorAction SilentlyContinue
                try {
                    $svcObj.Refresh()
                    $svcObj.WaitForStatus([System.ServiceProcess.ServiceControllerStatus]::Stopped, [TimeSpan]::FromSeconds(15))
                } catch {}
            }
        }
    }

    # Stop only otokuman-owned otokuman*/updater* processes (never touch unrelated third-party updater.exe)
    $allProcs = @(Get-OtokumanProcesses -IncludeTray:$IncludeTray)
    foreach ($p in $allProcs) {
        $pPath = "(不明)"
        try { if ($p.Path) { $pPath = $p.Path } } catch {}
        if ($PSCmdlet.ShouldProcess("$($p.ProcessName) (PID=$($p.Id))", "残存プロセス終了")) {
            Write-SetupLog "INFO" "稼働中のプロセスを終了します: $($p.ProcessName) (PID=$($p.Id), Path=$pPath)"
            Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
        }
    }

    # Also check if any otokuman-related process is still listening on the configured HTTP port
    $portNum = [int](Get-ConfiguredPort -CfgPath $CfgPath)
    $listeners = @(Get-PortListeners -Port $portNum)
    foreach ($l in $listeners) {
        if ($l.Name -match 'otokuman' -or $l.Path -match 'otokuman') {
            if ($PSCmdlet.ShouldProcess("$($l.Name) (PID=$($l.PID))", "ポート $portNum 占有プロセスの終了")) {
                Write-SetupLog "INFO" "ポート $portNum を使用していた $($l.Name) (PID=$($l.PID), Path=$($l.Path)) を終了します..."
                Stop-Process -Id $l.PID -Force -ErrorAction SilentlyContinue
            }
        } else {
            Write-SetupLog "WARN" "ポート $portNum は別プロセスが使用中です: $($l.Name) (PID=$($l.PID), Path=$($l.Path))"
        }
    }

    if (-not $WhatIfPreference) {
        for ($i = 0; $i -lt 15; $i++) {
            $left = @(Get-OtokumanProcesses -IncludeTray:$IncludeTray)
            if ($left.Count -eq 0) { break }
            Start-Sleep -Milliseconds 300
        }
    }
}

function Ensure-DataDirectoriesAndACLs {
    $dataSubDirs = @(
        $DataDir,
        (Join-Path $DataDir "uploads"),
        (Join-Path $DataDir "uploads\images"),
        (Join-Path $DataDir "uploads\tmp"),
        (Join-Path $DataDir "backups"),
        (Join-Path $DataDir "logs"),
        (Join-Path $DataDir "update")
    )
    foreach ($d in $dataSubDirs) {
        if (-not (Test-Path $d)) {
            if ($PSCmdlet.ShouldProcess($d, "ディレクトリ作成")) {
                New-Item -ItemType Directory -Path $d -Force | Out-Null
            }
        }
    }
    if (-not (Test-Path $InstallDir)) {
        if ($PSCmdlet.ShouldProcess($InstallDir, "INSTALL_DIR 作成")) {
            New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
        }
    }
    if ($PSCmdlet.ShouldProcess($DataDir, "DATA_DIR 最小権限 ACL 設定")) {
        icacls $DataDir /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F" "${ServiceAccount}:(OI)(CI)M" | Out-Null
    }
    if ($PSCmdlet.ShouldProcess($InstallDir, "INSTALL_DIR ACL 設定（管理者書込＋サービス・一般ユーザー読取実行）")) {
        icacls $InstallDir /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F" "${ServiceAccount}:(OI)(CI)RX" "Users:(OI)(CI)RX" | Out-Null
    }
}

function Ensure-ServicesRegistered {
    param([switch]$ForceReRegister)
    $webappExe = Join-Path $InstallDir "otokuman.exe"
    $updaterExe = Join-Path $InstallDir "updater.exe"

    # Webapp service: register if missing, OR re-register if pointing to a wrong path or ForceReRegister is set
    if (Test-Path $webappExe) {
        $existingWeb = Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue
        $needRegisterWeb = (-not $existingWeb)
        if ($existingWeb) {
            $curPath = Get-ServiceBinaryPath -SvcName $WebappServiceName
            $pathMismatch = ($curPath -and (-not (Test-ServiceImagePathMatches -ServicePathName $curPath -ExpectedExePath $webappExe)))
            if ($ForceReRegister -or $pathMismatch) {
                $reason = if ($pathMismatch) { "登録先パスが異なるため ($curPath -> $webappExe)" } else { "-ForceUpgrade によるサービス再構成のため" }
                Write-SetupLog "INFO" "サービス ($WebappServiceName) を再登録します: $reason"
                if ($PSCmdlet.ShouldProcess($WebappServiceName, "otokuman サービス再登録")) {
                    if ($existingWeb.Status -ne 'Stopped') {
                        Stop-Service -Name $WebappServiceName -Force -ErrorAction SilentlyContinue
                        try { $existingWeb.Refresh(); $existingWeb.WaitForStatus([System.ServiceProcess.ServiceControllerStatus]::Stopped, [TimeSpan]::FromSeconds(15)) } catch {}
                    }
                    sc.exe delete $WebappServiceName | Out-Null
                    for ($w = 0; $w -lt 10; $w++) {
                        Start-Sleep -Milliseconds 500
                        if (-not (Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue)) { break }
                    }
                    $needRegisterWeb = $true
                }
            }
        }
        if ($needRegisterWeb) {
            if ($PSCmdlet.ShouldProcess($WebappServiceName, "otokuman Windows サービス登録 ($webappExe)")) {
                & $webappExe install --user $ServiceAccount
                if ($LASTEXITCODE -ne 0) {
                    throw "otokuman Windows サービスの登録に失敗しました (exit code: $LASTEXITCODE)。"
                }
                sc.exe failure $WebappServiceName reset= 86400 actions= restart/5000/restart/15000/restart/30000 | Out-Null
            }
        }
    }

    # Updater service: register if missing, OR re-register if pointing to a wrong path or ForceReRegister is set
    if (Test-Path $updaterExe) {
        $existingUpd = Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue
        $needRegisterUpd = (-not $existingUpd)
        if ($existingUpd) {
            $curPath = Get-ServiceBinaryPath -SvcName $UpdaterServiceName
            $pathMismatch = ($curPath -and (-not (Test-ServiceImagePathMatches -ServicePathName $curPath -ExpectedExePath $updaterExe)))
            if ($ForceReRegister -or $pathMismatch) {
                $reason = if ($pathMismatch) { "登録先パスが異なるため ($curPath -> $updaterExe)" } else { "-ForceUpgrade によるサービス再構成のため" }
                Write-SetupLog "INFO" "サービス ($UpdaterServiceName) を再登録します: $reason"
                if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "updater サービス再登録")) {
                    if ($existingUpd.Status -ne 'Stopped') {
                        Stop-Service -Name $UpdaterServiceName -Force -ErrorAction SilentlyContinue
                        try { $existingUpd.Refresh(); $existingUpd.WaitForStatus([System.ServiceProcess.ServiceControllerStatus]::Stopped, [TimeSpan]::FromSeconds(15)) } catch {}
                    }
                    sc.exe delete $UpdaterServiceName | Out-Null
                    for ($w = 0; $w -lt 10; $w++) {
                        Start-Sleep -Milliseconds 500
                        if (-not (Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue)) { break }
                    }
                    $needRegisterUpd = $true
                }
            }
        }
        if ($needRegisterUpd) {
            if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "updater Windows サービス登録 ($updaterExe)")) {
                & $updaterExe install
                if ($LASTEXITCODE -ne 0) {
                    throw "updater Windows サービスの登録に失敗しました (exit code: $LASTEXITCODE)。"
                }
                sc.exe failure $UpdaterServiceName reset= 86400 actions= restart/5000/restart/15000/restart/30000 | Out-Null
            }
        }
    }
}

function Get-ConfiguredScheme {
    param([string]$CfgPath)
    if ($CfgPath -and (Test-Path $CfgPath)) {
        try {
            $lines = Get-Content -Path $CfgPath -Encoding UTF8 -ErrorAction SilentlyContinue
            $inServer = $false
            $inTls = $false
            $tlsIndent = -1
            foreach ($line in $lines) {
                if ($line -match '^\s*#' -or [string]::IsNullOrWhiteSpace($line)) { continue }
                if ($line -match '^server:\s*$') { $inServer = $true; $inTls = $false; continue }
                if ($inServer -and $line -match '^\S') { $inServer = $false; $inTls = $false }
                if ($inServer -and $line -match '^(\s+)tls:\s*$') {
                    $inTls = $true
                    $tlsIndent = $Matches[1].Length
                    continue
                }
                if ($inTls) {
                    if ($line -match '^(\s*)\S' -and $Matches[1].Length -le $tlsIndent) {
                        $inTls = $false
                        continue
                    }
                    if ($line -match '^\s+enabled:\s*(true|false)\b') {
                        if ($Matches[1].ToLowerInvariant() -eq 'true') { return 'https' }
                        return 'http'
                    }
                }
            }
        } catch {}
    }
    return "http"
}

function Invoke-LocalOtokumanJson {
    param(
        [string]$Uri,
        [int]$TimeoutSec = 3
    )
    if ($Uri -like 'https://127.0.0.1:*' -or $Uri -like 'https://localhost:*') {
        if ($PSVersionTable.PSVersion.Major -ge 7) {
            return Invoke-RestMethod -Uri $Uri -TimeoutSec $TimeoutSec -SkipCertificateCheck
        }
        $prevCallback = [System.Net.ServicePointManager]::ServerCertificateValidationCallback
        try {
            [System.Net.ServicePointManager]::ServerCertificateValidationCallback = { $true }
            return Invoke-RestMethod -Uri $Uri -TimeoutSec $TimeoutSec
        } finally {
            [System.Net.ServicePointManager]::ServerCertificateValidationCallback = $prevCallback
        }
    }
    return Invoke-RestMethod -Uri $Uri -TimeoutSec $TimeoutSec
}

function Wait-HealthCheck {
    param([string]$CfgPath, [string]$ExpectedVersion = "", [int]$TimeoutSeconds = 15)
    $port = Get-ConfiguredPort -CfgPath $CfgPath
    $scheme = Get-ConfiguredScheme -CfgPath $CfgPath
    $hz = $null
    for ($i = 0; $i -lt $TimeoutSeconds; $i++) {
        try {
            $hz = Invoke-LocalOtokumanJson -Uri "${scheme}://127.0.0.1:$port/healthz" -TimeoutSec 2
            if ($hz) { break }
        } catch {}
        Start-Sleep -Seconds 1
    }

    $liveVer = ""
    if ($hz) {
        $stStr = ""
        try { $liveVer = "$($hz.version)" } catch {}
        try { $stStr = "$($hz.status)" } catch {}
        Write-SetupLog "INFO" "ヘルスチェック OK (/healthz status=$stStr, version=$liveVer)"
        if ($ExpectedVersion -and ($liveVer -ne $ExpectedVersion)) {
            Write-SetupLog "ERROR" "稼働中バージョン ($liveVer) が期待 ($ExpectedVersion) と一致しません！"
        }
    } else {
        Write-SetupLog "WARN" "${scheme}://127.0.0.1:$port/healthz から応答がありません（config.yaml の設定またはイベントログを確認してください）。"
    }

    try {
        $rz = Invoke-LocalOtokumanJson -Uri "${scheme}://127.0.0.1:$port/readyz" -TimeoutSec 3
        if ($rz) {
            Write-SetupLog "INFO" "レディネス確認: ocr_ready=$($rz.ocr_ready) ($($rz.ocr_detail))"
        }
    } catch {}

    return $liveVer
}

function Show-VersionSummary {
    param([string]$BeforeVersion = "", [string]$CfgPath = "", [string]$ExpectedVersion = "")

    $exe = Join-Path $InstallDir "otokuman.exe"
    $binFull = "(未導入)"
    $binShort = "(未導入)"
    if (Test-Path $exe) {
        try {
            $binFull = (& $exe version 2>$null | Out-String).Trim()
            $binShort = Parse-OtokumanVersionString -RawOutput $binFull
        } catch {
            $binFull = "(取得失敗)"
            $binShort = "(取得失敗)"
        }
    }

    $svcPath = Get-ServiceBinaryPath -SvcName $WebappServiceName
    $port = Get-ConfiguredPort -CfgPath $CfgPath
    $scheme = Get-ConfiguredScheme -CfgPath $CfgPath
    $liveVer = "(応答なし)"
    try {
        $hz = Invoke-LocalOtokumanJson -Uri "${scheme}://127.0.0.1:$port/healthz" -TimeoutSec 3
        if ($hz -and $hz.version) {
            $liveVer = "$($hz.version)"
        }
    } catch {}

    Write-Host ""
    Write-Host "============================================================" -ForegroundColor Cyan
    Write-Host "otokuman バージョン確認 (otokuman-ctl.ps1 $ScriptVersion):" -ForegroundColor Cyan
    if ($BeforeVersion) {
        Write-Host "  更新前バージョン         : $BeforeVersion"
    }
    Write-Host "  インストール済みバイナリ : $binFull"
    if ($svcPath) {
        Write-Host "  サービス登録先パス       : $svcPath"
    }
    $matched = $true
    if ($ExpectedVersion) {
        if ($liveVer -eq $ExpectedVersion -and $binShort -eq $ExpectedVersion) {
            Write-Host "  稼働中サービス (/healthz): $liveVer  [更新確認 OK]" -ForegroundColor Green
        } else {
            Write-Host "  稼働中サービス (/healthz): $liveVer  [エラー: 期待 $ExpectedVersion と不一致]" -ForegroundColor Red
            $matched = $false
        }
    } elseif ($liveVer -ne "(応答なし)" -and $binShort -eq $liveVer) {
        Write-Host "  稼働中サービス (/healthz): $liveVer  [一致 OK]" -ForegroundColor Green
    } else {
        Write-Host "  稼働中サービス (/healthz): $liveVer" -ForegroundColor Yellow
    }
    Write-Host "============================================================" -ForegroundColor Cyan

    return [PSCustomObject]@{
        BinaryVersion = $binShort
        LiveVersion   = $liveVer
        Matched       = $matched
    }
}

function Start-OtokumanServices {
    param([string]$CfgPath, [string]$ExpectedVersion = "", [switch]$ForceReRegister)
    Ensure-ServicesRegistered -ForceReRegister:$ForceReRegister

    # Clear stray manually-started otokuman-owned processes before starting Windows services
    foreach ($procName in @("otokuman", "updater")) {
        $svcName = if ($procName -eq "otokuman") { $WebappServiceName } else { $UpdaterServiceName }
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if (-not $svcObj -or $svcObj.Status -ne 'Running') {
            $stray = @(Get-OtokumanProcesses -FilterName $procName)
            foreach ($p in $stray) {
                if ($PSCmdlet.ShouldProcess("$($p.ProcessName) (PID=$($p.Id))", "手動起動プロセスの終了")) {
                    Write-SetupLog "INFO" "サービス外で起動していた $($p.ProcessName) (PID=$($p.Id)) を終了します..."
                    Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
                }
            }
        }
    }

    foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if (-not $svcObj) {
            Write-SetupLog "WARN" "サービス ($svcName) が登録されていません。先に '.\otokuman-ctl.ps1' を実行してください。"
            continue
        }
        if ($PSCmdlet.ShouldProcess($svcName, "Windows サービス起動")) {
            try {
                if ($svcObj.Status -eq 'Running') {
                    Restart-Service -Name $svcName -Force -ErrorAction Stop
                } else {
                    Start-Service -Name $svcName -ErrorAction Stop
                }
                $svcObj.Refresh()
                $svcObj.WaitForStatus([System.ServiceProcess.ServiceControllerStatus]::Running, [TimeSpan]::FromSeconds(15))
                Write-SetupLog "INFO" "サービス ($svcName) を起動しました (Status=$($svcObj.Status))。"
            } catch {
                Write-SetupLog "WARN" "サービス ($svcName) の起動に失敗しました: $($_.Exception.Message)"
            }
        }
    }

    if (-not $WhatIfPreference) {
        [void](Wait-HealthCheck -CfgPath $CfgPath -ExpectedVersion $ExpectedVersion)
    }
}

function Restart-OtokumanServices {
    param([string]$CfgPath, [string]$ExpectedVersion = "", [switch]$ForceReRegister)
    Stop-OtokumanRuntime -CfgPath $CfgPath
    Start-OtokumanServices -CfgPath $CfgPath -ExpectedVersion $ExpectedVersion -ForceReRegister:$ForceReRegister
}

function Show-OtokumanStatus {
    param([string]$CfgPath)
    $binVer = Get-InstalledOtokumanVersion
    Write-Host ""
    Write-Host "---------------- otokuman サービス・稼働状況 (otokuman-ctl.ps1 $ScriptVersion) ----------------"
    Write-Host "  デプロイ先 (INSTALL_DIR): $InstallDir"
    Write-Host "  導入済みバイナリ     : $binVer ($InstallDir\otokuman.exe)"
    $svcDirCheck = Get-ExeDirFromServicePath -ServicePathName (Get-ServiceBinaryPath -SvcName $WebappServiceName)
    if ($svcDirCheck -and (-not (Test-PathsEqual -PathA $svcDirCheck -PathB $InstallDir))) {
        Write-Host "  【警告】登録済みサービスの実体 ($svcDirCheck) とこのフォルダ ($InstallDir) が一致していません！" -ForegroundColor Yellow
    }
    foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if ($svcObj) {
            $stType = ""
            try { $stType = " / StartType=$($svcObj.StartType)" } catch {}
            $sPath = Get-ServiceBinaryPath -SvcName $svcName
            $pathInfo = if ($sPath) { " / Path=$sPath" } else { "" }
            Write-Host "  サービス $svcName : $($svcObj.Status)$stType$pathInfo"
        } else {
            Write-Host "  サービス $svcName : 未登録"
        }
    }
    $procs = @(Get-OtokumanProcesses)
    if ($procs.Count -eq 0) {
        Write-Host "  稼働中プロセス       : なし"
    } else {
        foreach ($p in $procs) {
            $pPath = "(管理者権限なし/不明)"
            try { if ($p.Path) { $pPath = $p.Path } } catch {}
            Write-Host "  稼働中プロセス       : $($p.ProcessName) (PID=$($p.Id)) -> $pPath"
        }
    }

    $port = Get-ConfiguredPort -CfgPath $CfgPath
    $scheme = Get-ConfiguredScheme -CfgPath $CfgPath
    $listeners = @(Get-PortListeners -Port ([int]$port))
    foreach ($l in $listeners) {
        Write-Host "  ポート $port 待ち受け : $($l.Name) (PID=$($l.PID)) -> $($l.Path)"
    }
    try {
        $hz = Invoke-LocalOtokumanJson -Uri "${scheme}://127.0.0.1:$port/healthz" -TimeoutSec 3
        Write-Host "  /healthz 応答        : OK (status=$($hz.status), version=$($hz.version))"
    } catch {
        Write-Host "  /healthz 応答        : 応答なし (${scheme}://127.0.0.1:$port/healthz)"
    }
    try {
        $rz = Invoke-LocalOtokumanJson -Uri "${scheme}://127.0.0.1:$port/readyz" -TimeoutSec 3
        Write-Host "  /readyz 応答         : db_ok=$($rz.db_ok), ocr_ready=$($rz.ocr_ready) ($($rz.ocr_detail))"
    } catch {
        Write-Host "  /readyz 応答         : 応答なし"
    }
    Write-Host "--------------------------------------------------------------------------------------"
    Show-AccessURLs $CfgPath
}

function Show-AccessURLs {
    param([string]$CfgPath)
    $listenAddr = "0.0.0.0:8080"
    if ($CfgPath -and (Test-Path $CfgPath)) {
        $listenLine = Select-String -Path $CfgPath -Pattern '^\s*listen:\s*"?([^"#\s]+)"?' | Select-Object -First 1
        if ($listenLine -and $listenLine.Matches.Count -gt 0 -and $listenLine.Matches[0].Groups.Count -gt 1) {
            $listenAddr = $listenLine.Matches[0].Groups[1].Value
        }
    }
    $port = "8080"
    if ($listenAddr -match ':(\d+)$') { $port = $Matches[1] }
    $scheme = Get-ConfiguredScheme -CfgPath $CfgPath

    Write-Host ""
    Write-Host "============================================================"
    Write-Host "otokuman アクセス URL:"
    Write-Host "  この PC から : ${scheme}://127.0.0.1:$port/"
    if ($listenAddr -match '^(0\.0\.0\.0|\[::\]|):') {
        $lanIPs = @(Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
            Where-Object {
                $_.IPAddress -ne '127.0.0.1' -and
                $_.IPAddress -notlike '169.254.*' -and
                $_.PrefixOrigin -ne 'WellKnown'
            } | Select-Object -ExpandProperty IPAddress -Unique)
        foreach ($ip in $lanIPs) {
            Write-Host "  LAN 内から   : ${scheme}://${ip}:$port/"
        }
    } else {
        Write-Host "  指定アドレス : ${scheme}://$listenAddr/"
    }
    Write-Host "  設定ファイル : $CfgPath"
    Write-Host "============================================================"
}

function Set-LanFirewallRule {
    # Remove legacy block rule if present from older versions
    $legacy = Get-NetFirewallRule -DisplayName $LegacyBlockFirewallRule -ErrorAction SilentlyContinue
    if ($legacy) {
        if ($PSCmdlet.ShouldProcess($LegacyBlockFirewallRule, "旧ブロック規則の削除")) {
            Remove-NetFirewallRule -DisplayName $LegacyBlockFirewallRule
        }
    }
    if (-not (Get-NetFirewallRule -DisplayName $FirewallRuleName -ErrorAction SilentlyContinue)) {
        if ($PSCmdlet.ShouldProcess($FirewallRuleName, "LAN 内 (LocalSubnet) ポート 8080 許可規則作成")) {
            New-NetFirewallRule -DisplayName $FirewallRuleName -Direction Inbound -Protocol TCP -LocalPort 8080 -RemoteAddress LocalSubnet -Action Allow | Out-Null
        }
    }
}

function Find-OllamaExe {
    $cmd = Get-Command ollama -ErrorAction SilentlyContinue
    if ($cmd -and $cmd.Source -and (Test-Path $cmd.Source)) {
        return $cmd.Source
    }
    $candidates = @(
        (Join-Path $env:LOCALAPPDATA "Programs\Ollama\ollama.exe"),
        (Join-Path $env:ProgramFiles "Ollama\ollama.exe")
    )
    foreach ($p in $candidates) {
        if ($p -and (Test-Path $p)) {
            return $p
        }
    }
    return $null
}

function Get-RecommendedOcrModel {
    param([string]$ModelsDir)

    $ramGB = 0.0
    try {
        $cs = Get-CimInstance -ClassName Win32_ComputerSystem -ErrorAction Stop
        if ($cs -and $cs.TotalPhysicalMemory) {
            $ramGB = [math]::Round(($cs.TotalPhysicalMemory / 1GB), 1)
        }
    } catch {}

    $cpuName = "不明"
    try {
        $cpu = @(Get-CimInstance -ClassName Win32_Processor -ErrorAction Stop) | Select-Object -First 1
        if ($cpu -and $cpu.Name) { $cpuName = $cpu.Name.Trim() }
    } catch {}

    $gpuNames = @()
    $maxVramGB = 0.0
    try {
        $gpus = @(Get-CimInstance -ClassName Win32_VideoController -ErrorAction Stop)
        foreach ($g in $gpus) {
            if ($g.Name) { $gpuNames += $g.Name.Trim() }
            if ($g.AdapterRAM) {
                $v = [math]::Round(($g.AdapterRAM / 1GB), 1)
                if ($v -gt $maxVramGB) { $maxVramGB = $v }
            }
        }
    } catch {}

    # Check actual VRAM for NVIDIA GPUs (Win32_VideoController AdapterRAM caps at 4GB)
    if (Get-Command nvidia-smi -ErrorAction SilentlyContinue) {
        try {
            $nvOut = & nvidia-smi --query-gpu=memory.total --format=csv,noheader,nounits 2>$null
            foreach ($line in @($nvOut)) {
                $mb = 0
                if ([int]::TryParse(($line.ToString().Trim()), [ref]$mb)) {
                    $gb = [math]::Round(($mb / 1024.0), 1)
                    if ($gb -gt $maxVramGB) { $maxVramGB = $gb }
                }
            }
        } catch {}
    }

    $freeDiskGB = 0.0
    try {
        $rootDrive = [System.IO.Path]::GetPathRoot([System.IO.Path]::GetFullPath($ModelsDir))
        $driveLetter = $rootDrive.TrimEnd('\', ':')
        $drv = Get-PSDrive -Name $driveLetter -ErrorAction Stop
        if ($drv -and $null -ne $drv.Free) {
            $freeDiskGB = [math]::Round(($drv.Free / 1GB), 1)
        }
    } catch {}

    $hasIntelGpu = (@($gpuNames | Where-Object { $_ -match 'Intel|Arc|Iris|UHD' })).Count -gt 0
    $hasDiscreteGpu = (@($gpuNames | Where-Object { $_ -match 'NVIDIA|GeForce|RTX|Radeon RX' })).Count -gt 0

    $model = ""
    $reason = ""
    if ($freeDiskGB -gt 0 -and $freeDiskGB -lt 5.0) {
        throw "モデル保存先 ($ModelsDir) の空き容量が不足しています (${freeDiskGB} GB)。最低 5GB 以上の空き容量を確保してください。"
    } elseif (($ramGB -ge 24.0 -or $maxVramGB -ge 8.0) -and ($freeDiskGB -eq 0 -or $freeDiskGB -ge 10.0)) {
        $model = "qwen2.5vl:7b"
        $reason = "メモリ ${ramGB}GB / GPU環境十分なため、日本語優待券の読み取り精度が高い 7B VLM を選択"
    } elseif ($ramGB -ge 12.0 -or $maxVramGB -ge 4.0) {
        $model = "qwen2.5vl:3b"
        $reason = "メモリ ${ramGB}GB 向けに、軽量かつ日本語 OCR 精度と速度のバランスが良い 3B VLM を選択"
    } else {
        $model = "gemma3:4b"
        $reason = "省メモリ環境 (${ramGB}GB) 向けに小型マルチモーダルモデルを選択"
    }

    return [PSCustomObject]@{
        CpuName        = $cpuName
        RamGB          = $ramGB
        GpuSummary     = if ($gpuNames.Count -gt 0) { $gpuNames -join " / " } else { "検出なし" }
        VramGB         = $maxVramGB
        FreeDiskGB     = $freeDiskGB
        HasIntelGpu    = $hasIntelGpu
        HasDiscreteGpu = $hasDiscreteGpu
        Model          = $model
        Reason         = $reason
    }
}

function Get-ConfigOcrIndent {
    param([string[]]$Lines)
    $inOcr = $false
    $anchorIndent = ""
    $providerIndent = ""
    $firstIndent = ""
    foreach ($line in $Lines) {
        if ($line -match '^[A-Za-z0-9_]+:') {
            if ($inOcr) { break }
            $inOcr = ($line -match '^ocr:\s*$')
            continue
        }
        if (-not $inOcr) { continue }
        if ($line -match '^\s*(#.*)?$') { continue }
        if ($line -match '^([ \t]+)([A-Za-z0-9_]+)\s*:') {
            $ind = $Matches[1]
            $key = $Matches[2]
            if (-not $firstIndent) { $firstIndent = $ind }
            if ($key -in @('base_url', 'timeout_sec', 'max_image_px', 'keep_alive', 'rate_limit_per_min', 'save_raw_text')) {
                $anchorIndent = $ind
                break
            }
            if ($key -eq 'provider' -and (-not $providerIndent)) {
                $providerIndent = $ind
            }
        }
    }
    if ($anchorIndent) { return $anchorIndent }
    if ($providerIndent) { return $providerIndent }
    if ($firstIndent) { return $firstIndent }
    return "  "
}

function Repair-ConfigOcrIndentation {
    param([string]$CfgPath)
    if ([string]::IsNullOrWhiteSpace($CfgPath) -or (-not (Test-Path $CfgPath))) { return $false }
    $lines = @(Get-Content -Path $CfgPath -Encoding UTF8)
    if ($lines.Count -eq 0) { return $false }

    $ocrIndent = Get-ConfigOcrIndent -Lines $lines
    $out = New-Object System.Collections.Generic.List[string]
    $inOcr = $false
    $repaired = $false

    foreach ($line in $lines) {
        if ($line -match '^[A-Za-z0-9_]+:') {
            $inOcr = ($line -match '^ocr:\s*$')
            $out.Add($line)
            continue
        }
        if ($inOcr -and ($line -match '^([ \t]+)([A-Za-z0-9_]+\s*:.*)$')) {
            $curIndent = $Matches[1]
            $rest = $Matches[2]
            if ($curIndent -ne $ocrIndent) {
                $out.Add("${ocrIndent}${rest}")
                $repaired = $true
                continue
            }
        }
        $out.Add($line)
    }

    if ($repaired) {
        [System.IO.File]::WriteAllLines($CfgPath, $out, (New-Object System.Text.UTF8Encoding($false)))
        Write-SetupLog "INFO" "config.yaml の ocr セクションのインデント不整合を自動修復しました。"
    }
    return $repaired
}

function Set-ConfigOcrModel {
    param([string]$CfgPath, [string]$ModelName)
    if (-not (Test-Path $CfgPath)) { return $false }
    $lines = @(Get-Content -Path $CfgPath -Encoding UTF8)
    $ocrIndent = Get-ConfigOcrIndent -Lines $lines
    $out = New-Object System.Collections.Generic.List[string]
    $inOcr = $false
    $foundOcr = $false
    $replaced = $false

    foreach ($line in $lines) {
        if ($line -match '^[A-Za-z0-9_]+:') {
            # If leaving ocr: section without having found a model: line, insert one right before next section
            if ($inOcr -and (-not $replaced)) {
                $out.Add("${ocrIndent}model: `"$ModelName`"")
                $replaced = $true
            }
            $inOcr = ($line -match '^ocr:\s*$')
            if ($inOcr) { $foundOcr = $true }
        }
        if ($inOcr -and (-not $replaced) -and ($line -match '^\s*model:\s*.*$')) {
            $out.Add("${ocrIndent}model: `"$ModelName`"")
            $replaced = $true
        } elseif ($inOcr -and ($line -match '^([ \t]+)([A-Za-z0-9_]+\s*:.*)$') -and ($Matches[1] -ne $ocrIndent)) {
            $out.Add("${ocrIndent}$($Matches[2])")
        } else {
            $out.Add($line)
        }
    }
    if ($inOcr -and (-not $replaced)) {
        $out.Add("${ocrIndent}model: `"$ModelName`"")
        $replaced = $true
    }
    if (-not $foundOcr) {
        $out.Add("")
        $out.Add("ocr:")
        $out.Add("  provider: ollama")
        $out.Add("  base_url: `"http://127.0.0.1:11434`"")
        $out.Add("  model: `"$ModelName`"")
        $replaced = $true
    }
    if ($replaced) {
        [System.IO.File]::WriteAllLines($CfgPath, $out, (New-Object System.Text.UTF8Encoding($false)))
    }
    return $replaced
}

function Ensure-OllamaRunning {
    param([string]$OllamaExePath)
    try {
        $null = Invoke-RestMethod -Uri "http://127.0.0.1:11434/api/tags" -TimeoutSec 2
        return $true
    } catch {}

    Write-SetupLog "INFO" "Ollama サービスを起動します..."
    $env:OLLAMA_HOST = "127.0.0.1:11434"
    $env:OLLAMA_VULKAN = "1"
    $env:OLLAMA_KEEP_ALIVE = "5m"
    $env:OLLAMA_NUM_PARALLEL = "1"
    $env:OLLAMA_MODELS = $OllamaModelsDir

    $task = Get-ScheduledTask -TaskName $OllamaTaskName -ErrorAction SilentlyContinue
    if ($task) {
        try { Start-ScheduledTask -TaskName $OllamaTaskName -ErrorAction SilentlyContinue } catch {}
    } else {
        Start-Process -FilePath $OllamaExePath -ArgumentList "serve" -WindowStyle Hidden
    }

    for ($i = 0; $i -lt 20; $i++) {
        Start-Sleep -Seconds 1
        try {
            $null = Invoke-RestMethod -Uri "http://127.0.0.1:11434/api/tags" -TimeoutSec 2
            Write-SetupLog "INFO" "Ollama の起動を確認しました (127.0.0.1:11434)。"
            return $true
        } catch {}
    }

    # Fallback: launch serve directly if scheduled task didn't start
    Start-Process -FilePath $OllamaExePath -ArgumentList "serve" -WindowStyle Hidden
    for ($i = 0; $i -lt 15; $i++) {
        Start-Sleep -Seconds 1
        try {
            $null = Invoke-RestMethod -Uri "http://127.0.0.1:11434/api/tags" -TimeoutSec 2
            Write-SetupLog "INFO" "Ollama の起動を確認しました (127.0.0.1:11434)。"
            return $true
        } catch {}
    }
    return $false
}

function Invoke-OcrAutoSetup {
    param([string]$CfgPath, [string]$RequestedModel, [bool]$ForceSelect)

    if ($SkipOllama) {
        Write-SetupLog "INFO" "-SkipOllama が指定されているため OCR モデル設定をスキップします。"
        return
    }

    $exe = Find-OllamaExe
    if (-not $exe) {
        Write-SetupLog "WARN" "Ollama が見つからないため OCR モデルの自動セットアップをスキップします。"
        return
    }

    # Check if config.yaml already has a model configured
    $existingModel = ""
    if (Test-Path $CfgPath) {
        $mLine = Select-String -Path $CfgPath -Pattern '^\s*model:\s*"?([^"#\s]+)"?' | Select-Object -First 1
        if ($mLine -and $mLine.Matches.Count -gt 0 -and $mLine.Matches[0].Groups.Count -gt 1) {
            $existingModel = $mLine.Matches[0].Groups[1].Value
        }
    }

    $hw = Get-RecommendedOcrModel -ModelsDir $OllamaModelsDir
    Write-Host ""
    Write-Host "---------------- ハードウェア診断 (OCR モデル選定) ----------------"
    Write-Host "  CPU       : $($hw.CpuName)"
    Write-Host "  メモリ    : $($hw.RamGB) GB"
    Write-Host "  GPU       : $($hw.GpuSummary)"
    Write-Host "  空き容量  : $($hw.FreeDiskGB) GB ($OllamaModelsDir)"
    Write-Host "  推奨モデル: $($hw.Model)"
    Write-Host "  選定理由  : $($hw.Reason)"
    Write-Host "-------------------------------------------------------------------"

    $targetModel = $RequestedModel
    if (-not $targetModel) {
        if ($existingModel -and (-not $ForceSelect)) {
            $targetModel = $existingModel
            Write-SetupLog "INFO" "config.yaml に既存の ocr.model ($existingModel) が設定されているため維持します。"
        } else {
            $targetModel = $hw.Model
        }
    }

    if ($WhatIfPreference) {
        Write-Host "WhatIf: Ollama を起動してモデル '$targetModel' を pull し、$CfgPath の ocr.model を更新します。"
        return
    }

    if (-not (Test-Path $OllamaModelsDir)) {
        New-Item -ItemType Directory -Path $OllamaModelsDir -Force | Out-Null
    }
    if (-not (Ensure-OllamaRunning -OllamaExePath $exe)) {
        Write-SetupLog "WARN" "Ollama (127.0.0.1:11434) の起動を確認できませんでした。手動で 'ollama serve' と 'ollama pull $targetModel' を実行してください。"
        return
    }

    if (Test-OllamaModelInstalled -ModelName $targetModel) {
        Write-SetupLog "INFO" "OCR モデル '$targetModel' はすでに Ollama へ導入済みのためダウンロードをスキップします。"
    } else {
        Write-SetupLog "INFO" "OCR モデル '$targetModel' を取得します（初回は数GBのダウンロードに数分かかります）..."
        $env:OLLAMA_HOST = "127.0.0.1:11434"
        $swPull = [System.Diagnostics.Stopwatch]::StartNew()
        $prevPullEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        & $exe pull $targetModel
        $pullExit = $LASTEXITCODE
        $ErrorActionPreference = $prevPullEAP
        $swPull.Stop()
        if ($pullExit -ne 0) {
            Write-SetupLog "WARN" "ollama pull $targetModel に失敗しました (exit code: $pullExit)。後で再実行してください。"
            return
        }
        Write-SetupLog "INFO" "OCR モデル '$targetModel' の取得が完了しました (所要: $([int][Math]::Round($swPull.Elapsed.TotalSeconds))秒)。"
    }

    if (Test-Path $CfgPath) {
        [void](Set-ConfigOcrModel -CfgPath $CfgPath -ModelName $targetModel)
        Write-SetupLog "INFO" "config.yaml の ocr.model を '$targetModel' に設定しました。"
    }
}

function Find-SystemPythonExe {
    # 1. Official Python Launcher (py.exe -3)
    $pyLauncher = Get-Command py.exe -ErrorAction SilentlyContinue
    if ($pyLauncher) {
        try {
            $resolvedPy = (& $pyLauncher.Source -3 -c "import sys; print(sys.executable)" 2>$null | Out-String).Trim()
            if ($resolvedPy -and (Test-Path $resolvedPy) -and ($resolvedPy -notmatch 'WindowsApps')) {
                return $resolvedPy
            }
        } catch {}
    }

    # 2. python / python3 on PATH (explicitly ignore Microsoft Store stub under WindowsApps)
    foreach ($cmdName in @("python.exe", "python3.exe")) {
        $cmd = Get-Command $cmdName -ErrorAction SilentlyContinue
        if ($cmd -and $cmd.Source -and (Test-Path $cmd.Source) -and ($cmd.Source -notmatch 'WindowsApps')) {
            return $cmd.Source
        }
    }

    # 3. Standard machine/user install locations
    $dirs = @(
        "$env:ProgramFiles\Python312",
        "$env:ProgramFiles\Python311",
        "$env:ProgramFiles\Python313",
        "$env:ProgramFiles\Python310",
        "$env:LOCALAPPDATA\Programs\Python\Python312",
        "$env:LOCALAPPDATA\Programs\Python\Python311",
        "$env:LOCALAPPDATA\Programs\Python\Python313",
        "$env:LOCALAPPDATA\Programs\Python\Python310"
    )
    foreach ($d in $dirs) {
        $cand = Join-Path $d "python.exe"
        if (Test-Path $cand) {
            return $cand
        }
    }
    return $null
}

function Set-ConfigOcrProvider {
    param([string]$CfgPath, [string]$ProviderName, [string]$PythonBinPath = "")
    if (-not (Test-Path $CfgPath)) { return $false }
    $lines = @(Get-Content -Path $CfgPath -Encoding UTF8)
    $ocrIndent = Get-ConfigOcrIndent -Lines $lines
    $out = New-Object System.Collections.Generic.List[string]
    $inOcr = $false
    $foundOcr = $false
    $setProv = $false
    $setPy = [string]::IsNullOrWhiteSpace($PythonBinPath)
    $pyYamlVal = "'" + ($PythonBinPath -replace "'", "''") + "'"

    foreach ($line in $lines) {
        if ($line -match '^[A-Za-z0-9_]+:') {
            if ($inOcr) {
                if (-not $setProv) { $out.Add("${ocrIndent}provider: $ProviderName"); $setProv = $true }
                if (-not $setPy) { $out.Add("${ocrIndent}python_bin: $pyYamlVal"); $setPy = $true }
            }
            $inOcr = ($line -match '^ocr:\s*$')
            if ($inOcr) { $foundOcr = $true }
        }
        if ($inOcr -and (-not $setProv) -and ($line -match '^\s*provider:\s*.*$')) {
            $out.Add("${ocrIndent}provider: $ProviderName")
            $setProv = $true
        } elseif ($inOcr -and (-not $setPy) -and ($line -match '^\s*python_bin:\s*.*$')) {
            $out.Add("${ocrIndent}python_bin: $pyYamlVal")
            $setPy = $true
        } elseif ($inOcr -and ($line -match '^([ \t]+)([A-Za-z0-9_]+\s*:.*)$') -and ($Matches[1] -ne $ocrIndent)) {
            $out.Add("${ocrIndent}$($Matches[2])")
        } else {
            $out.Add($line)
        }
    }
    if ($inOcr) {
        if (-not $setProv) { $out.Add("${ocrIndent}provider: $ProviderName"); $setProv = $true }
        if (-not $setPy) { $out.Add("${ocrIndent}python_bin: $pyYamlVal"); $setPy = $true }
    }
    if (-not $foundOcr) {
        $out.Add("")
        $out.Add("ocr:")
        $out.Add("  provider: $ProviderName")
        if (-not [string]::IsNullOrWhiteSpace($PythonBinPath)) {
            $out.Add("  python_bin: $pyYamlVal")
        }
        $setProv = $true
    }
    [System.IO.File]::WriteAllLines($CfgPath, $out, (New-Object System.Text.UTF8Encoding($false)))
    return $setProv
}

function Install-PortablePython {
    param([string]$TargetInstallDir)
    $pyDir = Join-Path $TargetInstallDir "python"
    $pyExe = Join-Path $pyDir "python.exe"
    if (Test-Path $pyExe) {
        Write-SetupLog "INFO" "ポータブル Python は導入済みです: $pyExe"
        return $pyExe
    }

    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    $pyTag = "20261211"
    $pyVer = "3.12.16"
    $asset = "cpython-$pyVer+$pyTag-x86_64-pc-windows-msvc-install_only_stripped.tar.gz"
    $baseUrl = "https://github.com/astral-sh/python-build-standalone/releases/download/$pyTag"
    $tarUrl = "$baseUrl/cpython-$pyVer%2B$pyTag-x86_64-pc-windows-msvc-install_only_stripped.tar.gz"
    $sumsUrl = "$baseUrl/SHA256SUMS"

    if (-not (Test-Path $TargetInstallDir)) {
        New-Item -ItemType Directory -Path $TargetInstallDir -Force | Out-Null
    }

    $tmpDir = Join-Path $env:TEMP ("otokuman-py-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null
    try {
        $sumsPath = Join-Path $tmpDir "SHA256SUMS"
        $tarPath = Join-Path $tmpDir $asset
        Write-SetupLog "INFO" "インストール不要のポータブル Python ($pyVer) をダウンロードします ($asset)..."
        Invoke-DownloadWithProgress -Url $sumsUrl -OutFile $sumsPath -Label "SHA256SUMS"
        Invoke-DownloadWithProgress -Url $tarUrl -OutFile $tarPath -Label "ポータブル Python ($asset)"

        $sumLine = @(Get-Content $sumsPath) | Where-Object { $_ -match ([regex]::Escape($asset) + '\s*$') } | Select-Object -First 1
        if (-not $sumLine) {
            throw "SHA256SUMS に $asset のハッシュが見つかりません。"
        }
        $expectedHash = ($sumLine -split '\s+')[0].ToLowerInvariant()
        $actualHash = (Get-FileHash -Path $tarPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "ポータブル Python の SHA-256 チェックサムが一致しません (expected=$expectedHash actual=$actualHash)"
        }
        Write-SetupLog "INFO" "ポータブル Python SHA-256 検証 OK"

        if (Test-Path $pyDir) {
            Remove-Item -Path $pyDir -Recurse -Force -ErrorAction SilentlyContinue
        }

        $tarExe = Get-Command tar.exe -ErrorAction SilentlyContinue
        if (-not $tarExe) {
            throw "tar.exe が見つかりません（Windows 10/11 標準の tar.exe が必要です）。"
        }
        $tarProc = Start-Process -FilePath $tarExe.Source -ArgumentList @("-xzf", "`"$tarPath`"", "-C", "`"$TargetInstallDir`"") -NoNewWindow -PassThru
        $tarExit = Wait-ProcessWithSpinner -Process $tarProc -Label "ポータブル Python を展開中" -TimeoutSec 180
        if ($tarExit -ne 0 -or -not (Test-Path $pyExe)) {
            throw "ポータブル Python の展開に失敗しました (exit code: $tarExit, expected: $pyExe)"
        }
        Write-SetupLog "INFO" "ポータブル Python を展開しました: $pyExe"
        return $pyExe
    } finally {
        Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}

function Invoke-RapidOcrSetup {
    param([string]$CfgPath)
    $pyDir = Join-Path $InstallDir "python"
    $venvDir = Join-Path $InstallDir "venv"
    $venvPy = Join-Path $venvDir "Scripts\python.exe"

    Write-SetupLog "INFO" "ポータブル Python + venv + RapidOCR (日本語専用モデル) を Go バイナリと同階層 ($InstallDir) へセットアップします..."
    if ($WhatIfPreference) {
        Write-Host "WhatIf: ポータブル Python を $pyDir に展開し、$venvDir に rapidocr + onnxruntime (日本語専用モデル) をインストールして $CfgPath の ocr.provider=rapidocr を設定します。"
        return
    }

    Write-SetupLog "INFO" "[1/5] ポータブル Python を確認・準備します ($InstallDir)..."
    $portablePy = Install-PortablePython -TargetInstallDir $InstallDir

    Write-SetupLog "INFO" "[2/5] 専用仮想環境 ($venvDir) を確認・作成します..."
    if (-not (Test-Path $venvPy)) {
        $venvProc = Start-Process -FilePath $portablePy -ArgumentList @("-m", "venv", "`"$venvDir`"") -NoNewWindow -PassThru
        $venvExit = Wait-ProcessWithSpinner -Process $venvProc -Label "Python 仮想環境 (venv) を作成中" -TimeoutSec 180
        if ($venvExit -ne 0 -or -not (Test-Path $venvPy)) {
            throw "Python 仮想環境 ($venvDir) の作成に失敗しました (exit code: $venvExit)。"
        }
    }

    Write-SetupLog "INFO" "[3/5] rapidocr + onnxruntime (日本語モデル対応) をダウンロード・インストールします（初回のみ数十秒かかります）..."
    $pipProgArg = if (Test-IsInteractiveConsole) { "on" } else { "off" }
    $prevPipEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & $venvPy -m pip install --no-cache-dir --upgrade --prefer-binary --timeout 60 --retries 3 --disable-pip-version-check --progress-bar $pipProgArg rapidocr onnxruntime
    $pipExit = $LASTEXITCODE
    $ErrorActionPreference = $prevPipEAP
    if ($pipExit -ne 0) {
        throw "rapidocr / onnxruntime のインストールに失敗しました (exit code: $pipExit)。"
    }

    Write-SetupLog "INFO" "[4/5] RapidOCR 日本語専用モデル (japan_PP-OCRv4_rec_mobile) の取得と動作確認を行います（初回は十数秒かかります）..."
    $chkPyFile = Join-Path $env:TEMP ("otokuman-rapidocr-warmup-" + [Guid]::NewGuid().ToString("N") + ".py")
    $chkOutFile = Join-Path $env:TEMP ("otokuman-rapidocr-chk-" + [Guid]::NewGuid().ToString("N") + ".out")
    $chkErrFile = Join-Path $env:TEMP ("otokuman-rapidocr-chk-" + [Guid]::NewGuid().ToString("N") + ".err")
    try {
        $warmupPy = @"
import numpy as np
from rapidocr import EngineType, LangRec, ModelType, OCRVersion, RapidOCR

eng = RapidOCR(params={
    "Det.engine_type": EngineType.ONNXRUNTIME,
    "Det.ocr_version": OCRVersion.PPOCRV4,
    "Det.model_type": ModelType.MOBILE,
    "Rec.engine_type": EngineType.ONNXRUNTIME,
    "Rec.ocr_version": OCRVersion.PPOCRV4,
    "Rec.model_type": ModelType.MOBILE,
    "Rec.lang_type": LangRec.JAPAN,
})
dummy = np.full((48, 160, 3), 255, dtype=np.uint8)
eng(dummy, use_det=True, use_cls=False, use_rec=False)
eng(dummy, use_det=False, use_cls=False, use_rec=True)
print("RAPIDOCR_JA_OK")
"@
        [System.IO.File]::WriteAllText($chkPyFile, $warmupPy, (New-Object System.Text.UTF8Encoding($false)))
        $chkProc = Start-Process -FilePath $venvPy -ArgumentList @("-X", "utf8", "`"$chkPyFile`"") -NoNewWindow -PassThru -RedirectStandardOutput $chkOutFile -RedirectStandardError $chkErrFile
        $chkExit = Wait-ProcessWithSpinner -Process $chkProc -Label "RapidOCR 日本語モデルを初期化・検証中" -TimeoutSec 240
        $chkStdOut = if (Test-Path $chkOutFile) { Get-Content -Path $chkOutFile -Raw -ErrorAction SilentlyContinue } else { "" }
        $chkStdErr = if (Test-Path $chkErrFile) { Get-Content -Path $chkErrFile -Raw -ErrorAction SilentlyContinue } else { "" }
        $chk = ("$chkStdOut`n$chkStdErr").Trim()
        if ($chkExit -ne 0 -or $chk -notmatch 'RAPIDOCR_JA_OK') {
            throw "RapidOCR (日本語モデル) の動作確認に失敗しました (exit=$chkExit): $chk"
        }
    } finally {
        Remove-Item -Path $chkPyFile, $chkOutFile, $chkErrFile -Force -ErrorAction SilentlyContinue
    }

    Write-SetupLog "INFO" "[5/5] アクセス権限と config.yaml の反映を行います..."

    # Recursively grant service account & Users read/execute (/T) so LocalService can always execute python.exe & ONNX models
    foreach ($aclDir in @($pyDir, $venvDir)) {
        if (Test-Path $aclDir) {
            try {
                $aclLeaf = Split-Path -Leaf $aclDir
                $aclProc = Start-Process -FilePath "icacls.exe" -ArgumentList @("`"$aclDir`"", "/grant:r", "`"SYSTEM:(OI)(CI)F`"", "`"Administrators:(OI)(CI)F`"", "`"${ServiceAccount}:(OI)(CI)RX`"", "`"Users:(OI)(CI)RX`"", "/T", "/Q") -NoNewWindow -PassThru -RedirectStandardOutput "NUL" -RedirectStandardError "NUL"
                [void](Wait-ProcessWithSpinner -Process $aclProc -Label "アクセス権限を反映中 ($aclLeaf)" -TimeoutSec 300)
            } catch {
                Write-SetupLog "WARN" "$aclDir のアクセス権限設定中に警告が発生しました: $($_.Exception.Message)"
            }
        }
    }

    if (-not (Test-Path $CfgPath)) {
        $installedWeb = Join-Path $InstallDir "otokuman.exe"
        if (Test-Path $installedWeb) {
            $env:OTOKUMAN_INSTALL_DIR = $InstallDir
            $env:OTOKUMAN_DATA_DIR = $DataDir
            & $installedWeb check | Out-Null
        }
    }
    if (Test-Path $CfgPath) {
        [void](Set-ConfigOcrProvider -CfgPath $CfgPath -ProviderName "rapidocr" -PythonBinPath $venvPy)
        Write-SetupLog "INFO" "config.yaml の ocr.provider を 'rapidocr' (python_bin=$venvPy) に設定しました。"

        # Optional hybrid structuring: if Ollama is installed (and -SkipOllama not set), pull a lightweight text-only LLM
        if (-not $SkipOllama) {
            $olExe = Find-OllamaExe
            if ($olExe) {
                $existingModel = ""
                $mLine = Select-String -Path $CfgPath -Pattern '^\s*model:\s*"?([^"#\s]+)"?' | Select-Object -First 1
                if ($mLine -and $mLine.Matches.Count -gt 0 -and $mLine.Matches[0].Groups.Count -gt 1) {
                    $existingModel = $mLine.Matches[0].Groups[1].Value
                }
                if (Ensure-OllamaRunning -OllamaExePath $olExe) {
                    $existingInstalled = Test-OllamaModelInstalled -ModelName $existingModel
                    $hw = Get-RecommendedOcrModel -ModelsDir $OllamaModelsDir
                    $textModel = Resolve-RapidOcrTextModel -RequestedModel $OcrModel -ExistingModel $existingModel -ExistingInstalled $existingInstalled -RamGB $hw.RamGB -VramGB $hw.VramGB
                    if (Test-OllamaModelInstalled -ModelName $textModel) {
                        Write-SetupLog "INFO" "軽量テキスト分析モデル '$textModel' はすでに Ollama に導入済みのためダウンロードをスキップします。"
                        [void](Set-ConfigOcrModel -CfgPath $CfgPath -ModelName $textModel)
                        Write-SetupLog "INFO" "config.yaml の ocr.model を '$textModel' に設定しました（RapidOCR + Ollama ハイブリッド構成）。"
                    } else {
                        Write-SetupLog "INFO" "軽量テキスト分析モデル '$textModel' を取得します（初回は 1〜2GB のダウンロードに数分かかります。Ollama 不要なら -SkipOllama で数秒完了します）..."
                        $env:OLLAMA_HOST = "127.0.0.1:11434"
                        $swTextPull = [System.Diagnostics.Stopwatch]::StartNew()
                        $prevTPullEAP = $ErrorActionPreference
                        $ErrorActionPreference = 'Continue'
                        & $olExe pull $textModel
                        $tPullExit = $LASTEXITCODE
                        $ErrorActionPreference = $prevTPullEAP
                        $swTextPull.Stop()
                        if ($tPullExit -eq 0) {
                            [void](Set-ConfigOcrModel -CfgPath $CfgPath -ModelName $textModel)
                            Write-SetupLog "INFO" "config.yaml の ocr.model を '$textModel' に設定しました（所要: $([int][Math]::Round($swTextPull.Elapsed.TotalSeconds))秒 / RapidOCR + Ollama ハイブリッド構成）。"
                        } else {
                            Write-SetupLog "WARN" "ollama pull $textModel に失敗しました（RapidOCR + ルール解析でそのまま動作します）。"
                        }
                    }
                } else {
                    Write-SetupLog "WARN" "Ollama が未起動のため RapidOCR + ルール解析のみで設定しました（後で設定画面から Ollama 分析モデルを追加できます）。"
                }
            } else {
                Write-SetupLog "INFO" "Ollama 未導入のため RapidOCR + ルール解析で動作します（最速 1〜2秒）。"
            }
        }
    }
}

function Reset-ConfigFromExample {
    param([string]$CfgPath, [string]$PreferredExamplePath = "")
    $candidates = @()
    if ($PreferredExamplePath) { $candidates += $PreferredExamplePath }
    if ($PSScriptRoot) {
        $candidates += (Join-Path $PSScriptRoot "config.yaml.example")
    }
    $candidates += (Join-Path $InstallDir "config.yaml.example")
    $candidates += (Join-Path $DataDir "config.yaml.example")

    $srcEx = $candidates | Where-Object { $_ -and (Test-Path $_) } | Select-Object -First 1
    if (-not $srcEx) {
        Write-SetupLog "WARN" "-ResetConfig が指定されましたが config.yaml.example が見つかりませんでした。"
        return
    }
    if ($PSCmdlet.ShouldProcess($CfgPath, "config.yaml を config.yaml.example で上書き")) {
        $cfgDir = Split-Path -Parent $CfgPath
        if ($cfgDir -and -not (Test-Path $cfgDir)) {
            New-Item -ItemType Directory -Path $cfgDir -Force | Out-Null
        }
        if (Test-Path $CfgPath) { Remove-Item -Path $CfgPath -Force }
        Copy-Item -Path $srcEx -Destination $CfgPath -Force
        Write-SetupLog "INFO" "-ResetConfig により config.yaml を $srcEx で上書きしました。"
    }
}

# Allow dot-sourcing for unit tests without executing main workflow
if ($MyInvocation.InvocationName -eq '.') {
    return
}

# ==============================================================================
# MAIN ENTRYPOINT
# ==============================================================================
$resolved = Resolve-SetupArguments -RemainingArgs $UnknownArgs
if ($resolved.Error) {
    Fail-InvalidOption $resolved.Error
}

$Uninstall     = $resolved.Uninstall
$KeepData      = $resolved.KeepData
$PurgeData     = $resolved.PurgeData
$Upgrade       = $resolved.Upgrade
$ForceUpgrade  = $resolved.ForceUpgrade
$ResetConfig   = $resolved.ResetConfig
$ReloadConfig  = $resolved.ReloadConfig
$NoTray        = $resolved.NoTray
$SetupOcr      = $resolved.SetupOcr
$SetupRapidOcr = $resolved.SetupRapidOcr
$SkipOllama    = $resolved.SkipOllama
$SkipService   = $resolved.SkipService
$Restart       = $resolved.Restart
$Start         = $resolved.Start
$Stop          = $resolved.Stop
$Status        = $resolved.Status
$Help          = $resolved.Help
$Version       = $resolved.Version
$OcrModel      = $resolved.OcrModel
$TargetVersion = $resolved.TargetVersion

# Read-only informational commands (no administrator privilege required)
if ($Help) {
    Show-SetupUsage
    exit 0
}

if ($Version) {
    $installedVer = Get-InstalledOtokumanVersion
    Write-Host "otokuman-ctl.ps1 : $ScriptVersion ($InstallDir)"
    Write-Host "otokuman  : $installedVer ($InstallDir\otokuman.exe)"
    $svcDirVer = Get-ExeDirFromServicePath -ServicePathName (Get-ServiceBinaryPath -SvcName $WebappServiceName)
    if ($svcDirVer -and (-not (Test-PathsEqual -PathA $svcDirVer -PathB $InstallDir))) {
        Write-Host "【警告】稼働中サービスの配置先は $svcDirVer です（現在のフォルダ $InstallDir とは異なります）。" -ForegroundColor Yellow
    }
    exit 0
}

if ($Status) {
    Show-OtokumanStatus -CfgPath (Join-Path $DataDir "config.yaml")
    exit 0
}

# 1. Administrator privilege & OS version check for all mutating operations
if (-not (Test-IsAdmin)) {
    Write-Host "【エラー】この操作は管理者権限で実行してください。（-Status / -Version / -Help は一般権限でも実行できます）" -ForegroundColor Red
    exit 1
}

$osVer = [System.Environment]::OSVersion.Version
if ($osVer.Major -lt 10) {
    throw "Windows 10 / 11 以上が必要です (検出: $osVer)。"
}

# ==============================================================================
# SAFE CONFIG RELOAD MODE (-ReloadConfig: validate config.yaml via check, then restart)
# ==============================================================================
if ($ReloadConfig) {
    $cfgPath = Join-Path $DataDir "config.yaml"
    if (-not $WhatIfPreference) {
        [void](Repair-ConfigOcrIndentation -CfgPath $cfgPath)
    }
    $installedWeb = Join-Path $InstallDir "otokuman.exe"
    if (-not (Test-Path $installedWeb)) {
        Write-SetupLog "ERROR" "otokuman.exe が見つかりません ($installedWeb)。"
        exit 1
    }
    if (-not $WhatIfPreference) {
        Write-SetupLog "INFO" "config.yaml の構文・妥当性を検証します (otokuman.exe check)..."
        $env:OTOKUMAN_INSTALL_DIR = $InstallDir
        $env:OTOKUMAN_DATA_DIR = $DataDir
        $prevReloadEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        & $installedWeb check
        $chkExit = $LASTEXITCODE
        $ErrorActionPreference = $prevReloadEAP
        if ($chkExit -ne 0) {
            Write-SetupLog "ERROR" "config.yaml の検証でエラーが検出されたため、サービスの再起動を中止しました（稼働中サービスは変更されていません）。"
            exit 1
        }
    }
    Write-SetupLog "INFO" "設定検証 OK。otokuman サービスを再起動して設定を反映します..."
    Restart-OtokumanServices -CfgPath $cfgPath
    if (-not $WhatIfPreference) {
        [void](Show-VersionSummary -CfgPath $cfgPath)
    }
    Show-AccessURLs $cfgPath
    Write-SetupLog "INFO" "設定の再読み込み・反映が完了しました。"
    exit 0
}

# ==============================================================================
# SERVICE CONTROL MODES (-Stop / -Start / -Restart)
# ==============================================================================
if ($Stop) {
    Write-SetupLog "INFO" "otokuman サービスおよび稼働中プロセスを停止します..."
    Stop-OtokumanRuntime -CfgPath (Join-Path $DataDir "config.yaml")
    Write-SetupLog "INFO" "停止処理が完了しました。"
    exit 0
}

if (($Start -or $Restart) -and (-not $Upgrade) -and (-not $ForceUpgrade) -and (-not $SetupOcr) -and (-not $SetupRapidOcr) -and (-not $OcrModel)) {
    $cfgPath = Join-Path $DataDir "config.yaml"
    if ($ResetConfig) {
        Reset-ConfigFromExample -CfgPath $cfgPath
    } elseif (-not $WhatIfPreference) {
        [void](Repair-ConfigOcrIndentation -CfgPath $cfgPath)
    }

    if ($Restart) {
        Write-SetupLog "INFO" "otokuman サービスを再起動します..."
        Restart-OtokumanServices -CfgPath $cfgPath
        Write-SetupLog "INFO" "サービス再起動が完了しました。"
    } else {
        Write-SetupLog "INFO" "otokuman サービスを起動します..."
        Start-OtokumanServices -CfgPath $cfgPath
        Write-SetupLog "INFO" "サービス起動が完了しました。"
    }
    if (-not $WhatIfPreference) {
        [void](Show-VersionSummary -CfgPath $cfgPath)
    }
    Show-AccessURLs $cfgPath
    exit 0
}

# ==============================================================================
# UPGRADE (--upgrade) / FORCE UPGRADE (--force-upgrade) MODE
#   --upgrade       : サービスを一時停止 -> バイナリ入替 -> サービス再起動（正常導入済みが前提）
#   --force-upgrade : バイナリ破損・サービス未起動/未登録/異常時でも強制置換・再登録して起動
# ==============================================================================
if ($Upgrade -or $ForceUpgrade) {
    Assert-NoConflictingServiceInstallDir
    $isForce = [bool]$ForceUpgrade
    $modeLabel = if ($isForce) { "強制アップグレード (--force-upgrade)" } else { "通常アップグレード (--upgrade)" }
    $cfgPath = Join-Path $DataDir "config.yaml"
    $beforeVer = Get-InstalledOtokumanVersion

    # For normal --upgrade, require an intact existing installation & registered service;
    # if anything is broken or missing, stop clearly and guide user to --force-upgrade.
    if (-not $isForce) {
        $installedExe = Join-Path $InstallDir "otokuman.exe"
        $existingSvc = Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue
        if ((-not (Test-Path $installedExe)) -or ($beforeVer -eq "(未導入)") -or ($beforeVer -eq "(取得失敗)")) {
            Write-Host "【エラー】導入済みバイナリが見つからないか破損しています ($installedExe / version=$beforeVer)。" -ForegroundColor Red
            Write-Host "強制的にバイナリを置き換えて復旧起動するには以下を実行してください:" -ForegroundColor Yellow
            Write-Host "  .\otokuman-ctl.ps1 --force-upgrade" -ForegroundColor Yellow
            exit 1
        }
        if (-not $existingSvc) {
            Write-Host "【エラー】Windows サービス ($WebappServiceName) が未登録です。" -ForegroundColor Red
            Write-Host "サービス未登録／未起動の状態から強制アップグレード＆サービス登録・起動するには以下を実行してください:" -ForegroundColor Yellow
            Write-Host "  .\otokuman-ctl.ps1 --force-upgrade" -ForegroundColor Yellow
            exit 1
        }
    }

    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    $repo = "kh813/otokuman"
    $apiUrl = if ($TargetVersion) {
        "https://api.github.com/repos/$repo/releases/tags/$TargetVersion"
    } else {
        "https://api.github.com/repos/$repo/releases/latest"
    }

    Write-SetupLog "INFO" "$modeLabel を開始します (repo=$repo, otokuman-ctl.ps1=$ScriptVersion)..."
    $headers = @{ "User-Agent" = "otokuman-setup"; "Accept" = "application/vnd.github+json" }
    $rel = Invoke-RestMethod -Uri $apiUrl -Headers $headers -Method Get
    $tag = "$($rel.tag_name)".Trim()
    if (-not $tag) {
        throw "GitHub Releases から有効なバージョンタグを取得できませんでした。"
    }
    $assets = @($rel.assets)
    $zipAsset = $assets | Where-Object { $_.name -eq "otokuman-win-x64.zip" } | Select-Object -First 1
    $chkAsset = $assets | Where-Object { $_.name -eq "checksums.txt" } | Select-Object -First 1
    if (-not $zipAsset -or -not $chkAsset) {
        throw "リリース $tag に otokuman-win-x64.zip または checksums.txt が見つかりません。"
    }
    foreach ($u in @($zipAsset.browser_download_url, $chkAsset.browser_download_url)) {
        if ($u -notmatch '^https://(github\.com|[a-z0-9-]+\.githubusercontent\.com)/') {
            throw "許可されていないダウンロード元 URL を拒否しました: $u"
        }
    }

    Write-SetupLog "INFO" "対象リリース: $tag / 現在の導入バージョン: $beforeVer (既存 DB・設定・画像は保持します)"

    # On normal --upgrade, if already running the exact same version, skip redundant download
    if (-not $isForce -and ($beforeVer -eq $tag)) {
        $portNow = Get-ConfiguredPort -CfgPath $cfgPath
        $schemeNow = Get-ConfiguredScheme -CfgPath $cfgPath
        $liveNow = ""
        try {
            $hzNow = Invoke-LocalOtokumanJson -Uri "${schemeNow}://127.0.0.1:$portNow/healthz" -TimeoutSec 2
            if ($hzNow -and $hzNow.version) { $liveNow = "$($hzNow.version)" }
        } catch {}
        if ($liveNow -eq $tag) {
            Write-SetupLog "INFO" "すでに最新版 ($tag) が稼働中です。強制的に再適用・再登録する場合は '.\otokuman-ctl.ps1 --force-upgrade' を実行してください。"
            [void](Show-VersionSummary -BeforeVersion $beforeVer -CfgPath $cfgPath -ExpectedVersion $tag)
            Show-AccessURLs $cfgPath
            exit 0
        }
    }

    if ($WhatIfPreference) {
        if ($isForce) {
            Write-Host "WhatIf [強制アップグレード]: $tag を取得・検証後、サービス未起動/バイナリ異常時でも $InstallDir のバイナリを強制置換・サービス再登録して起動します。"
        } else {
            Write-Host "WhatIf [通常アップグレード]: $tag を取得・検証後、サービスを一時停止して $InstallDir のバイナリを入れ替え、サービスを再起動します。"
        }
        exit 0
    }

    $tmpDir = Join-Path $env:TEMP ("otokuman-upgrade-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null
    try {
        $zipPath = Join-Path $tmpDir "otokuman-win-x64.zip"
        $chkPath = Join-Path $tmpDir "checksums.txt"
        Write-SetupLog "INFO" "リリース $tag をダウンロードしています..."
        Invoke-DownloadWithProgress -Url $chkAsset.browser_download_url -OutFile $chkPath -Label "checksums.txt"
        Invoke-DownloadWithProgress -Url $zipAsset.browser_download_url -OutFile $zipPath -Label "otokuman-win-x64.zip ($tag)"

        # Verify SHA-256 checksum
        $chkLine = @(Get-Content $chkPath) | Where-Object { $_ -match 'otokuman-win-x64\.zip\s*$' } | Select-Object -First 1
        if (-not $chkLine) { throw "checksums.txt に otokuman-win-x64.zip のハッシュがありません。" }
        $expectedHash = ($chkLine -split '\s+')[0].ToLowerInvariant()
        $actualHash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA-256 チェックサムが一致しません (expected=$expectedHash actual=$actualHash)"
        }
        Write-SetupLog "INFO" "SHA-256 検証 OK ($tag)"

        $extractDir = Join-Path $tmpDir "extracted"
        Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force

        $newWeb = Join-Path $extractDir "otokuman.exe"
        $newUpd = Join-Path $extractDir "updater.exe"
        if (-not (Test-Path $newWeb) -or -not (Test-Path $newUpd)) {
            throw "ZIP 内に otokuman.exe または updater.exe が見つかりません。"
        }

        # Run selftest on new binary before stopping services
        Write-SetupLog "INFO" "新版の事前試験 (selftest) を実行します..."
        & $newWeb selftest
        if ($LASTEXITCODE -ne 0) { throw "新版の selftest に失敗しました。現行版は変更されていません。" }

        Ensure-DataDirectoriesAndACLs

        # Stop running services, tray helper, AND any stray manual otokuman/updater processes
        # (safe even when services are already stopped, broken, or not yet registered)
        Stop-OtokumanRuntime -CfgPath $cfgPath -IncludeTray

        Copy-Item -Path $newWeb -Destination (Join-Path $InstallDir "otokuman.exe") -Force
        Copy-Item -Path $newUpd -Destination (Join-Path $InstallDir "updater.exe") -Force
        $newTray = Join-Path $extractDir "otokuman-tray.exe"
        if (Test-Path $newTray) {
            Copy-Item -Path $newTray -Destination (Join-Path $InstallDir "otokuman-tray.exe") -Force
            Write-SetupLog "INFO" "otokuman-tray.exe も $tag 版へ更新しました。"
        }

        # Verify installed binary actually matches the target tag
        $afterBinVer = Get-InstalledOtokumanVersion
        if ($afterBinVer -ne $tag) {
            throw "バイナリ配置後のバージョン検証に失敗しました (expected=$tag, actual=$afterBinVer)。"
        }
        Write-SetupLog "INFO" "バイナリ置換 OK ($InstallDir\otokuman.exe -> $afterBinVer)"

        # Update otokuman-ctl.ps1 in-place inside INSTALL_DIR (single deploy directory) and config.yaml.example
        $newCtl = Join-Path $extractDir "otokuman-ctl.ps1"
        if (Test-Path $newCtl) {
            $instCtl = Join-Path $InstallDir "otokuman-ctl.ps1"
            Copy-Item -Path $newCtl -Destination $instCtl -Force
            Write-SetupLog "INFO" "otokuman-ctl.ps1 ($instCtl) も $tag 版へ更新しました。"
        }
        Ensure-CliShimAndPath -TargetDir $InstallDir

        $newExample = Join-Path $extractDir "config.yaml.example"
        if (Test-Path $newExample) {
            Copy-Item -Path $newExample -Destination (Join-Path $InstallDir "config.yaml.example") -Force
            if (Test-Path $DataDir) {
                Copy-Item -Path $newExample -Destination (Join-Path $DataDir "config.yaml.example") -Force
            }
            if ($ResetConfig) {
                Reset-ConfigFromExample -CfgPath $cfgPath -PreferredExamplePath $newExample
            }
        }

        Set-LanFirewallRule

        $installedWeb = Join-Path $InstallDir "otokuman.exe"
        if (-not (Test-Path $cfgPath)) {
            & $installedWeb check | Out-Null
        } else {
            [void](Repair-ConfigOcrIndentation -CfgPath $cfgPath)
        }
        if ($SetupRapidOcr) {
            Invoke-RapidOcrSetup -CfgPath $cfgPath
        } elseif ($SetupOcr -or $OcrModel) {
            Invoke-OcrAutoSetup -CfgPath $cfgPath -RequestedModel $OcrModel -ForceSelect $true
        }

        # Sync update_state.json so Web UI immediately clears any stale maintenance/update flags
        Sync-UpdateStateAfterUpgrade -StateFilePath (Join-Path $DataDir "update_state.json") -InstalledTag $tag

        & $installedWeb version
        $prevUChk = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        & $installedWeb check
        $ErrorActionPreference = $prevUChk

        # Restart services (on --force-upgrade, force-reregister services so broken/missing services recover cleanly)
        Write-SetupLog "INFO" "アップデート反映のためサービスを起動・再起動します..."
        Restart-OtokumanServices -CfgPath $cfgPath -ExpectedVersion $tag -ForceReRegister:$isForce
        Register-TrayAutoStart -TargetDir $InstallDir
        Start-OtokumanTray -TargetDir $InstallDir

        $summary = Show-VersionSummary -BeforeVersion $beforeVer -CfgPath $cfgPath -ExpectedVersion $tag
        Show-AccessURLs $cfgPath

        if (-not $summary.Matched) {
            Write-SetupLog "ERROR" "アップグレード後の稼働バージョン確認に失敗しました (期待=$tag, 稼働中=$($summary.LiveVersion))。上記のサービス登録先パスおよびポート待ち受けプロセスを確認してください。"
            Show-OtokumanStatus -CfgPath $cfgPath
            exit 1
        }

        Write-SetupLog "INFO" "$modeLabel ($beforeVer -> $tag) とサービス起動が完了しました。"
    } finally {
        Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
    exit 0
}

# ==============================================================================
# STANDALONE RAPIDOCR SETUP MODE (--setup-rapidocr: Fast Python local OCR)
# ==============================================================================
if ($SetupRapidOcr -and (-not $Uninstall)) {
    $cfgPath = Join-Path $DataDir "config.yaml"
    if ($ResetConfig) {
        Reset-ConfigFromExample -CfgPath $cfgPath
    } elseif (-not $WhatIfPreference) {
        [void](Repair-ConfigOcrIndentation -CfgPath $cfgPath)
    }
    Invoke-RapidOcrSetup -CfgPath $cfgPath

    $installedWeb = Join-Path $InstallDir "otokuman.exe"
    if ((Test-Path $installedWeb) -and -not $WhatIfPreference) {
        $env:OTOKUMAN_INSTALL_DIR = $InstallDir
        $env:OTOKUMAN_DATA_DIR = $DataDir
        $prevWChk = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        & $installedWeb check
        $ErrorActionPreference = $prevWChk
    }
    if (-not $WhatIfPreference -and -not $SkipService) {
        Write-SetupLog "INFO" "RapidOCR 設定反映のためサービスを再起動します..."
        Restart-OtokumanServices -CfgPath $cfgPath
        [void](Show-VersionSummary -CfgPath $cfgPath)
    }
    Show-AccessURLs $cfgPath
    exit 0
}

# ==============================================================================
# STANDALONE OCR AUTO-SETUP MODE (-SetupOcr / -OcrModel without full install/upgrade)
# ==============================================================================
if (($SetupOcr -or $OcrModel) -and (-not $Uninstall)) {
    Write-SetupLog "INFO" "ハードウェアスペック診断と OCR モデルの自動セットアップを開始します。"
    $cfgPath = Join-Path $DataDir "config.yaml"
    if ($ResetConfig) {
        Reset-ConfigFromExample -CfgPath $cfgPath
    } elseif (-not $WhatIfPreference) {
        [void](Repair-ConfigOcrIndentation -CfgPath $cfgPath)
    }
    Invoke-OcrAutoSetup -CfgPath $cfgPath -RequestedModel $OcrModel -ForceSelect $true

    $installedWeb = Join-Path $InstallDir "otokuman.exe"
    if ((Test-Path $installedWeb) -and -not $WhatIfPreference) {
        & $installedWeb check
    }
    if (-not $WhatIfPreference) {
        Write-SetupLog "INFO" "OCR 設定反映のためサービスを再起動します..."
        Restart-OtokumanServices -CfgPath $cfgPath
        [void](Show-VersionSummary -CfgPath $cfgPath)
    }
    Show-AccessURLs $cfgPath
    exit 0
}

# ==============================================================================
# UNINSTALL MODE (App-owned resources ONLY; NEVER deletes Ollama / cloudflared)
# ==============================================================================
if ($Uninstall) {
    Write-SetupLog "INFO" "otokuman のアンインストールを開始します（共有依存の Ollama / cloudflared は削除しません）。"

    $completed = @()
    $failed = @()

    try {
        # First stop services, tray helper, AND any stray manual otokuman/updater processes cleanly
        Stop-OtokumanRuntime -CfgPath (Join-Path $DataDir "config.yaml") -IncludeTray
        Unregister-TrayAutoStart
        $completed += "タスクトレイ自動起動解除"

        # Uninstall updater service
        $updSvc = Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue
        if ($updSvc) {
            if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "updater サービス登録解除")) {
                $updExe = Join-Path $InstallDir "updater.exe"
                if (Test-Path $updExe) {
                    & $updExe uninstall
                    if ($LASTEXITCODE -ne 0) { sc.exe delete $UpdaterServiceName | Out-Null }
                } else {
                    sc.exe delete $UpdaterServiceName | Out-Null
                }
                $completed += "サービス解除: $UpdaterServiceName"
            }
        }

        # Uninstall webapp service
        $webSvc = Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue
        if ($webSvc) {
            if ($PSCmdlet.ShouldProcess($WebappServiceName, "webapp サービス登録解除")) {
                $webExe = Join-Path $InstallDir "otokuman.exe"
                if (Test-Path $webExe) {
                    & $webExe uninstall
                    if ($LASTEXITCODE -ne 0) { sc.exe delete $WebappServiceName | Out-Null }
                } else {
                    sc.exe delete $WebappServiceName | Out-Null
                }
                $completed += "サービス解除: $WebappServiceName"
            }
        }

        # Remove ONLY app-owned Ollama startup task (never uninstall Ollama or models)
        $task = Get-ScheduledTask -TaskName $OllamaTaskName -ErrorAction SilentlyContinue
        if ($task) {
            if ($PSCmdlet.ShouldProcess($OllamaTaskName, "アプリ専用自動起動タスク解除")) {
                Unregister-ScheduledTask -TaskName $OllamaTaskName -Confirm:$false
                $completed += "タスク解除: $OllamaTaskName"
            }
        }

        # Remove ONLY app-owned firewall rules
        foreach ($ruleName in @($FirewallRuleName, $LegacyBlockFirewallRule)) {
            $fw = Get-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue
            if ($fw) {
                if ($PSCmdlet.ShouldProcess($ruleName, "アプリ専用ファイアウォール規則削除")) {
                    Remove-NetFirewallRule -DisplayName $ruleName
                    $completed += "ファイアウォール規則削除: $ruleName"
                }
            }
        }

        # Remove PATH entry, CLI wrapper (otokuman-ctl.cmd), and OTOKUMAN_INSTALL_DIR machine env var
        Remove-CliShimAndPath -TargetDir $InstallDir
        $curInstEnv = [System.Environment]::GetEnvironmentVariable("OTOKUMAN_INSTALL_DIR", [System.EnvironmentVariableTarget]::Machine)
        if ($curInstEnv -and (Test-PathsEqual -PathA $curInstEnv -PathB $InstallDir)) {
            if ($PSCmdlet.ShouldProcess("Machine Env OTOKUMAN_INSTALL_DIR", "環境変数削除")) {
                [System.Environment]::SetEnvironmentVariable("OTOKUMAN_INSTALL_DIR", $null, [System.EnvironmentVariableTarget]::Machine)
                $completed += "環境変数解除: OTOKUMAN_INSTALL_DIR"
            }
        }
        $completed += "PATH / CLI ラッパー解除: $InstallDir"
        Write-Host "デプロイ先フォルダ ($InstallDir) は安全のため保持されました（不要な場合は手動で削除できます）。"

        # Data handling: keep by default, delete ONLY on -PurgeData with verification & prompt
        if ($PurgeData) {
            if (-not (Test-SafePathForPurge $DataDir)) {
                throw "DATA_DIR ($DataDir) は安全な削除対象パスではないため、誤削除防止により中止しました。"
            }
            if (Test-Path $DataDir) {
                $proceed = $ForcePurgeConfirm
                if (-not $proceed -and -not $WhatIfPreference) {
                    $ans = Read-Host "警告: $DataDir 配下の全データ（DB・画像・設定・バックアップ・ログ）を完全削除します。続行するには 'DELETE' と入力してください"
                    $proceed = ($ans -eq 'DELETE')
                }
                if ($WhatIfPreference -or $proceed) {
                    if ($PSCmdlet.ShouldProcess($DataDir, "DATA_DIR の完全削除 (-PurgeData)")) {
                        Remove-Item -Path $DataDir -Recurse -Force
                        $completed += "データ完全削除: $DataDir"
                    }
                } else {
                    Write-Host "確認が一致しなかったため、DATA_DIR ($DataDir) は保持されました。"
                }
            }
        } else {
            Write-Host "DATA_DIR ($DataDir) のデータは既定により保持されました。"
        }
    } catch {
        $failed += $_.Exception.Message
        Write-Warning "アンインストール中にエラーが発生しました。再実行することで安全に続行できます。"
        Write-Host "処理済み: $($completed -join ', ')"
        Write-Host "未処理/失敗: $($failed -join ', ')"
        throw
    }

    Write-Host "アンインストール完了（処理済み: $($completed -join ', ')）。"
    exit 0
}

# ==============================================================================
# INSTALL / REPAIR MODE (Idempotent; never overwrites DB / config / images)
# ==============================================================================
Assert-NoConflictingServiceInstallDir
Warn-IfUserProfileInstallDir -TargetDir $InstallDir
Ensure-DataDirectoriesAndACLs

Write-SetupLog "INFO" "otokuman セットアップを開始します (otokuman-ctl.ps1=$ScriptVersion, INSTALL_DIR=$InstallDir, DATA_DIR=$DataDir)"

# 2. Check / install Ollama (checks PATH + standard install paths; skips if already installed)
$ollamaExe = Find-OllamaExe
if ($SkipOllama) {
    Write-SetupLog "INFO" "-SkipOllama が指定されたため Ollama の導入をスキップします。"
} elseif (-not $ollamaExe) {
    Write-SetupLog "INFO" "Ollama が未導入のため導入を試みます。"
    if ($PSCmdlet.ShouldProcess("Ollama", "Ollama インストール")) {
        $installed = $false
        if (Get-Command winget -ErrorAction SilentlyContinue) {
            try {
                winget install --id Ollama.Ollama --silent --accept-package-agreements --accept-source-agreements
                # 0 = installed, -1978335189 (0x8A15002B) = already installed / no applicable upgrade
                if ($LASTEXITCODE -eq 0 -or $LASTEXITCODE -eq -1978335189) {
                    $installed = $true
                }
            } catch {
                Write-SetupLog "WARN" "winget による Ollama 導入でエラーが発生しました。"
            }
        }
        $ollamaExe = Find-OllamaExe
        if ($ollamaExe) { $installed = $true }
        if (-not $installed) {
            Write-SetupLog "INFO" "公式インストーラ (OllamaSetup.exe) をダウンロードします（数百MBかかります）..."
            $installer = Join-Path $env:TEMP "OllamaSetup.exe"
            Invoke-DownloadWithProgress -Url "https://ollama.com/download/OllamaSetup.exe" -OutFile $installer -Label "OllamaSetup.exe"
            $olProc = Start-Process -FilePath $installer -ArgumentList "/VERYSILENT /NORESTART" -PassThru
            [void](Wait-ProcessWithSpinner -Process $olProc -Label "Ollama をインストール中")
            Remove-Item $installer -Force -ErrorAction SilentlyContinue
            $ollamaExe = Find-OllamaExe
        }
    }
} else {
    Write-SetupLog "INFO" "Ollama は導入済みのためスキップします ($ollamaExe)。"
}

# 3. Set machine environment variables (spec 11.3)
$envVars = @{
    "OLLAMA_HOST"          = "127.0.0.1:11434"
    "OLLAMA_VULKAN"        = "1"
    "OLLAMA_KEEP_ALIVE"    = "5m"
    "OLLAMA_NUM_PARALLEL"  = "1"
    "OLLAMA_MODELS"        = $OllamaModelsDir
    "OTOKUMAN_INSTALL_DIR" = $InstallDir
    "OTOKUMAN_DATA_DIR"    = $DataDir
}
foreach ($kv in $envVars.GetEnumerator()) {
    if ($PSCmdlet.ShouldProcess("Machine Env $($kv.Key)", "環境変数設定")) {
        [System.Environment]::SetEnvironmentVariable($kv.Key, $kv.Value, [System.EnvironmentVariableTarget]::Machine)
    }
}

# 4. Register login-independent Ollama startup task with restart on failure
if (-not $SkipOllama -and $PSCmdlet.ShouldProcess($OllamaTaskName, "Ollama 常駐タスク登録（ログオン不要・異常終了時再起動）")) {
    if (-not $ollamaExe) { $ollamaExe = Find-OllamaExe }
    if ($ollamaExe) {
        $action = New-ScheduledTaskAction -Execute $ollamaExe -Argument "serve"
        $trigger = New-ScheduledTaskTrigger -AtStartup
        $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Days 0)
        $principal = New-ScheduledTaskPrincipal -UserId "NT AUTHORITY\SYSTEM" -LogonType ServiceAccount -RunLevel Highest
        Register-ScheduledTask -TaskName $OllamaTaskName -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force | Out-Null
    }
}

# 5. Prepare binaries in INSTALL_DIR (in-place by default; only copy when -BinarySourceDir is explicitly passed)
$cfgPath = Join-Path $DataDir "config.yaml"
$beforeVer = Get-InstalledOtokumanVersion
if ($BinarySourceDir -and (Test-Path $BinarySourceDir)) {
    Stop-OtokumanRuntime -CfgPath $cfgPath -IncludeTray

    $sameInstallDir = (Test-PathsEqual -PathA $BinarySourceDir -PathB $InstallDir)
    if (-not $sameInstallDir) {
        foreach ($bin in @("otokuman.exe", "updater.exe", "otokuman-tray.exe")) {
            $src = Join-Path $BinarySourceDir $bin
            $dst = Join-Path $InstallDir $bin
            if (Test-Path $src) {
                if ($PSCmdlet.ShouldProcess($dst, "バイナリ配置 ($bin)")) {
                    Copy-Item -Path $src -Destination $dst -Force
                }
            }
        }
        if ($PSCommandPath -and (Test-Path $PSCommandPath)) {
            $dstCtl = Join-Path $InstallDir "otokuman-ctl.ps1"
            if (-not (Test-PathsEqual -PathA $PSCommandPath -PathB $dstCtl)) {
                if ($PSCmdlet.ShouldProcess($dstCtl, "管理スクリプト配置 (otokuman-ctl.ps1)")) {
                    Copy-Item -Path $PSCommandPath -Destination $dstCtl -Force
                }
            }
        }
    }
    $srcExample = Join-Path $BinarySourceDir "config.yaml.example"
} else {
    $srcExample = Join-Path $InstallDir "config.yaml.example"
}

if ($srcExample -and (Test-Path $srcExample)) {
    if ($PSCmdlet.ShouldProcess((Join-Path $DataDir "config.yaml.example"), "config.yaml.example 配置")) {
        Copy-Item -Path $srcExample -Destination (Join-Path $DataDir "config.yaml.example") -Force
    }
    if ($ResetConfig) {
        Reset-ConfigFromExample -CfgPath $cfgPath -PreferredExamplePath $srcExample
    }
} elseif ($ResetConfig) {
    Reset-ConfigFromExample -CfgPath $cfgPath
}

Ensure-CliShimAndPath -TargetDir $InstallDir

# Allow inbound port 8080 from LocalSubnet (same LAN) only; remove any legacy block rule
Set-LanFirewallRule

# 6. Register (or repair path of) webapp & updater Windows Services
Ensure-ServicesRegistered

$webappExe = Join-Path $InstallDir "otokuman.exe"
if (Test-Path $webappExe) {
    if (-not (Test-Path $cfgPath) -and -not $WhatIfPreference) {
        & $webappExe check | Out-Null
    } elseif (-not $WhatIfPreference) {
        [void](Repair-ConfigOcrIndentation -CfgPath $cfgPath)
    }
    # Skip heavy Ollama VLM auto-pull if user already configured RapidOCR (unless -OcrModel was explicitly requested)
    $alreadyRapidOcr = $false
    if ((Test-Path $cfgPath) -and (-not $OcrModel)) {
        if (Select-String -Path $cfgPath -Pattern '^\s*provider:\s*rapidocr\b' -Quiet) {
            $alreadyRapidOcr = $true
        }
    }
    if ($alreadyRapidOcr) {
        Write-SetupLog "INFO" "config.yaml で RapidOCR が設定済みのため Ollama VLM 自動取得をスキップします。"
    } else {
        # Auto-detect hardware specs, pick recommended VLM model, pull via Ollama, and write ocr.model to config.yaml
        Invoke-OcrAutoSetup -CfgPath $cfgPath -RequestedModel $OcrModel -ForceSelect ($OcrModel -ne "")
    }
}

# Guide cloudflared service setup (interactive token input; NEVER logged)
if (Get-Command cloudflared -ErrorAction SilentlyContinue) {
    Write-SetupLog "INFO" "cloudflared が検出されました。トンネルをサービス登録する場合は別途 'cloudflared service install <TOKEN>' を実行してください（トークンはログに残りません）。"
} else {
    Write-SetupLog "INFO" "cloudflared は未導入です。外部公開時は Cloudflare Tunnel + Access を構成してください。"
}

# 7. Run otokuman.exe check, restart services, verify version, and display access URLs
if ((Test-Path $webappExe) -and -not $WhatIfPreference) {
    Write-SetupLog "INFO" "otokuman.exe check を実行します..."
    & $webappExe check

    $installedVer = Get-InstalledOtokumanVersion
    if ($installedVer -match '^v\d+\.') {
        Sync-UpdateStateAfterUpgrade -StateFilePath (Join-Path $DataDir "update_state.json") -InstalledTag $installedVer
    }

    Write-SetupLog "INFO" "セットアップ反映のためサービスを再起動します..."
    Restart-OtokumanServices -CfgPath $cfgPath -ExpectedVersion $(if ($installedVer -match '^v\d+\.') { $installedVer } else { "" })
    Register-TrayAutoStart -TargetDir $InstallDir
    Start-OtokumanTray -TargetDir $InstallDir

    [void](Show-VersionSummary -BeforeVersion $beforeVer -CfgPath $cfgPath -ExpectedVersion $(if ($installedVer -match '^v\d+\.') { $installedVer } else { "" }))
    Show-AccessURLs $cfgPath
}

Write-SetupLog "INFO" "otokuman セットアップが完了しました。"
