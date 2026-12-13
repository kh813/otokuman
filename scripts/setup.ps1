<#
.SYNOPSIS
    otokuman Windows Native セットアップ・修復・アンインストールスクリプト（冪等・管理者権限必須）
.DESCRIPTION
    仕様書第 11.2 章に基づき、INSTALL_DIR と DATA_DIR を分離して導入・修復・アンインストールを行います。
    - 既定で既存の DB・設定・画像には一切触れません。
    - -Uninstall は本アプリ専用のサービス・タスク・ファイアウォール規則・実行ファイルのみを解除し、既定でデータを保持します。
    - -Uninstall -PurgeData は確認プロンプトおよび安全なパス検証の後に DATA_DIR を削除します。
    - Ollama・取得済みモデル・cloudflared・Cloudflare Tunnel 自体は共有利用のため自動削除しません。
#>

[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'Medium', PositionalBinding = $false)]
param(
    [switch]$Uninstall,
    [switch]$KeepData,
    [switch]$PurgeData,
    [Alias('-force-upgrade', 'force-upgrade')]
    [switch]$ForceUpgrade,
    [Alias('-reset-config', 'reset-config')]
    [switch]$ResetConfig,
    [Alias('-setup-ocr', 'setup-ocr')]
    [switch]$SetupOcr,
    [Alias('-restart')]
    [switch]$Restart,
    [Alias('-start')]
    [switch]$Start,
    [Alias('-stop')]
    [switch]$Stop,
    [Alias('-status')]
    [switch]$Status,
    [string]$OcrModel = "",
    [string]$TargetVersion = "",
    [string]$InstallDir = "$env:ProgramFiles\otokuman",
    [string]$DataDir = "$env:ProgramData\otokuman",
    [string]$ServiceAccount = "NT AUTHORITY\LocalService",
    [string]$OllamaModelsDir = "$env:ProgramData\otokuman-ollama-models",
    [string]$BinarySourceDir = "",
    [switch]$SkipOllama,
    [switch]$ForcePurgeConfirm,
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$UnknownArgs
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Show-SetupUsage {
    Write-Host ""
    Write-Host "有効なオプション一覧 (setup.ps1):" -ForegroundColor Yellow
    Write-Host "  (オプションなし)        新規導入 / 修復（既存データは保持・完了後にサービス自動再起動）"
    Write-Host "  -ForceUpgrade           GitHub Releases から最新版を強制取得・検証して更新＋サービス自動再起動"
    Write-Host "  -Restart                otokuman / otokuman-updater サービスを再起動（手動プロセスも整理）"
    Write-Host "  -Start                  otokuman / otokuman-updater サービスを起動"
    Write-Host "  -Stop                   otokuman / otokuman-updater サービスおよび手動プロセスを停止"
    Write-Host "  -Status                 サービス稼働状態・稼働バージョン・OCR 状態・URL を表示"
    Write-Host "  -ResetConfig            config.yaml を最新の config.yaml.example で上書き"
    Write-Host "  -SetupOcr               PC スペック診断とおすすめ OCR モデルの自動セットアップ"
    Write-Host "  -OcrModel <名前>        使用する Ollama モデル名を手動指定"
    Write-Host "  -TargetVersion <タグ>   -ForceUpgrade 時の対象バージョンを指定 (例: v0.0.13)"
    Write-Host "  -SkipOllama             Ollama 導入・OCR 設定をスキップ"
    Write-Host "  -Uninstall              アプリ専用サービスと実行ファイルを解除（データは保持）"
    Write-Host "  -KeepData               -Uninstall 時にデータ保持を明示"
    Write-Host "  -PurgeData              -Uninstall 時に確認後 DATA_DIR も削除"
    Write-Host "  -WhatIf                 変更せず実行内容のみ事前確認"
    Write-Host ""
}

function Fail-InvalidOption {
    param([string]$Reason)
    Write-Host "【エラー】$Reason" -ForegroundColor Red
    Show-SetupUsage
    exit 2
}

if ($UnknownArgs -and $UnknownArgs.Count -gt 0) {
    Fail-InvalidOption ("無効なオプションまたは不明な引数が指定されました: " + ($UnknownArgs -join " "))
}

$AppName = "otokuman"
$WebappServiceName = "otokuman"
$UpdaterServiceName = "otokuman-updater"
$OllamaTaskName = "otokuman-ollama-autostart"
$FirewallRuleName = "otokuman-allow-lan-8080"
$LegacyBlockFirewallRule = "otokuman-block-external-8080"

$svcActionCount = @($Restart, $Start, $Stop, $Status | Where-Object { $_ }).Count
if ($svcActionCount -gt 1) {
    Fail-InvalidOption "-Restart / -Start / -Stop / -Status はいずれか 1 つだけ指定してください。"
}
if ($KeepData -and $PurgeData) {
    Fail-InvalidOption "-KeepData と -PurgeData は同時に指定できません。"
}
if ($PurgeData -and -not $Uninstall) {
    Fail-InvalidOption "-PurgeData は -Uninstall と併用してください。"
}
if ($ForceUpgrade -and $Uninstall) {
    Fail-InvalidOption "-ForceUpgrade と -Uninstall は同時に指定できません。"
}
if (($Restart -or $Start -or $Stop -or $Status) -and $Uninstall) {
    Fail-InvalidOption "サービス操作オプション (-Restart/-Start/-Stop/-Status) と -Uninstall は同時に指定できません。"
}
if (($Stop -or $Status) -and $ForceUpgrade) {
    Fail-InvalidOption "-Stop / -Status と -ForceUpgrade は同時に指定できません。"
}
if (($Stop -or $Status) -and ($SetupOcr -or $OcrModel)) {
    Fail-InvalidOption "-Stop / -Status と -SetupOcr / -OcrModel は同時に指定できません。"
}
if (($Stop -or $Status) -and $ResetConfig) {
    Fail-InvalidOption "-Stop / -Status と -ResetConfig は同時に指定できません。"
}
if ($ResetConfig -and $Uninstall) {
    Fail-InvalidOption "-ResetConfig と -Uninstall は同時に指定できません。"
}
if (($SetupOcr -or $OcrModel) -and $Uninstall) {
    Fail-InvalidOption "-SetupOcr / -OcrModel と -Uninstall は同時に指定できません。"
}
if ($SkipOllama -and ($SetupOcr -or $OcrModel)) {
    Fail-InvalidOption "-SkipOllama と -SetupOcr / -OcrModel は同時に指定できません。"
}
if ($TargetVersion -and -not $ForceUpgrade) {
    Fail-InvalidOption "-TargetVersion は -ForceUpgrade と併用してください。"
}

# 1. Administrator privilege & OS version check (-Status is read-only and allowed without elevation)
function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

if ((-not $Status) -and (-not (Test-IsAdmin))) {
    throw "このスクリプトは管理者権限で実行してください。（状態確認のみの -Status は一般権限でも実行できます）"
}

$osVer = [System.Environment]::OSVersion.Version
if ($osVer.Major -lt 10) {
    throw "Windows 10 / 11 以上が必要です (検出: $osVer)。"
}

$LogDir = Join-Path $DataDir "logs"
$LogFile = Join-Path $LogDir ("setup-" + (Get-Date -Format "yyyyMMdd") + ".log")

function Write-SetupLog {
    param([string]$Level, [string]$Message)
    $ts = (Get-Date).ToString("yyyy-MM-ddTHH:mm:ss+09:00")
    # Never log secret tokens or webhook URLs
    $safe = $Message -replace 'https?://(hooks\.slack\.com|chat\.googleapis\.com)/\S+', '[REDACTED]'
    $line = "[$ts] [$Level] $safe"
    Write-Host $line
    if (-not $WhatIfPreference -and (Test-Path $LogDir)) {
        Add-Content -Path $LogFile -Value $line -Encoding UTF8
    }
}

function Test-SafePathForPurge {
    param([string]$TargetPath)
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
    # Require the final leaf name to contain otokuman unless explicitly confirmed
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
        if ($listenLine -and $listenLine.Matches[0].Groups[1].Value) {
            if ($listenLine.Matches[0].Groups[1].Value -match ':(\d+)$') {
                $port = $Matches[1]
            }
        }
    }
    return $port
}

