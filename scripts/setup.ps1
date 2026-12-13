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

[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'Medium')]
param(
    [switch]$Uninstall,
    [switch]$KeepData,
    [switch]$PurgeData,
    [Alias('-force-upgrade', 'force-upgrade')]
    [switch]$ForceUpgrade,
    [Alias('-reset-config', 'reset-config')]
    [switch]$ResetConfig,
    [string]$TargetVersion = "",
    [string]$InstallDir = "$env:ProgramFiles\otokuman",
    [string]$DataDir = "$env:ProgramData\otokuman",
    [string]$ServiceAccount = "NT AUTHORITY\LocalService",
    [string]$OllamaModelsDir = "$env:ProgramData\otokuman-ollama-models",
    [string]$BinarySourceDir = "",
    [switch]$SkipOllama,
    [switch]$ForcePurgeConfirm
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$AppName = "otokuman"
$WebappServiceName = "otokuman"
$UpdaterServiceName = "otokuman-updater"
$OllamaTaskName = "otokuman-ollama-autostart"
$FirewallRuleName = "otokuman-allow-lan-8080"
$LegacyBlockFirewallRule = "otokuman-block-external-8080"

if ($KeepData -and $PurgeData) {
    throw "-KeepData と -PurgeData は同時に指定できません。"
}
if ($PurgeData -and -not $Uninstall) {
    throw "-PurgeData は -Uninstall と併用してください。"
}
if ($ForceUpgrade -and $Uninstall) {
    throw "-ForceUpgrade と -Uninstall は同時に指定できません。"
}

# 1. Administrator privilege & OS version check
function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

if (-not (Test-IsAdmin)) {
    throw "このスクリプトは管理者権限で実行してください。"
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

    Write-SetupLog "INFO" "対象リリース: $tag (既存 DB・設定・画像は保持します)"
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

        # Stop running services temporarily
        $wasWebRunning = $false
        $wasUpdRunning = $false
        $wSvc = Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue
        if ($wSvc -and $wSvc.Status -eq 'Running') {
            $wasWebRunning = $true
            Stop-Service -Name $WebappServiceName -Force
        }
        $uSvc = Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue
        if ($uSvc -and $uSvc.Status -eq 'Running') {
            $wasUpdRunning = $true
            Stop-Service -Name $UpdaterServiceName -Force
        }

        if (-not (Test-Path $InstallDir)) {
            New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
        }
        Copy-Item -Path $newWeb -Destination (Join-Path $InstallDir "otokuman.exe") -Force
        Copy-Item -Path $newUpd -Destination (Join-Path $InstallDir "updater.exe") -Force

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

        # Always start services after upgrade so the web app is immediately accessible on LAN IP
        foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
            $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
            if ($svcObj) {
                try {
                    if ($svcObj.Status -eq 'Running') {
                        Restart-Service -Name $svcName -Force -ErrorAction Stop
                    } else {
                        Start-Service -Name $svcName -ErrorAction Stop
                    }
                    Write-SetupLog "INFO" "サービス ($svcName) を起動しました。"
                } catch {
                    Write-SetupLog "WARN" "サービス ($svcName) の起動に失敗しました: $($_.Exception.Message)"
                }
            }
        }

        $installedWeb = Join-Path $InstallDir "otokuman.exe"
        & $installedWeb version
        & $installedWeb check

        # Quick local healthz check after service start
        Start-Sleep -Seconds 2
        try {
            $hz = Invoke-RestMethod -Uri "http://127.0.0.1:8080/healthz" -TimeoutSec 5
            Write-SetupLog "INFO" "ヘルスチェック OK (/healthz status=$($hz.status))"
        } catch {
            Write-SetupLog "WARN" "/healthz にまだ応答がありません（サービス起動中の可能性があります）。"
        }

        Show-AccessURLs (Join-Path $DataDir "config.yaml")
        Write-SetupLog "INFO" "強制アップグレード ($tag) が完了しました。"
    } finally {
        Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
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
if ($BinarySourceDir -and (Test-Path $BinarySourceDir)) {
    # Stop running services temporarily before replacing executables on Windows
    $wasWebRunning = $false
    $wasUpdRunning = $false
    $wSvc = Get-Service -Name $WebappServiceName -ErrorAction SilentlyContinue
    if ($wSvc -and $wSvc.Status -eq 'Running') {
        $wasWebRunning = $true
        if ($PSCmdlet.ShouldProcess($WebappServiceName, "バイナリ更新のためサービス一時停止")) {
            Stop-Service -Name $WebappServiceName -Force
        }
    }
    $uSvc = Get-Service -Name $UpdaterServiceName -ErrorAction SilentlyContinue
    if ($uSvc -and $uSvc.Status -eq 'Running') {
        $wasUpdRunning = $true
        if ($PSCmdlet.ShouldProcess($UpdaterServiceName, "バイナリ更新のためサービス一時停止")) {
            Stop-Service -Name $UpdaterServiceName -Force
        }
    }

    foreach ($bin in @("otokuman.exe", "updater.exe")) {
        $src = Join-Path $BinarySourceDir $bin
        $dst = Join-Path $InstallDir $bin
        if (Test-Path $src) {
            if ($PSCmdlet.ShouldProcess($dst, "バイナリ配置 ($bin)")) {
                Copy-Item -Path $src -Destination $dst -Force
            }
        }
    }

    if ($wasWebRunning -and $PSCmdlet.ShouldProcess($WebappServiceName, "サービス再開")) {
        Start-Service -Name $WebappServiceName
    }
    if ($wasUpdRunning -and $PSCmdlet.ShouldProcess($UpdaterServiceName, "サービス再開")) {
        Start-Service -Name $UpdaterServiceName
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
    # Pull configured ocr.model if specified in config.yaml
    $cfgPath = Join-Path $DataDir "config.yaml"
    if (-not $SkipOllama -and (Test-Path $cfgPath)) {
        $modelLine = Select-String -Path $cfgPath -Pattern '^\s*model:\s*"?([^"#\s]+)"?' | Select-Object -First 1
        if ($modelLine -and $modelLine.Matches[0].Groups[1].Value) {
            $modelName = $modelLine.Matches[0].Groups[1].Value
            if (-not $ollamaExe) { $ollamaExe = Find-OllamaExe }
            if ($ollamaExe -and $PSCmdlet.ShouldProcess($modelName, "Ollama モデル取得 (ollama pull)")) {
                & $ollamaExe pull $modelName
            }
        }
    }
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

    # Start services automatically so the app is immediately reachable via local / LAN IP
    foreach ($svcName in @($WebappServiceName, $UpdaterServiceName)) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if ($svcObj) {
            try {
                if ($svcObj.Status -eq 'Running') {
                    Restart-Service -Name $svcName -Force -ErrorAction Stop
                } else {
                    Start-Service -Name $svcName -ErrorAction Stop
                }
                Write-SetupLog "INFO" "サービス ($svcName) を起動しました。"
            } catch {
                Write-SetupLog "WARN" "サービス ($svcName) の自動起動に失敗しました（config.yaml の設定を確認してください）: $($_.Exception.Message)"
            }
        }
    }

    Show-AccessURLs (Join-Path $DataDir "config.yaml")
}

Write-SetupLog "INFO" "otokuman セットアップが完了しました。"
