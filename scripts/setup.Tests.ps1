<#
.SYNOPSIS
    otokuman-ctl.ps1 の包括的自動テストスイート (Windows PowerShell 5.1 実行検証)
.DESCRIPTION
    構文検証・UTF-8 BOM 検証・無効オプション/矛盾組み合わせ拒否・サブコマンド解決・
    純粋関数ユニットテスト・実バイナリを使った -Status / -Version / -Help / -Uninstall -WhatIf の
    エンドツーエンド動作をすべて検証します。
#>
param(
    [string]$SetupScriptPath = (Join-Path (Split-Path -Parent $PSScriptRoot) "otokuman-ctl.ps1"),
    [string]$BuiltWebappExe = ""
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$script:Passed = 0
$script:Failed = 0
$script:Failures = New-Object System.Collections.Generic.List[string]

function Assert-True {
    param([bool]$Condition, [string]$Message)
    if ($Condition) {
        $script:Passed++
        Write-Host "  [PASS] $Message" -ForegroundColor Green
    } else {
        $script:Failed++
        $script:Failures.Add($Message)
        Write-Host "  [FAIL] $Message" -ForegroundColor Red
    }
}

function Assert-Equal {
    param($Expected, $Actual, [string]$Message)
    $ok = ($Expected -eq $Actual)
    if ($ok) {
        $script:Passed++
        Write-Host "  [PASS] $Message" -ForegroundColor Green
    } else {
        $script:Failed++
        $detail = "$Message (expected='$Expected', actual='$Actual')"
        $script:Failures.Add($detail)
        Write-Host "  [FAIL] $detail" -ForegroundColor Red
    }
}

function Invoke-SetupCLI {
    param([string[]]$ArgList)
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    if ($PSVersionTable.PSVersion.Major -ge 7) {
        $PSNativeCommandUseErrorActionPreference = $false
    }
    $psExe = if (Get-Command powershell.exe -ErrorAction SilentlyContinue) { "powershell.exe" } else { "pwsh" }
    $rawOut = & $psExe -NoProfile -ExecutionPolicy Bypass -File $SetupScriptPath @ArgList 2>&1
    $exitCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEAP
    if ($PSVersionTable.PSVersion.Major -ge 7) {
        $PSNativeCommandUseErrorActionPreference = $true
    }
    $text = (@($rawOut) | ForEach-Object { "$_" }) -join "`n"
    return [PSCustomObject]@{
        ExitCode = $exitCode
        Output   = $text
    }
}

function Invoke-SetupCommand {
    param([string]$CommandTail)
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    if ($PSVersionTable.PSVersion.Major -ge 7) {
        $PSNativeCommandUseErrorActionPreference = $false
    }
    $psExe = if (Get-Command powershell.exe -ErrorAction SilentlyContinue) { "powershell.exe" } else { "pwsh" }
    $fullCmd = "& '$SetupScriptPath' $CommandTail"
    $rawOut = & $psExe -NoProfile -ExecutionPolicy Bypass -Command $fullCmd 2>&1
    $exitCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEAP
    if ($PSVersionTable.PSVersion.Major -ge 7) {
        $PSNativeCommandUseErrorActionPreference = $true
    }
    $text = (@($rawOut) | ForEach-Object { "$_" }) -join "`n"
    return [PSCustomObject]@{
        ExitCode = $exitCode
        Output   = $text
    }
}

Write-Host "============================================================"
Write-Host "otokuman-ctl.ps1 自動テストスイートを開始します"
Write-Host "対象: $SetupScriptPath"
Write-Host "============================================================"

# ------------------------------------------------------------------
# 1. PowerShell 5.1 構文解析 & UTF-8 BOM チェック
# ------------------------------------------------------------------
Write-Host "`n[1] 構文解析・エンコーディング検査"
$parseErrors = $null
[void][System.Management.Automation.Language.Parser]::ParseFile((Resolve-Path $SetupScriptPath), [ref]$null, [ref]$parseErrors)
Assert-True ($null -eq $parseErrors -or $parseErrors.Count -eq 0) "PowerShell パーサーで構文エラーがないこと"

$bytes = [System.IO.File]::ReadAllBytes((Resolve-Path $SetupScriptPath))
$hasUtf8Bom = ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF)
Assert-True $hasUtf8Bom "otokuman-ctl.ps1 が UTF-8 BOM 付きであること（PS 5.1 日本語文字化け防止）"