function Stop-OtokumanRuntime {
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

    foreach ($procName in @("otokuman", "updater")) {
        $procs = @(Get-Process -Name $procName -ErrorAction SilentlyContinue)
        if ($procs.Count -gt 0) {
            foreach ($p in $procs) {
                $pPath = "(不明)"
                try { if ($p.Path) { $pPath = $p.Path } } catch {}
                if ($PSCmdlet.ShouldProcess("${procName} (PID=$($p.Id))", "残存プロセス終了")) {
                    Write-SetupLog "INFO" "稼働中のプロセスを終了します: $procName (PID=$($p.Id), Path=$pPath)"
                    Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
                }
            }
        }
    }

    if (-not $WhatIfPreference) {
        for ($i = 0; $i -lt 10; $i++) {
            $left = @(Get-Process -Name "otokuman", "updater" -ErrorAction SilentlyContinue)
            if ($left.Count -eq 0) { break }
            Start-Sleep -Milliseconds 300
        }
    }
}

function Get-InstalledOtokumanVersion {
    $exe = Join-Path $InstallDir "otokuman.exe"
    if (-not (Test-Path $exe)) {
        return "(未導入)"
    }
    try {
        $out = (& $exe version 2>$null | Out-String).Trim()
        if ($out -match '^otokuman\s+(\S+)') {
            return $Matches[1]
        }
        if ($out) { return $out }
    } catch {}
    return "(取得失敗)"
}

function Show-VersionSummary {
    param([string]$BeforeVersion = "", [string]$CfgPath = "", [string]$ExpectedVersion = "")

    $exe = Join-Path $InstallDir "otokuman.exe"
    $binFull = "(未導入)"
    $binShort = "(未導入)"
    if (Test-Path $exe) {
        try {
            $binFull = (& $exe version 2>$null | Out-String).Trim()
            if ($binFull -match '^otokuman\s+(\S+)') {
                $binShort = $Matches[1]
            } elseif ($binFull) {
                $binShort = $binFull
            }
        } catch {
            $binFull = "(取得失敗)"
            $binShort = "(取得失敗)"
        }
    }

    $port = Get-ConfiguredPort -CfgPath $CfgPath
    $liveVer = "(応答なし)"
    try {
        $hz = Invoke-RestMethod -Uri "http://127.0.0.1:$port/healthz" -TimeoutSec 3
        if ($hz -and $hz.version) {
            $liveVer = "$($hz.version)"
        }
    } catch {}

    Write-Host ""
    Write-Host "============================================================" -ForegroundColor Cyan
    Write-Host "otokuman バージョン確認:" -ForegroundColor Cyan
    if ($BeforeVersion) {
        Write-Host "  更新前バージョン         : $BeforeVersion"
    }
    Write-Host "  インストール済みバイナリ : $binFull"
    if ($ExpectedVersion) {
        if ($liveVer -eq $ExpectedVersion) {
            Write-Host "  稼働中サービス (/healthz): $liveVer  [更新確認 OK]" -ForegroundColor Green
        } else {
            Write-Host "  稼働中サービス (/healthz): $liveVer  [警告: 期待 $ExpectedVersion と不一致]" -ForegroundColor Red
        }
    } elseif ($liveVer -ne "(応答なし)" -and $binShort -eq $liveVer) {
        Write-Host "  稼働中サービス (/healthz): $liveVer  [一致 OK]" -ForegroundColor Green
    } else {
        Write-Host "  稼働中サービス (/healthz): $liveVer" -ForegroundColor Yellow
    }
    Write-Host "============================================================" -ForegroundColor Cyan
}

function Ensure-ServicesRegistered {
    $webappExe = Join-Path $InstallDir "otokuman.exe"
    $updaterExe = Join-Path $InstallDir "updater.exe"
    if ((Test-Path $webappExe) -and (-not (Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue))) {
        if ($PSCmdlet.ShouldProcess($WebappServiceName, "otokuman Windows サービス登録")) {
            & $webappExe install --user $ServiceAccount
            sc.exe failure $WebappServiceName reset= 86400 actions= restart/5000/restart/15000/restart/30000 | Out-Null
        }
    }
    if ((Test-Path $updaterExe) -and (-not (Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue))) {
        if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "updater Windows サービス登録 (LocalSystem)")) {
            & $updaterExe install
            sc.exe failure $UpdaterServiceName reset= 86400 actions= restart/5000/restart/15000/restart/30000 | Out-Null
        }
    }
}

function Wait-HealthCheck {
    param([string]$CfgPath, [string]$ExpectedVersion = "", [int]$TimeoutSeconds = 12)
    $port = Get-ConfiguredPort -CfgPath $CfgPath
    $hz = $null
    for ($i = 0; $i -lt $TimeoutSeconds; $i++) {
        try {
            $hz = Invoke-RestMethod -Uri "http://127.0.0.1:$port/healthz" -TimeoutSec 2
            if ($hz) { break }
        } catch {}
        Start-Sleep -Seconds 1
    }

    if ($hz) {
        $verStr = ""
        $stStr = ""
        try { $verStr = "$($hz.version)" } catch {}
        try { $stStr = "$($hz.status)" } catch {}
        Write-SetupLog "INFO" "ヘルスチェック OK (/healthz status=$stStr, version=$verStr)"
        if ($ExpectedVersion -and $verStr -and ($verStr -ne $ExpectedVersion)) {
            Write-SetupLog "WARN" "稼働中バージョン ($verStr) が期待 ($ExpectedVersion) と異なります。別プロセスがポート $port を使用していないか確認してください。"
        }
    } else {
        Write-SetupLog "WARN" "http://127.0.0.1:$port/healthz から応答がありません（config.yaml の設定またはイベントログを確認してください）。"
    }

    try {
        $rz = Invoke-RestMethod -Uri "http://127.0.0.1:$port/readyz" -TimeoutSec 3
        if ($rz) {
            Write-SetupLog "INFO" "レディネス確認: ocr_ready=$($rz.ocr_ready) ($($rz.ocr_detail))"
        }
    } catch {}
}