$installPs1Path = Join-Path (Split-Path -Parent $SetupScriptPath) "install.ps1"
if (Test-Path $installPs1Path) {
    $instBytes = [System.IO.File]::ReadAllBytes($installPs1Path)
    $instHasBom = ($instBytes.Length -ge 3 -and $instBytes[0] -eq 0xEF -and $instBytes[1] -eq 0xBB -and $instBytes[2] -eq 0xBF)
    Assert-True (-not $instHasBom) "install.ps1 に UTF-8 BOM が付いていないこと（PS 5.1 irm | iex で CmdletBinding エラー防止）"
    $instRawText = [System.Text.Encoding]::UTF8.GetString($instBytes)
    $instParseErrs = $null
    [void][System.Management.Automation.Language.Parser]::ParseInput($instRawText, [ref]$null, [ref]$instParseErrs)
    Assert-True ($null -eq $instParseErrs -or $instParseErrs.Count -eq 0) "install.ps1 が ParseInput で構文エラーなく解析できること"

    # Real Windows PowerShell 5.1 Invoke-Expression (`irm | iex`) execution test!
    $prevIexDry = $env:OTOKUMAN_INSTALLER_DRYRUN
    $env:OTOKUMAN_INSTALLER_DRYRUN = "1"
    $psExeIex = if (Get-Command powershell.exe -ErrorAction SilentlyContinue) { "powershell.exe" } else { "pwsh" }
    $prevIexEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $false }
    $iexCmd = '$s = [System.IO.File]::ReadAllText(''' + $installPs1Path + ''', [System.Text.Encoding]::ASCII); Invoke-Expression $s'
    $iexOut = (& $psExeIex -NoProfile -ExecutionPolicy Bypass -Command $iexCmd 2>&1 | Out-String)
    $iexCode = $LASTEXITCODE
    $ErrorActionPreference = $prevIexEAP
    if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $true }
    $env:OTOKUMAN_INSTALLER_DRYRUN = $prevIexDry
    Assert-True ($iexCode -eq 0 -and $iexOut -match "OTOKUMAN_INSTALLER_DRYRUN_OK") "install.ps1 が実機 PS 5.1 の Invoke-Expression (iex) で構文エラーなく実行できること (exit=$iexCode, out=$iexOut)"
}

# ------------------------------------------------------------------
# 2. 無効オプション・不明引数・スペルミス・矛盾オプションの厳格拒否テスト
# ------------------------------------------------------------------
Write-Host "`n[2] 無効オプション・不明引数・矛盾組み合わせの拒否テスト (exit code != 0)"
$invalidCases = @(
    @{ Name = "不明なスイッチ (-InvalidOption)"; Args = @("-InvalidOption") },
    @{ Name = "不明な GNU 風オプション (--invalid-opt)"; Args = @("--invalid-opt") },
    @{ Name = "スペルミス (-forceupgrde)"; Args = @("-forceupgrde") },
    @{ Name = "不明な位置引数 (strayarg)"; Args = @("strayarg") },
    @{ Name = "サブコマンドのスペルミス (uninstll)"; Args = @("uninstll") },
    @{ Name = "余分な複数位置引数 (uninstall extra)"; Args = @("uninstall", "extra") },
    @{ Name = "矛盾: -Start -Stop"; Args = @("-Start", "-Stop") },
    @{ Name = "矛盾: -Restart -Status"; Args = @("-Restart", "-Status") },
    @{ Name = "矛盾: -Restart -Uninstall"; Args = @("-Restart", "-Uninstall") },
    @{ Name = "矛盾: -ForceUpgrade -Uninstall"; Args = @("-ForceUpgrade", "-Uninstall") },
    @{ Name = "矛盾: -Upgrade -ForceUpgrade"; Args = @("-Upgrade", "-ForceUpgrade") },
    @{ Name = "矛盾: --upgrade --force-upgrade"; Args = @("--upgrade", "--force-upgrade") },
    @{ Name = "矛盾: -Upgrade -Uninstall"; Args = @("-Upgrade", "-Uninstall") },
    @{ Name = "矛盾: -KeepData -PurgeData"; Args = @("-KeepData", "-PurgeData") },
    @{ Name = "矛盾: -PurgeData 単独"; Args = @("-PurgeData") },
    @{ Name = "矛盾: -KeepData 単独"; Args = @("-KeepData") },
    @{ Name = "矛盾: -TargetVersion 単独"; Args = @("-TargetVersion", "v0.0.15") },
    @{ Name = "矛盾: -SkipOllama -SetupOcr"; Args = @("-SkipOllama", "-SetupOcr") },
    @{ Name = "矛盾: -SetupRapidOcr -SetupOcr"; Args = @("-SetupRapidOcr", "-SetupOcr") },
    @{ Name = "矛盾: --setup-rapidocr -Uninstall"; Args = @("--setup-rapidocr", "-Uninstall") },
    @{ Name = "矛盾: -Stop -ForceUpgrade"; Args = @("-Stop", "-ForceUpgrade") },
    @{ Name = "矛盾: -Status -ResetConfig"; Args = @("-Status", "-ResetConfig") },
    @{ Name = "矛盾: ハイフンなし uninstall + -ForceUpgrade"; Args = @("uninstall", "-ForceUpgrade") }
)

foreach ($tc in $invalidCases) {
    $res = Invoke-SetupCLI -ArgList $tc.Args
    Assert-True ($res.ExitCode -ne 0) "$($tc.Name) を拒否すること (exit=$($res.ExitCode))"
    Assert-True ($res.Output -notmatch "otokuman アクセス URL") "$($tc.Name) で通常セットアップへ誤遷移しないこと"
}

# ------------------------------------------------------------------
# 3. 読み取り専用コマンド (-Help / help / -Version / version / -Status / status)
# ------------------------------------------------------------------
Write-Host "`n[3] 読み取り専用コマンド (-Help / -Version / -Status) の実行テスト"
$tmpRoot = Join-Path $env:TEMP ("otokuman-setup-test-" + [Guid]::NewGuid().ToString("N"))
$tmpInstall = Join-Path $tmpRoot "install-otokuman"
$tmpData = Join-Path $tmpRoot "data-otokuman"
New-Item -ItemType Directory -Path $tmpInstall -Force | Out-Null
New-Item -ItemType Directory -Path $tmpData -Force | Out-Null

try {
    foreach ($helpArg in @("-Help", "--help", "help")) {
        $res = Invoke-SetupCLI -ArgList @($helpArg)
        Assert-Equal 0 $res.ExitCode "otokuman-ctl.ps1 $helpArg が exit 0 で終了すること"
        Assert-True ($res.Output -match "有効なオプション一覧") "otokuman-ctl.ps1 $helpArg がヘルプを表示すること"
    }

    if ($BuiltWebappExe -and (Test-Path $BuiltWebappExe)) {
        Copy-Item -Path $BuiltWebappExe -Destination (Join-Path $tmpInstall "otokuman.exe") -Force
    }

    foreach ($verArg in @("-Version", "--version", "version")) {
        $res = Invoke-SetupCLI -ArgList @($verArg, "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
        Assert-Equal 0 $res.ExitCode "otokuman-ctl.ps1 $verArg が exit 0 で終了すること"
        Assert-True ($res.Output -match "otokuman-ctl\.ps1\s*:\s*v\d+\.\d+\.\d+") "otokuman-ctl.ps1 $verArg がスクリプトバージョンを表示すること"
        if ($BuiltWebappExe -and (Test-Path $BuiltWebappExe)) {
            Assert-True ($res.Output -match "otokuman\s*:\s*v") "otokuman-ctl.ps1 $verArg が導入済み otokuman.exe のバージョンを表示すること"
        }
    }

    foreach ($stArg in @("-Status", "--status", "status")) {
        $res = Invoke-SetupCLI -ArgList @($stArg, "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
        Assert-Equal 0 $res.ExitCode "otokuman-ctl.ps1 $stArg が exit 0 で終了すること"
        Assert-True ($res.Output -match "サービス・稼働状況") "otokuman-ctl.ps1 $stArg がステータスヘッダを表示すること"
    }

    # ------------------------------------------------------------------
    # 4. -Uninstall / --uninstall / uninstall / -Stop / --upgrade / --force-upgrade 経路テスト
    # ------------------------------------------------------------------
    Write-Host "`n[4] アンインストール・停止・--upgrade vs --force-upgrade 挙動テスト"
    $isAdminNow = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    foreach ($unArg in @("-Uninstall", "--uninstall", "uninstall")) {
        $res = Invoke-SetupCLI -ArgList @($unArg, "-WhatIf", "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
        if ($isAdminNow) {
            Assert-Equal 0 $res.ExitCode "otokuman-ctl.ps1 $unArg -WhatIf が exit 0 で終了すること"
            Assert-True ($res.Output -match "アンインストール") "otokuman-ctl.ps1 $unArg -WhatIf がアンインストール処理に入ること"
            Assert-True ($res.Output -notmatch "otokuman アクセス URL") "otokuman-ctl.ps1 $unArg -WhatIf でアクセス URL が表示されないこと"
            Assert-True ($res.Output -match "既定により保持されました") "otokuman-ctl.ps1 $unArg -WhatIf で既定データ保持メッセージが出ること"
        } else {
            Assert-True ($res.ExitCode -ne 0) "非管理者では otokuman-ctl.ps1 $unArg が管理者権限エラーで停止すること"
            Assert-True ($res.Output -notmatch "otokuman アクセス URL") "非管理者でもアクセス URL は表示されないこと"
        }
        Assert-True (Test-Path $tmpInstall) "-WhatIf では一時 INSTALL_DIR が削除されないこと"
        Assert-True (Test-Path $tmpData) "-WhatIf では一時 DATA_DIR が削除されないこと"
    }

    if ($isAdminNow) {
        foreach ($stopArg in @("-Stop", "--stop", "stop")) {
            $res = Invoke-SetupCLI -ArgList @($stopArg, "-WhatIf", "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
            Assert-Equal 0 $res.ExitCode "otokuman-ctl.ps1 $stopArg -WhatIf が exit 0 で終了すること"
            Assert-True ($res.Output -notmatch "otokuman アクセス URL") "otokuman-ctl.ps1 $stopArg -WhatIf でアクセス URL が表示されないこと"
        }

        # Broken / uninstalled state: --upgrade MUST fail and guide to --force-upgrade
        $emptyInstall = Join-Path $tmpRoot "empty-otokuman"
        New-Item -ItemType Directory -Path $emptyInstall -Force | Out-Null
        foreach ($upArg in @("-Upgrade", "--upgrade", "upgrade")) {
            $res = Invoke-SetupCLI -ArgList @($upArg, "-WhatIf", "-InstallDir", $emptyInstall, "-DataDir", $tmpData)
            Assert-True ($res.ExitCode -ne 0) "未導入状態で otokuman-ctl.ps1 $upArg が失敗して停止すること (exit=$($res.ExitCode))"
            Assert-True ($res.Output -match "--force-upgrade") "未導入状態で otokuman-ctl.ps1 $upArg が --force-upgrade を案内すること"
        }

        # Broken / uninstalled / service-not-running state: --force-upgrade MUST proceed cleanly
        foreach ($fupArg in @("-ForceUpgrade", "--force-upgrade", "force-upgrade")) {
            $res = Invoke-SetupCLI -ArgList @($fupArg, "-WhatIf", "-InstallDir", $emptyInstall, "-DataDir", $tmpData)
            Assert-Equal 0 $res.ExitCode "未導入・サービス未起動状態でも otokuman-ctl.ps1 $fupArg -WhatIf が正常に進行すること (out=$($res.Output))"
            Assert-True ($res.Output -match "強制アップグレード") "otokuman-ctl.ps1 $fupArg -WhatIf が強制アップグレード経路に入ること"
        }

        foreach ($rArg in @("-SetupRapidOcr", "--setup-rapidocr", "setup-rapidocr")) {
            $res = Invoke-SetupCLI -ArgList @($rArg, "-WhatIf", "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
            Assert-Equal 0 $res.ExitCode "otokuman-ctl.ps1 $rArg -WhatIf が exit 0 で終了すること"
            Assert-True ($res.Output -match "rapidocr") "otokuman-ctl.ps1 $rArg -WhatIf が RapidOCR セットアップ経路に入ること"
        }
        $resHybrid = Invoke-SetupCLI -ArgList @("--setup-rapidocr", "-OcrModel", "qwen2.5:3b", "-WhatIf", "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
        Assert-Equal 0 $resHybrid.ExitCode "otokuman-ctl.ps1 --setup-rapidocr -OcrModel qwen2.5:3b -WhatIf が許可されること"
        $resRapidOnly = Invoke-SetupCLI -ArgList @("--setup-rapidocr", "-SkipOllama", "-WhatIf", "-InstallDir", $tmpInstall, "-DataDir", $tmpData)
        Assert-Equal 0 $resRapidOnly.ExitCode "otokuman-ctl.ps1 --setup-rapidocr -SkipOllama -WhatIf が許可されること"
    }

    # ------------------------------------------------------------------
    # 4b. 対話 PowerShell (-Command) 呼び出し実機テスト (ユーザーがプロンプトで直接打つ形式!)
    # ------------------------------------------------------------------
    Write-Host "`n[4b] 対話 PowerShell (-Command) パーサー実機テスト"
    $cmdStatus = Invoke-SetupCommand "--status -InstallDir '$tmpInstall' -DataDir '$tmpData'"
    Assert-Equal 0 $cmdStatus.ExitCode "対話PS: otokuman-ctl.ps1 --status が exit 0 で成功すること (out=$($cmdStatus.Output))"
    $cmdVer = Invoke-SetupCommand "--version -InstallDir '$tmpInstall' -DataDir '$tmpData'"
    Assert-Equal 0 $cmdVer.ExitCode "対話PS: otokuman-ctl.ps1 --version が exit 0 で成功すること"
    $cmdHelp = Invoke-SetupCommand "--help"
    Assert-Equal 0 $cmdHelp.ExitCode "対話PS: otokuman-ctl.ps1 --help が exit 0 で成功すること"
    $cmdBad = Invoke-SetupCommand "--unknown-flag-xyz"
    Assert-True ($cmdBad.ExitCode -ne 0) "対話PS: otokuman-ctl.ps1 --unknown-flag-xyz が拒否されること (exit=$($cmdBad.ExitCode))"
    if ($isAdminNow) {
        $cmdRapid = Invoke-SetupCommand "--setup-rapidocr -WhatIf -InstallDir '$tmpInstall' -DataDir '$tmpData'"
        Assert-Equal 0 $cmdRapid.ExitCode "対話PS: otokuman-ctl.ps1 --setup-rapidocr -WhatIf が exit 0 で成功すること (out=$($cmdRapid.Output))"
        Assert-True ($cmdRapid.Output -match "rapidocr") "対話PS: --setup-rapidocr が RapidOCR 処理に入ること"

        $cmdRapidSkip = Invoke-SetupCommand "--setup-rapidocr --skip-ollama -WhatIf -InstallDir '$tmpInstall' -DataDir '$tmpData'"
        Assert-Equal 0 $cmdRapidSkip.ExitCode "対話PS: otokuman-ctl.ps1 --setup-rapidocr --skip-ollama -WhatIf が exit 0 で成功すること (out=$($cmdRapidSkip.Output))"

        $cmdForceReset = Invoke-SetupCommand "--force-upgrade --reset-config -WhatIf -InstallDir '$emptyInstall' -DataDir '$tmpData'"
        Assert-Equal 0 $cmdForceReset.ExitCode "対話PS: otokuman-ctl.ps1 --force-upgrade --reset-config -WhatIf が exit 0 で成功すること (out=$($cmdForceReset.Output))"

        $cmdUn = Invoke-SetupCommand "--uninstall -WhatIf -InstallDir '$tmpInstall' -DataDir '$tmpData'"
        Assert-Equal 0 $cmdUn.ExitCode "対話PS: otokuman-ctl.ps1 --uninstall -WhatIf が exit 0 で成功すること (out=$($cmdUn.Output))"
        Assert-True ($cmdUn.Output -notmatch "otokuman アクセス URL") "対話PS: --uninstall でアクセス URL が出ないこと"
    }

    # ------------------------------------------------------------------
    # 5. ドットソースによる純粋関数ユニットテスト
    # ------------------------------------------------------------------
    Write-Host "`n[5] 純粋関数ユニットテスト (dot-source)"
    . $SetupScriptPath

    # Resolve-SetupArguments (subcommand normalization & typo rejection)
    $rUn = Resolve-SetupArguments -RemainingArgs @("uninstall")
    Assert-Equal "" $rUn.Error "Resolve-SetupArguments: 'uninstall' にエラーがないこと"
    Assert-True $rUn.Uninstall "Resolve-SetupArguments: 'uninstall' -> Uninstall=$true"

    $rUp = Resolve-SetupArguments -RemainingArgs @("upgrade")
    Assert-Equal "" $rUp.Error "Resolve-SetupArguments: 'upgrade' にエラーがないこと"
    Assert-True $rUp.Upgrade "Resolve-SetupArguments: 'upgrade' -> Upgrade=$true"
    Assert-True (-not $rUp.ForceUpgrade) "Resolve-SetupArguments: 'upgrade' -> ForceUpgrade=$false"

    $rFUp = Resolve-SetupArguments -RemainingArgs @("--force-upgrade")
    Assert-Equal "" $rFUp.Error "Resolve-SetupArguments: '--force-upgrade' にエラーがないこと"
    Assert-True $rFUp.ForceUpgrade "Resolve-SetupArguments: '--force-upgrade' -> ForceUpgrade=$true"
    Assert-True (-not $rFUp.Upgrade) "Resolve-SetupArguments: '--force-upgrade' -> Upgrade=$false"

    $rRe = Resolve-SetupArguments -RemainingArgs @("restart")
    Assert-Equal "" $rRe.Error "Resolve-SetupArguments: 'restart' にエラーがないこと"
    Assert-True $rRe.Restart "Resolve-SetupArguments: 'restart' -> Restart=$true"

    $rOcr = Resolve-SetupArguments -RemainingArgs @("setup-ocr")
    Assert-Equal "" $rOcr.Error "Resolve-SetupArguments: 'setup-ocr' にエラーがないこと"
    Assert-True $rOcr.SetupOcr "Resolve-SetupArguments: 'setup-ocr' -> SetupOcr=$true"

    $rRapid = Resolve-SetupArguments -RemainingArgs @("--setup-rapidocr")
    Assert-Equal "" $rRapid.Error "Resolve-SetupArguments: '--setup-rapidocr' にエラーがないこと"
    Assert-True $rRapid.SetupRapidOcr "Resolve-SetupArguments: '--setup-rapidocr' -> SetupRapidOcr=$true"

    $rBad = Resolve-SetupArguments -RemainingArgs @("uninstll")
    Assert-True ($rBad.Error -ne "") "Resolve-SetupArguments: スペルミス 'uninstll' をエラー拒否すること"

    # Test-SafePathForPurge
    Assert-True (-not (Test-SafePathForPurge "C:\")) "Test-SafePathForPurge: C:\ を拒否"
    Assert-True (-not (Test-SafePathForPurge $env:SystemRoot)) "Test-SafePathForPurge: Windows フォルダを拒否"
    Assert-True (-not (Test-SafePathForPurge $env:ProgramFiles)) "Test-SafePathForPurge: Program Files を拒否"
    Assert-True (-not (Test-SafePathForPurge $env:ProgramData)) "Test-SafePathForPurge: ProgramData を拒否"
    Assert-True (-not (Test-SafePathForPurge "C:\Users")) "Test-SafePathForPurge: C:\Users を拒否"
    Assert-True (-not (Test-SafePathForPurge "C:\Temp\some-other-app")) "Test-SafePathForPurge: otokuman を含まないパスを拒否"
    Assert-True (Test-SafePathForPurge "C:\ProgramData\otokuman") "Test-SafePathForPurge: C:\ProgramData\otokuman を許可"
    Assert-True (Test-SafePathForPurge "C:\otokuman") "Test-SafePathForPurge: C:\otokuman を許可"
    Assert-True (Test-SafePathForPurge "C:\Program Files\otokuman") "Test-SafePathForPurge: C:\Program Files\otokuman を許可"
    Assert-True (Test-SafePathForPurge $tmpData) "Test-SafePathForPurge: 一時 data-otokuman パスを許可"

    # Get-ConfiguredPort
    $cfgTest = Join-Path $tmpData "config.yaml"
    Assert-Equal "8080" (Get-ConfiguredPort -CfgPath $cfgTest) "Get-ConfiguredPort: 設定ファイル未存在時は既定 8080"
    Set-Content -Path $cfgTest -Encoding UTF8 -Value @"
server:
  listen: "0.0.0.0:9191"
ocr:
  model: ""
"@
    Assert-Equal "9191" (Get-ConfiguredPort -CfgPath $cfgTest) "Get-ConfiguredPort: listen 0.0.0.0:9191 から 9191 を抽出"

    # Set-ConfigOcrModel
    $replaced = Set-ConfigOcrModel -CfgPath $cfgTest -ModelName "qwen2.5vl:3b"
    Assert-True $replaced "Set-ConfigOcrModel: ocr.model 置換に成功すること"
    $cfgAfter = Get-Content -Path $cfgTest -Raw -Encoding UTF8
    Assert-True ($cfgAfter -match 'model:\s*"qwen2\.5vl:3b"') "Set-ConfigOcrModel: ocr.model が qwen2.5vl:3b に書き換わること"
    Assert-True ($cfgAfter -match 'listen:\s*"0\.0\.0\.0:9191"') "Set-ConfigOcrModel: 他セクションの設定が保持されること"

    # Set-ConfigOcrModel when model: line is missing inside ocr: section
    $cfgNoModel = Join-Path $tmpData "config-nomodel.yaml"
    Set-Content -Path $cfgNoModel -Encoding UTF8 -Value @"
ocr:
  provider: ollama
server:
  listen: "0.0.0.0:8080"
"@
    $inserted = Set-ConfigOcrModel -CfgPath $cfgNoModel -ModelName "gemma3:4b"
    Assert-True $inserted "Set-ConfigOcrModel: model 行欠落時でも追記に成功すること"
    $cfgNoModelAfter = Get-Content -Path $cfgNoModel -Raw -Encoding UTF8
    Assert-True ($cfgNoModelAfter -match 'model:\s*"gemma3:4b"') "Set-ConfigOcrModel: 追記された ocr.model が保存されること"

    # Set-ConfigOcrProvider (rapidocr + Windows path in single quotes)
    $setProvOk = Set-ConfigOcrProvider -CfgPath $cfgNoModel -ProviderName "rapidocr" -PythonBinPath "C:\Program Files\otokuman\venv\Scripts\python.exe"
    Assert-True $setProvOk "Set-ConfigOcrProvider: rapidocr 設定に成功すること"
    $cfgProvAfter = Get-Content -Path $cfgNoModel -Raw -Encoding UTF8
    Assert-True ($cfgProvAfter -match 'provider:\s*rapidocr') "Set-ConfigOcrProvider: provider が rapidocr に書き換わること"
    Assert-True ($cfgProvAfter -match "python_bin:\s*'C:\\Program Files\\otokuman\\venv\\Scripts\\python\.exe'") "Set-ConfigOcrProvider: python_bin が安全なシングルクォートで保存されること"

    # Regression test: 4-space indented YAML generated by yaml.v3 (without python_bin) MUST keep 4-space indent
    $cfg4Space = Join-Path $tmpData "config-4space.yaml"
    Set-Content -Path $cfg4Space -Encoding UTF8 -Value @"
server:
    listen: 0.0.0.0:8080
    public_url: ""
    static_dir: ""
auth:
    mode: none
    team_domain: ""
    audience: ""
    allowed_emails: []
ocr:
    provider: ollama
    base_url: http://127.0.0.1:11434
    model: ""
    timeout_sec: 120
    max_image_px: 1600
    keep_alive: 5m
    rate_limit_per_min: 10
upload:
    max_bytes: 10485760
timezone: Asia/Tokyo
"@
    $ok4 = Set-ConfigOcrProvider -CfgPath $cfg4Space -ProviderName "rapidocr" -PythonBinPath "C:\Program Files\otokuman\venv\Scripts\python.exe"
    Assert-True $ok4 "Set-ConfigOcrProvider (4-space YAML): 更新に成功すること"
    [void](Set-ConfigOcrModel -CfgPath $cfg4Space -ModelName "qwen2.5:3b")
    $cfg4After = Get-Content -Path $cfg4Space -Raw -Encoding UTF8
    Assert-True ($cfg4After -match '(?m)^    provider: rapidocr\r?$') "Set-ConfigOcrProvider (4-space YAML): provider が 4 スペースインデントを維持すること"
    Assert-True ($cfg4After -match "(?m)^    python_bin: 'C:\\Program Files\\otokuman\\venv\\Scripts\\python\.exe'\r?$") "Set-ConfigOcrProvider (4-space YAML): 追記された python_bin が 4 スペースインデントになること"
    Assert-True ($cfg4After -match '(?m)^    model: "qwen2\.5:3b"\r?$') "Set-ConfigOcrModel (4-space YAML): model が 4 スペースインデントを維持すること"

    # Regression test: Repair-ConfigOcrIndentation fixes broken 2-space python_bin inside 4-space ocr: block
    $cfgBroken = Join-Path $tmpData "config-broken-indent.yaml"
    Set-Content -Path $cfgBroken -Encoding UTF8 -Value @"
server:
    listen: 0.0.0.0:8080
auth:
    mode: none
ocr:
    provider: rapidocr
    base_url: http://127.0.0.1:11434
    model: "qwen2.5:3b"
    timeout_sec: 120
    max_image_px: 1600
    keep_alive: 5m
    rate_limit_per_min: 10
  python_bin: 'C:\Program Files\otokuman\ocr-venv\Scripts\python.exe'
upload:
    max_bytes: 10485760
timezone: Asia/Tokyo
"@
    $repaired = Repair-ConfigOcrIndentation -CfgPath $cfgBroken
    Assert-True $repaired "Repair-ConfigOcrIndentation: 4スペースブロック内の2スペース python_bin 不整合を修復すること"
    $cfgRepaired = Get-Content -Path $cfgBroken -Raw -Encoding UTF8
    Assert-True ($cfgRepaired -match "(?m)^    python_bin: 'C:\\Program Files\\otokuman\\ocr-venv\\Scripts\\python\.exe'\r?$") "Repair-ConfigOcrIndentation: python_bin が 4 スペースに揃えられること"
    $repairedAgain = Repair-ConfigOcrIndentation -CfgPath $cfgBroken
    Assert-True (-not $repairedAgain) "Repair-ConfigOcrIndentation: 修復済みファイルには再書込みしない（冪等）こと"

    if ($BuiltWebappExe -and (Test-Path $BuiltWebappExe)) {
        $chkDir = Join-Path $tmpRoot "yaml-check-data"
        New-Item -ItemType Directory -Path $chkDir -Force | Out-Null
        Copy-Item -Path $cfg4Space -Destination (Join-Path $chkDir "config.yaml") -Force
        $prevD1 = $env:OTOKUMAN_DATA_DIR
        $env:OTOKUMAN_DATA_DIR = $chkDir
        $prevEAP1 = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $false }
        $chkYamlOut = (& $BuiltWebappExe check 2>&1 | Out-String)
        $ErrorActionPreference = $prevEAP1
        if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $true }
        $env:OTOKUMAN_DATA_DIR = $prevD1
        Assert-True ($chkYamlOut -notmatch 'YAML.*構文が不正') "otokuman.exe check: 4スペース YAML + Set-ConfigOcrProvider 後に YAML 構文エラーが出ないこと (out=$chkYamlOut)"

        Copy-Item -Path $cfgBroken -Destination (Join-Path $chkDir "config.yaml") -Force
        $prevD2 = $env:OTOKUMAN_DATA_DIR
        $env:OTOKUMAN_DATA_DIR = $chkDir
        $prevEAP2 = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $false }
        $chkRepOut = (& $BuiltWebappExe check 2>&1 | Out-String)
        $ErrorActionPreference = $prevEAP2
        if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $true }
        $env:OTOKUMAN_DATA_DIR = $prevD2
        Assert-True ($chkRepOut -notmatch 'YAML.*構文が不正') "otokuman.exe check: Repair-ConfigOcrIndentation 修復後に YAML 構文エラーが出ないこと (out=$chkRepOut)"
    }

    # Regression test: Test-IsOtokumanProcess MUST NOT match third-party updater.exe (e.g. Acronis)
    Assert-True (Test-IsOtokumanProcess -ProcessName "otokuman" -ProcessPath "C:\Program Files\otokuman\otokuman.exe" -TargetInstallDir "C:\Program Files\otokuman") "Test-IsOtokumanProcess: otokuman.exe は対象"
    Assert-True (-not (Test-IsOtokumanProcess -ProcessName "otokuman-tray" -ProcessPath "C:\Program Files\otokuman\otokuman-tray.exe" -TargetInstallDir "C:\Program Files\otokuman")) "Test-IsOtokumanProcess: 通常停止時は otokuman-tray を維持（除外）"
    Assert-True (Test-IsOtokumanProcess -ProcessName "otokuman-tray" -ProcessPath "C:\Program Files\otokuman\otokuman-tray.exe" -TargetInstallDir "C:\Program Files\otokuman" -IncludeTray) "Test-IsOtokumanProcess: -IncludeTray 指定時は otokuman-tray も終了対象"
    Assert-True (Test-IsOtokumanProcess -ProcessName "updater" -ProcessPath "C:\Program Files\otokuman\updater.exe" -TargetInstallDir "C:\Program Files\otokuman") "Test-IsOtokumanProcess: INSTALL_DIR 配下の updater.exe は対象"
    Assert-True (Test-IsOtokumanProcess -ProcessName "updater" -ProcessPath "C:\Shared\otokuman\updater.exe" -TargetInstallDir "C:\Program Files\otokuman" -ScriptRootDir "C:\Shared\otokuman") "Test-IsOtokumanProcess: otokuman フォルダの updater.exe は対象"
    Assert-True (-not (Test-IsOtokumanProcess -ProcessName "updater" -ProcessPath "C:\Program Files (x86)\Common Files\Acronis\Agent\bin\updater.exe" -TargetInstallDir "C:\Program Files\otokuman" -ScriptRootDir "C:\Shared\otokuman")) "Test-IsOtokumanProcess: Acronis の updater.exe は絶対に終了対象にしないこと"
    Assert-True (-not (Test-IsOtokumanProcess -ProcessName "updater" -ProcessPath "" -TargetInstallDir "C:\Program Files\otokuman")) "Test-IsOtokumanProcess: パス不明の updater.exe は誤終了防止のため対象外とすること"

    # ------------------------------------------------------------------
    # 6. 実機 E2E テスト (Windows): ポータブル Python ダウンロード -> INSTALL_DIR\python 展開
    #    -> INSTALL_DIR\ocr-venv 作成 -> rapidocr-onnxruntime 導入 -> 実画像推論 -> otokuman.exe check
    # ------------------------------------------------------------------
    if ($isAdminNow -and $env:OTOKUMAN_SKIP_RAPIDOCR_E2E -ne "1") {
        Write-Host "`n[6] 実機 E2E テスト: ポータブル Python + venv + rapidocr-onnxruntime + Go バイナリ連携"
        $e2eInstall = Join-Path $tmpRoot "e2e-install-otokuman"
        $e2eData = Join-Path $tmpRoot "e2e-data-otokuman"
        New-Item -ItemType Directory -Path $e2eInstall -Force | Out-Null
        New-Item -ItemType Directory -Path $e2eData -Force | Out-Null
        if ($BuiltWebappExe -and (Test-Path $BuiltWebappExe)) {
            Copy-Item -Path $BuiltWebappExe -Destination (Join-Path $e2eInstall "otokuman.exe") -Force
        }
        $e2eCfg = Join-Path $e2eData "config.yaml"
        Set-Content -Path $e2eCfg -Encoding UTF8 -Value @"
server:
  listen: "127.0.0.1:18080"
auth:
  mode: none
ocr:
  provider: ollama
  base_url: "http://127.0.0.1:11434"
  model: ""
  python_bin: ""
timezone: "Asia/Tokyo"
"@
        $e2eRes = Invoke-SetupCommand "--setup-rapidocr --skip-ollama -SkipService -InstallDir '$e2eInstall' -DataDir '$e2eData'"
        Assert-Equal 0 $e2eRes.ExitCode "Windows 実機 E2E: otokuman-ctl.ps1 --setup-rapidocr --skip-ollama -SkipService が exit 0 で完了すること (out=$($e2eRes.Output))"

        $portablePy = Join-Path $e2eInstall "python\python.exe"
        $venvPy = Join-Path $e2eInstall "venv\Scripts\python.exe"
        Assert-True (Test-Path $portablePy) "ポータブル Python が INSTALL_DIR\python\python.exe に展開されていること"
        Assert-True (Test-Path $venvPy) "専用 venv が INSTALL_DIR\venv\Scripts\python.exe に作成されていること"

        $e2eCfgAfter = Get-Content -Path $e2eCfg -Raw -Encoding UTF8
        Assert-True ($e2eCfgAfter -match 'provider:\s*rapidocr') "config.yaml の ocr.provider が rapidocr に更新されていること"
        Assert-True ($e2eCfgAfter -match 'venv\\Scripts\\python\.exe') "config.yaml の ocr.python_bin が INSTALL_DIR\venv を指していること"

        if (Test-Path $venvPy) {
            # Generate a real PNG test image and run rapidocr_extract.py end-to-end
            $testPng = Join-Path $tmpRoot "test_voucher.png"
            $extractPy = Join-Path (Split-Path -Parent $PSScriptRoot) "internal\ocr\rapidocr_extract.py"
            & $venvPy -c "import struct,zlib,sys; w,h=200,80; raw=b''.join(b'\x00'+b'\xff\xff\xff'*w for _ in range(h)); ch=lambda t,d: struct.pack('>I',len(d))+t+d+struct.pack('>I',zlib.crc32(t+d)&0xffffffff); open(sys.argv[1],'wb').write(b'\x89PNG\r\n\x1a\n'+ch(b'IHDR',struct.pack('>IIBBBBB',w,h,8,2,0,0,0))+ch(b'IDAT',zlib.compress(raw))+ch(b'IEND',b''))" $testPng
            $prevInfEAP = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $false }
            $infOut = (& $venvPy -X utf8 $extractPy $testPng 2>&1 | Out-String)
            $infExit = $LASTEXITCODE
            $ErrorActionPreference = $prevInfEAP
            if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $true }
            Assert-True ($infExit -eq 0 -and $infOut -match '"ok":\s*true') "Windows 実機 E2E: rapidocr_extract.py が実画像に対して推論成功 (ok: true) を返すこと (exit=$infExit, out=$infOut)"
        }

        $e2eWeb = Join-Path $e2eInstall "otokuman.exe"
        if (Test-Path $e2eWeb) {
            $prevInst = $env:OTOKUMAN_INSTALL_DIR
            $prevData = $env:OTOKUMAN_DATA_DIR
            $env:OTOKUMAN_INSTALL_DIR = $e2eInstall
            $env:OTOKUMAN_DATA_DIR = $e2eData
            $prevEAP = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $false }
            $goChk = (& $e2eWeb check 2>&1 | Out-String)
            $ErrorActionPreference = $prevEAP
            if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $true }
            $env:OTOKUMAN_INSTALL_DIR = $prevInst
            $env:OTOKUMAN_DATA_DIR = $prevData
            Assert-True ($goChk -match '\[OK\] OCR.*rapidocr') "Windows 実機 E2E: Go バイナリ (otokuman.exe check) がポータブル RapidOCR (日本語モデル) を [OK] と認識すること (out=$goChk)"
        }
    }

    # Parse-OtokumanVersionString
    Assert-Equal "v0.0.15" (Parse-OtokumanVersionString "otokuman v0.0.15 (commit: abc1234, built: 2026-12-13T00:00:00Z)") "Parse-OtokumanVersionString: 標準出力からバージョン抽出"
    Assert-Equal "(取得失敗)" (Parse-OtokumanVersionString "") "Parse-OtokumanVersionString: 空文字列を安全に扱う"

    # Test-ServiceImagePathMatches & Get-ExeDirFromServicePath
    Assert-True (Test-ServiceImagePathMatches '"C:\Program Files\otokuman\otokuman.exe" serve' 'C:\Program Files\otokuman\otokuman.exe') "Test-ServiceImagePathMatches: 引用符付き正規パス一致"
    Assert-True (Test-ServiceImagePathMatches 'C:\Program Files\otokuman\otokuman.exe serve' 'C:\Program Files\otokuman\otokuman.exe') "Test-ServiceImagePathMatches: 引用符なし空白ありパス一致"
    Assert-True (-not (Test-ServiceImagePathMatches '"C:\Shared\otokuman\otokuman.exe" serve' 'C:\Program Files\otokuman\otokuman.exe')) "Test-ServiceImagePathMatches: 別フォルダ登録 (C:\Shared) の不一致を検出"
    Assert-True (-not (Test-ServiceImagePathMatches '' 'C:\Program Files\otokuman\otokuman.exe')) "Test-ServiceImagePathMatches: 空パスを不一致として検出"

    Assert-Equal "C:\otokuman" (Get-ExeDirFromServicePath '"C:\otokuman\otokuman.exe" serve') "Get-ExeDirFromServicePath: C:\otokuman を抽出"
    Assert-Equal "C:\Program Files\otokuman" (Get-ExeDirFromServicePath 'C:\Program Files\otokuman\otokuman.exe serve') "Get-ExeDirFromServicePath: 空白含むパスからディレクトリ抽出"
    Assert-Equal "" (Get-ExeDirFromServicePath "") "Get-ExeDirFromServicePath: 空パスは空文字を返す"

    # Test-PathsEqual & Update-PathEntryList
    Assert-True (Test-PathsEqual "C:\otokuman\" "c:\OTOKUMAN") "Test-PathsEqual: 末尾スラッシュ・大文字小文字を吸収して一致"
    Assert-True (-not (Test-PathsEqual "C:\otokuman" "C:\Program Files\otokuman")) "Test-PathsEqual: 異なるパスは不一致"
    $pathAdded = Update-PathEntryList -CurrentPath "C:\Windows;C:\Tools" -Entry "C:\otokuman" -Action Add
    Assert-Equal "C:\Windows;C:\Tools;C:\otokuman" $pathAdded "Update-PathEntryList: 未登録パスを末尾に追加"
    $pathIdemp = Update-PathEntryList -CurrentPath $pathAdded -Entry "c:\otokuman\" -Action Add
    Assert-Equal $pathAdded $pathIdemp "Update-PathEntryList: 既登録パスを重複追加しない（冪等）"
    $pathRemoved = Update-PathEntryList -CurrentPath $pathAdded -Entry "C:\otokuman" -Action Remove
    Assert-Equal "C:\Windows;C:\Tools" $pathRemoved "Update-PathEntryList: 指定パスを確実に削除"

    # Resolve-RapidOcrTextModel (never pull heavy uninstalled VLM during --setup-rapidocr!)
    Assert-Equal "qwen2.5:3b" (Resolve-RapidOcrTextModel -ExistingModel "qwen2.5vl:7b" -ExistingInstalled $false -RamGB 16.0 -VramGB 0.0) "Resolve-RapidOcrTextModel: 未導入の重い VLM (qwen2.5vl:7b) は避けて軽量 qwen2.5:3b を選ぶこと"
    Assert-Equal "qwen2.5:1.5b" (Resolve-RapidOcrTextModel -ExistingModel "qwen2.5vl:7b" -ExistingInstalled $false -RamGB 8.0 -VramGB 0.0) "Resolve-RapidOcrTextModel: 省メモリ環境では軽量 qwen2.5:1.5b を選ぶこと"
    Assert-Equal "qwen2.5vl:7b" (Resolve-RapidOcrTextModel -ExistingModel "qwen2.5vl:7b" -ExistingInstalled $true -RamGB 16.0 -VramGB 0.0) "Resolve-RapidOcrTextModel: 既に導入済みモデルなら再利用してダウンロードを回避すること"
    Assert-Equal "gemma3:1b" (Resolve-RapidOcrTextModel -RequestedModel "gemma3:1b" -ExistingModel "qwen2.5vl:7b" -ExistingInstalled $true -RamGB 16.0) "Resolve-RapidOcrTextModel: 明示指定 -OcrModel を最優先すること"

    # Sync-UpdateStateAfterUpgrade
    $statePath = Join-Path $tmpData "update_state.json"
    Set-Content -Path $statePath -Encoding UTF8 -Value '{"status":"verifying","maintenance":true,"latest_version":"v0.0.14"}'
    Sync-UpdateStateAfterUpgrade -StateFilePath $statePath -InstalledTag "v0.0.15"
    $parsedState = Get-Content -Path $statePath -Raw -Encoding UTF8 | ConvertFrom-Json
    Assert-Equal "committed" $parsedState.status "Sync-UpdateStateAfterUpgrade: status が committed になること"
    Assert-Equal $false $parsedState.maintenance "Sync-UpdateStateAfterUpgrade: maintenance が false になること"
    Assert-Equal "v0.0.15" $parsedState.latest_version "Sync-UpdateStateAfterUpgrade: latest_version が v0.0.15 に同期されること"
    Assert-Equal "v0.0.15" $parsedState.target_version "Sync-UpdateStateAfterUpgrade: target_version が v0.0.15 に同期されること"

} finally {
    Remove-Item -Path $tmpRoot -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Host ""
Write-Host "============================================================"
Write-Host "otokuman-ctl.ps1 テスト結果: PASS=$($script:Passed) / FAIL=$($script:Failed)"
Write-Host "============================================================"
if ($script:Failed -gt 0) {
    Write-Host "失敗項目:" -ForegroundColor Red
    foreach ($f in $script:Failures) {
        Write-Host "  - $f" -ForegroundColor Red
    }
    exit 1
}
exit 0