function Start-OtokumanServices {
    param([string]$CfgPath, [string]$ExpectedVersion = "")
    Ensure-ServicesRegistered

    # Clear stray manually-started processes before starting Windows services
    foreach ($procName in @("otokuman", "updater")) {
        $svcName = if ($procName -eq "otokuman") { $WebappServiceName } else { $UpdaterServiceName }
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if (-not $svcObj -or $svcObj.Status -ne 'Running') {
            $stray = @(Get-Process -Name $procName -ErrorAction SilentlyContinue)
            foreach ($p in $stray) {
                if ($PSCmdlet.ShouldProcess("${procName} (PID=$($p.Id))", "手動起動プロセスの終了")) {
                    Write-SetupLog "INFO" "サービス外で起動していた $procName (PID=$($p.Id)) を終了します..."
                    Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
                }
            }
        }
    }

    foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if (-not $svcObj) {
            Write-SetupLog "WARN" "サービス ($svcName) が登録されていません。先に '.\scripts\setup.ps1' を実行してください。"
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
        Wait-HealthCheck -CfgPath $CfgPath -ExpectedVersion $ExpectedVersion
    }
}

function Restart-OtokumanServices {
    param([string]$CfgPath, [string]$ExpectedVersion = "")
    Stop-OtokumanRuntime
    Start-OtokumanServices -CfgPath $CfgPath -ExpectedVersion $ExpectedVersion
}

function Show-OtokumanStatus {
    param([string]$CfgPath)
    Write-Host ""
    Write-Host "---------------- otokuman サービス・稼働状況 ----------------"
    foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if ($svcObj) {
            $stType = ""
            try { $stType = " / StartType=$($svcObj.StartType)" } catch {}
            Write-Host "  サービス $svcName : $($svcObj.Status)$stType"
        } else {
            Write-Host "  サービス $svcName : 未登録"
        }
    }
    $procs = @(Get-Process -Name "otokuman", "updater" -ErrorAction SilentlyContinue)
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
    try {
        $hz = Invoke-RestMethod -Uri "http://127.0.0.1:$port/healthz" -TimeoutSec 3
        Write-Host "  /healthz 応答        : OK (status=$($hz.status), version=$($hz.version))"
    } catch {
        Write-Host "  /healthz 応答        : 応答なし (http://127.0.0.1:$port/healthz)"
    }
    try {
        $rz = Invoke-RestMethod -Uri "http://127.0.0.1:$port/readyz" -TimeoutSec 3
        Write-Host "  /readyz 応答         : db_ok=$($rz.db_ok), ocr_ready=$($rz.ocr_ready) ($($rz.ocr_detail))"
    } catch {
        Write-Host "  /readyz 応答         : 応答なし"
    }
    Write-Host "-------------------------------------------------------------"
    Show-AccessURLs $CfgPath
}

function Show-AccessURLs {
    param([string]$CfgPath)
    $listenAddr = "0.0.0.0:8080"
    if (Test-Path $CfgPath) {
        $listenLine = Select-String -Path $CfgPath -Pattern '^\s*listen:\s*"?([^"#\s]+)"?' | Select-Object -First 1
        if ($listenLine -and $listenLine.Matches[0].Groups[1].Value) {
            $listenAddr = $listenLine.Matches[0].Groups[1].Value
        }
    }
    $port = "8080"
    if ($listenAddr -match ':(\d+)$') { $port = $Matches[1] }

    Write-Host ""
    Write-Host "============================================================"
    Write-Host "otokuman アクセス URL:"
    Write-Host "  この PC から : http://127.0.0.1:$port/"
    if ($listenAddr -match '^(0\.0\.0\.0|\[::\]|):') {
        $lanIPs = Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
            Where-Object {
                $_.IPAddress -ne '127.0.0.1' -and
                $_.IPAddress -notlike '169.254.*' -and
                $_.PrefixOrigin -ne 'WellKnown'
            } | Select-Object -ExpandProperty IPAddress -Unique
        foreach ($ip in $lanIPs) {
            Write-Host "  LAN 内から   : http://${ip}:$port/"
        }
    } else {
        Write-Host "  指定アドレス : http://$listenAddr/"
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

    $hasIntelGpu = ($gpuNames | Where-Object { $_ -match 'Intel|Arc|Iris|UHD' } | Measure-Object).Count -gt 0
    $hasDiscreteGpu = ($gpuNames | Where-Object { $_ -match 'NVIDIA|GeForce|RTX|Radeon RX' } | Measure-Object).Count -gt 0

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

function Set-ConfigOcrModel {
    param([string]$CfgPath, [string]$ModelName)
    if (-not (Test-Path $CfgPath)) { return }
    $lines = Get-Content -Path $CfgPath -Encoding UTF8
    $out = New-Object System.Collections.Generic.List[string]
    $inOcr = $false
    $replaced = $false

    foreach ($line in $lines) {
        if ($line -match '^[A-Za-z0-9_]+:') {
            $inOcr = ($line -match '^ocr:\s*$')
        }
        if ($inOcr -and (-not $replaced) -and ($line -match '^(\s*)model:\s*.*$')) {
            $indent = $Matches[1]
            $out.Add("${indent}model: `"$ModelName`"")
            $replaced = $true
        } else {
            $out.Add($line)
        }
    }
    if ($replaced) {
        [System.IO.File]::WriteAllLines($CfgPath, $out, (New-Object System.Text.UTF8Encoding($false)))
    }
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
        if ($mLine -and $mLine.Matches[0].Groups[1].Value) {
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

    Write-SetupLog "INFO" "OCR モデル '$targetModel' を取得します（初回は数GBのダウンロードに数分かかります）..."
    $env:OLLAMA_HOST = "127.0.0.1:11434"
    & $exe pull $targetModel
    if ($LASTEXITCODE -ne 0) {
        Write-SetupLog "WARN" "ollama pull $targetModel に失敗しました (exit code: $LASTEXITCODE)。後で再実行してください。"
        return
    }

    if (Test-Path $CfgPath) {
        Set-ConfigOcrModel -CfgPath $CfgPath -ModelName $targetModel
        Write-SetupLog "INFO" "config.yaml の ocr.model を '$targetModel' に設定しました。"
    }
}

# ==============================================================================
# SERVICE CONTROL MODES (-Status / -Stop / -Start / -Restart)
# ==============================================================================
if ($Status) {
    Show-OtokumanStatus -CfgPath (Join-Path $DataDir "config.yaml")
    exit 0
}

if ($Stop) {
    Write-SetupLog "INFO" "otokuman サービスおよび稼働中プロセスを停止します..."
    Stop-OtokumanRuntime
    Write-SetupLog "INFO" "停止処理が完了しました。"
    exit 0
}

if (($Start -or $Restart) -and (-not $ForceUpgrade) -and (-not $SetupOcr) -and (-not $OcrModel)) {
    $cfgPath = Join-Path $DataDir "config.yaml"
    if ($ResetConfig) {
        $exampleCandidates = @(
            (Join-Path $DataDir "config.yaml.example")
        )
        if ($PSScriptRoot) {
            $rootDir = Split-Path -Parent $PSScriptRoot
            if ($rootDir) { $exampleCandidates = @((Join-Path $rootDir "config.yaml.example")) + $exampleCandidates }
        }
        $srcEx = $exampleCandidates | Where-Object { $_ -and (Test-Path $_) } | Select-Object -First 1
        if ($srcEx -and $PSCmdlet.ShouldProcess($cfgPath, "config.yaml を config.yaml.example で上書き")) {
            if (Test-Path $cfgPath) { Remove-Item -Path $cfgPath -Force }
            Copy-Item -Path $srcEx -Destination $cfgPath -Force
            Write-SetupLog "INFO" "-ResetConfig により config.yaml を $srcEx で上書きしました。"
        }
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
    Show-VersionSummary -CfgPath $cfgPath
    Show-AccessURLs $cfgPath
    exit 0
}

# ==============================================================================
# FORCE UPGRADE MODE (Download latest GitHub Release, verify SHA-256 & selftest, swap binaries)
# ==============================================================================
if ($ForceUpgrade) {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    $repo = "kh813/otokuman"
    $apiUrl = if ($TargetVersion) {
        "https://api.github.com/repos/$repo/releases/tags/$TargetVersion"
    } else {
        "https://api.github.com/repos/$repo/releases/latest"
    }

    Write-SetupLog "INFO" "GitHub Releases ($repo) から最新版を取得します..."
    $headers = @{ "User-Agent" = "otokuman-setup"; "Accept" = "application/vnd.github+json" }
    $rel = Invoke-RestMethod -Uri $apiUrl -Headers $headers -Method Get
    $tag = $rel.tag_name
    $zipAsset = $rel.assets | Where-Object { $_.name -eq "otokuman-win-x64.zip" } | Select-Object -First 1
    $chkAsset = $rel.assets | Where-Object { $_.name -eq "checksums.txt" } | Select-Object -First 1
    if (-not $zipAsset -or -not $chkAsset) {
        throw "リリース $tag に otokuman-win-x64.zip または checksums.txt が見つかりません。"
    }
    foreach ($u in @($zipAsset.browser_download_url, $chkAsset.browser_download_url)) {
        if ($u -notmatch '^https://(github\.com|[a-z0-9-]+\.githubusercontent\.com)/') {
            throw "許可されていないダウンロード元 URL を拒否しました: $u"
        }
    }

    $beforeVer = Get-InstalledOtokumanVersion
    Write-SetupLog "INFO" "対象リリース: $tag / 現在の導入バージョン: $beforeVer (既存 DB・設定・画像は保持します)"
    if ($WhatIfPreference) {
        Write-Host "WhatIf: $tag をダウンロード・SHA-256 検証・selftest 後、$InstallDir のバイナリを強制更新します。"
        exit 0
    }

    $tmpDir = Join-Path $env:TEMP ("otokuman-upgrade-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null
    try {
        $zipPath = Join-Path $tmpDir "otokuman-win-x64.zip"
        $chkPath = Join-Path $tmpDir "checksums.txt"
        $prevProg = $ProgressPreference
        $ProgressPreference = 'SilentlyContinue'
        Invoke-WebRequest -Uri $chkAsset.browser_download_url -OutFile $chkPath -Headers $headers -UseBasicParsing
        Invoke-WebRequest -Uri $zipAsset.browser_download_url -OutFile $zipPath -Headers $headers -UseBasicParsing
        $ProgressPreference = $prevProg

        # Verify SHA-256 checksum
        $chkLine = Get-Content $chkPath | Where-Object { $_ -match 'otokuman-win-x64\.zip\s*$' } | Select-Object -First 1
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

        # Stop running services AND any stray manual otokuman/updater processes holding port 8080
        Stop-OtokumanRuntime

        if (-not (Test-Path $InstallDir)) {
            New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
        }
        Copy-Item -Path $newWeb -Destination (Join-Path $InstallDir "otokuman.exe") -Force
        Copy-Item -Path $newUpd -Destination (Join-Path $InstallDir "updater.exe") -Force

        # Also refresh binaries next to setup.ps1 (e.g. C:\Shared\otokuman) if they exist there
        if ($PSScriptRoot) {
            $rootDir = Split-Path -Parent $PSScriptRoot
            if ($rootDir -and (Test-Path (Join-Path $rootDir "otokuman.exe"))) {
                Copy-Item -Path $newWeb -Destination (Join-Path $rootDir "otokuman.exe") -Force -ErrorAction SilentlyContinue
            }
            if ($rootDir -and (Test-Path (Join-Path $rootDir "updater.exe"))) {
                Copy-Item -Path $newUpd -Destination (Join-Path $rootDir "updater.exe") -Force -ErrorAction SilentlyContinue
            }
        }

        # Also update setup.ps1 and config.yaml.example next to the current script and in DATA_DIR
        $newSetup = Join-Path $extractDir "scripts\setup.ps1"
        if ((Test-Path $newSetup) -and $PSCommandPath -and (Test-Path $PSCommandPath)) {
            Copy-Item -Path $newSetup -Destination $PSCommandPath -Force
        }
        $newExample = Join-Path $extractDir "config.yaml.example"
        if (Test-Path $newExample) {
            if ($PSScriptRoot) {
                $rootDir = Split-Path -Parent $PSScriptRoot
                if ($rootDir -and (Test-Path $rootDir)) {
                    Copy-Item -Path $newExample -Destination (Join-Path $rootDir "config.yaml.example") -Force
                }
            }
            if (Test-Path $DataDir) {
                Copy-Item -Path $newExample -Destination (Join-Path $DataDir "config.yaml.example") -Force
            }
            if ($ResetConfig) {
                $cfgDest = Join-Path $DataDir "config.yaml"
                if (Test-Path $cfgDest) {
                    Remove-Item -Path $cfgDest -Force
                }
                Copy-Item -Path $newExample -Destination $cfgDest -Force
                Write-SetupLog "INFO" "-ResetConfig により config.yaml を最新の config.yaml.example で上書きしました。"
            }
        }

        Set-LanFirewallRule

        if ($SetupOcr -or $OcrModel) {
            Invoke-OcrAutoSetup -CfgPath (Join-Path $DataDir "config.yaml") -RequestedModel $OcrModel -ForceSelect $true
        }

        $installedWeb = Join-Path $InstallDir "otokuman.exe"
        & $installedWeb version
        & $installedWeb check

        # Always restart services after upgrade and verify the upgraded version responds on /healthz
        Write-SetupLog "INFO" "アップデート反映のためサービスを再起動します..."
        Restart-OtokumanServices -CfgPath (Join-Path $DataDir "config.yaml") -ExpectedVersion $tag

        Show-VersionSummary -BeforeVersion $beforeVer -CfgPath (Join-Path $DataDir "config.yaml") -ExpectedVersion $tag
        Show-AccessURLs (Join-Path $DataDir "config.yaml")
        Write-SetupLog "INFO" "強制アップグレード ($beforeVer -> $tag) とサービス再起動が完了しました。"
    } finally {
        Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
    exit 0
}

# ==============================================================================
# STANDALONE OCR AUTO-SETUP MODE (-SetupOcr without full install/upgrade)
# ==============================================================================
if ($SetupOcr -and (-not $Uninstall)) {
    Write-SetupLog "INFO" "ハードウェアスペック診断と OCR モデルの自動セットアップを開始します。"
    $cfgPath = Join-Path $DataDir "config.yaml"
    Invoke-OcrAutoSetup -CfgPath $cfgPath -RequestedModel $OcrModel -ForceSelect $true

    $installedWeb = Join-Path $InstallDir "otokuman.exe"
    if ((Test-Path $installedWeb) -and -not $WhatIfPreference) {
        & $installedWeb check
    }
    if (-not $WhatIfPreference) {
        Write-SetupLog "INFO" "OCR 設定反映のためサービスを再起動します..."
        Restart-OtokumanServices -CfgPath $cfgPath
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
        # Stop & uninstall updater service
        $updSvc = Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue
        if ($updSvc) {
            if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "updater サービス停止・登録解除")) {
                if ($updSvc.Status -ne 'Stopped') { Stop-Service -Name $UpdaterServiceName -Force -ErrorAction SilentlyContinue }
                $updExe = Join-Path $InstallDir "updater.exe"
                if (Test-Path $updExe) { & $updExe uninstall } else { sc.exe delete $UpdaterServiceName | Out-Null }
                $completed += "サービス解除: $UpdaterServiceName"
            }
        }

        # Stop & uninstall webapp service
        $webSvc = Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue
        if ($webSvc) {
            if ($PSCmdlet.ShouldProcess($WebappServiceName, "webapp サービス停止・登録解除")) {
                if ($webSvc.Status -ne 'Stopped') { Stop-Service -Name $WebappServiceName -Force -ErrorAction SilentlyContinue }
                $webExe = Join-Path $InstallDir "otokuman.exe"
                if (Test-Path $webExe) { & $webExe uninstall } else { sc.exe delete $WebappServiceName | Out-Null }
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

        # Remove INSTALL_DIR binaries
        if (Test-Path $InstallDir) {
            if (-not (Test-SafePathForPurge $InstallDir)) {
                throw "INSTALL_DIR ($InstallDir) は安全な削除対象パスではありません。中止します。"
            }
            if ($PSCmdlet.ShouldProcess($InstallDir, "実行ファイルディレクトリ削除")) {
                Remove-Item -Path $InstallDir -Recurse -Force
                $completed += "実行ファイル削除: $InstallDir"
            }
        }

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

# Ensure DATA_DIR subdirectories first
$dataSubDirs = @($DataDir, (Join-Path $DataDir "uploads"), (Join-Path $DataDir "uploads\images"), (Join-Path $DataDir "uploads\tmp"), (Join-Path $DataDir "backups"), (Join-Path $DataDir "logs"), (Join-Path $DataDir "update"))
foreach ($d in $dataSubDirs) {
    if (-not (Test-Path $d)) {
        if ($PSCmdlet.ShouldProcess($d, "ディレクトリ作成")) {
            New-Item -ItemType Directory -Path $d -Force | Out-Null
        }
    }
}

Write-SetupLog "INFO" "otokuman セットアップを開始します (INSTALL_DIR=$InstallDir, DATA_DIR=$DataDir)"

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
            Write-SetupLog "INFO" "公式インストーラ (OllamaSetup.exe) をダウンロードします..."
            $installer = Join-Path $env:TEMP "OllamaSetup.exe"
            if (Get-Command curl.exe -ErrorAction SilentlyContinue) {
                & curl.exe -fL --progress-bar -o $installer "https://ollama.com/download/OllamaSetup.exe"
            } else {
                $prevProg = $ProgressPreference
                $ProgressPreference = 'SilentlyContinue'
                Invoke-WebRequest -Uri "https://ollama.com/download/OllamaSetup.exe" -OutFile $installer -UseBasicParsing
                $ProgressPreference = $prevProg
            }
            Start-Process -FilePath $installer -ArgumentList "/VERYSILENT /NORESTART" -Wait
            Remove-Item $installer -Force -ErrorAction SilentlyContinue
            $ollamaExe = Find-OllamaExe
        }
    }
} else {
    Write-SetupLog "INFO" "Ollama は導入済みのためスキップします ($ollamaExe)。"
}

# 3. Set machine environment variables (spec 11.3)
$envVars = @{
    "OLLAMA_HOST"         = "127.0.0.1:11434"
    "OLLAMA_VULKAN"       = "1"
    "OLLAMA_KEEP_ALIVE"   = "5m"
    "OLLAMA_NUM_PARALLEL" = "1"
    "OLLAMA_MODELS"       = $OllamaModelsDir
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

# 5. Create INSTALL_DIR and copy binaries (auto-detect unzipped release folder if BinarySourceDir is omitted)
if (-not $BinarySourceDir) {
    $parentDir = Split-Path -Parent $PSScriptRoot
    if ($parentDir -and (Test-Path (Join-Path $parentDir "otokuman.exe"))) {
        $BinarySourceDir = $parentDir
    } elseif (Test-Path (Join-Path $PSScriptRoot "otokuman.exe")) {
        $BinarySourceDir = $PSScriptRoot
    }
}
if (-not (Test-Path $InstallDir)) {
    if ($PSCmdlet.ShouldProcess($InstallDir, "INSTALL_DIR 作成")) {
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    }
}
$beforeVer = Get-InstalledOtokumanVersion
if ($BinarySourceDir -and (Test-Path $BinarySourceDir)) {
    # Stop running services and any stray manual processes before replacing executables on Windows
    Stop-OtokumanRuntime

    foreach ($bin in @("otokuman.exe", "updater.exe")) {
        $src = Join-Path $BinarySourceDir $bin
        $dst = Join-Path $InstallDir $bin
        if (Test-Path $src) {
            if ($PSCmdlet.ShouldProcess($dst, "バイナリ配置 ($bin)")) {
                Copy-Item -Path $src -Destination $dst -Force
            }
        }
    }
}

# 6. Configure least-privilege NTFS ACLs:
#    - INSTALL_DIR: Administrators & SYSTEM full, ServiceAccount read/execute only
#    - DATA_DIR: Administrators & SYSTEM full, ServiceAccount modify ONLY (no Everyone access)
if ($PSCmdlet.ShouldProcess($DataDir, "DATA_DIR 最小権限 ACL 設定")) {
    icacls $DataDir /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F" "${ServiceAccount}:(OI)(CI)M" | Out-Null
}
if ($PSCmdlet.ShouldProcess($InstallDir, "INSTALL_DIR 管理者専用書込 ACL 設定")) {
    icacls $InstallDir /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F" "${ServiceAccount}:(OI)(CI)RX" | Out-Null
}

# Allow inbound port 8080 from LocalSubnet (same LAN) only; remove any legacy block rule
Set-LanFirewallRule

# 7. Register webapp & updater Windows Services
$webappExe = Join-Path $InstallDir "otokuman.exe"
$updaterExe = Join-Path $InstallDir "updater.exe"

if (Test-Path $webappExe) {
    if (-not (Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue)) {
        if ($PSCmdlet.ShouldProcess($WebappServiceName, "otokuman Windows サービス登録")) {
            & $webappExe install --user $ServiceAccount
            sc.exe failure $WebappServiceName reset= 86400 actions= restart/5000/restart/15000/restart/30000 | Out-Null
        }
    }
    # Ensure config.yaml exists before auto-selecting OCR model
    $cfgPath = Join-Path $DataDir "config.yaml"
    if (-not (Test-Path $cfgPath) -and -not $WhatIfPreference) {
        & $webappExe check | Out-Null
    }
    # Auto-detect hardware specs, pick recommended VLM model, pull via Ollama, and write ocr.model to config.yaml
    Invoke-OcrAutoSetup -CfgPath $cfgPath -RequestedModel $OcrModel -ForceSelect ($OcrModel -ne "")
}

if (Test-Path $updaterExe) {
    if (-not (Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue)) {
        if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "updater Windows サービス登録 (LocalSystem)")) {
            & $updaterExe install
            sc.exe failure $UpdaterServiceName reset= 86400 actions= restart/5000/restart/15000/restart/30000 | Out-Null
        }
    }
}

# Guide cloudflared service setup (interactive token input; NEVER logged)
if (Get-Command cloudflared -ErrorAction SilentlyContinue) {
    Write-SetupLog "INFO" "cloudflared が検出されました。トンネルをサービス登録する場合は別途 'cloudflared service install <TOKEN>' を実行してください（トークンはログに残りません）。"
} else {
    Write-SetupLog "INFO" "cloudflared は未導入です。外部公開時は Cloudflare Tunnel + Access を構成してください。"
}

# 8. Run otokuman.exe check, start services, and display access URLs
if ((Test-Path $webappExe) -and -not $WhatIfPreference) {
    Write-SetupLog "INFO" "otokuman.exe check を実行します..."
    & $webappExe check

    if ($BinarySourceDir) {
        $srcExample = Join-Path $BinarySourceDir "config.yaml.example"
        if (Test-Path $srcExample) {
            Copy-Item -Path $srcExample -Destination (Join-Path $DataDir "config.yaml.example") -Force
            if ($ResetConfig -and $PSCmdlet.ShouldProcess((Join-Path $DataDir "config.yaml"), "config.yaml を config.yaml.example で上書き")) {
                $cfgDest = Join-Path $DataDir "config.yaml"
                if (Test-Path $cfgDest) { Remove-Item -Path $cfgDest -Force }
                Copy-Item -Path $srcExample -Destination $cfgDest -Force
                Write-SetupLog "INFO" "-ResetConfig により config.yaml を config.yaml.example で上書きしました。"
            }
        }
    }

    # Restart services automatically so the updated binary & config are immediately live
    Write-SetupLog "INFO" "セットアップ反映のためサービスを再起動します..."
    Restart-OtokumanServices -CfgPath (Join-Path $DataDir "config.yaml")

    Show-VersionSummary -BeforeVersion $beforeVer -CfgPath (Join-Path $DataDir "config.yaml")
    Show-AccessURLs (Join-Path $DataDir "config.yaml")
}

Write-SetupLog "INFO" "otokuman セットアップが完了しました。"
