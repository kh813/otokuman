<#
.SYNOPSIS
    otokuman Windows ワンライナーインストーラ（Downloads にゴミを残さず単一フォルダへ直接デプロイ）
.DESCRIPTION
    GitHub Releases から最新版 ZIP と checksums.txt を一時フォルダ (%TEMP%) に取得し、
    SHA-256 検証および selftest 通過後に、指定フォルダ（既定: C:\otokuman）の 1 箇所だけへ展開・セットアップします。
    一時フォルダは完了後に自動削除されます。
.EXAMPLE
    irm https://raw.githubusercontent.com/kh813/otokuman/main/install.ps1 | iex
.EXAMPLE
    & ([scriptblock]::Create((irm https://raw.githubusercontent.com/kh813/otokuman/main/install.ps1))) -InstallDir C:\otokuman
#>

[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [string]$InstallDir = "",
    [string]$DataDir = "$env:ProgramData\otokuman",
    [string]$Version = "",
    [string]$Repo = "kh813/otokuman",
    [switch]$SkipOllama,
    [switch]$SetupRapidOcr,
    [switch]$NonInteractive
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Test-InstallIsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Get-ExistingOtokumanServiceDir {
    $rawPath = ""
    try {
        $cim = Get-CimInstance -ClassName Win32_Service -Filter "Name='otokuman'" -ErrorAction Stop
        if ($cim -and $cim.PathName) { $rawPath = "$($cim.PathName)".Trim() }
    } catch {}
    if (-not $rawPath) {
        try {
            $regPath = "HKLM:\SYSTEM\CurrentControlSet\Services\otokuman"
            if (Test-Path $regPath) {
                $props = Get-ItemProperty -Path $regPath -ErrorAction Stop
                if ($props -and $props.ImagePath) { $rawPath = "$($props.ImagePath)".Trim() }
            }
        } catch {}
    }
    if (-not $rawPath) { return "" }
    $exe = ""
    if ($rawPath.StartsWith('"')) {
        $idx = $rawPath.IndexOf('"', 1)
        if ($idx -gt 1) { $exe = $rawPath.Substring(1, $idx - 1) }
    } elseif ($rawPath -match '^(.+?\.exe)(\s|$)') {
        $exe = $Matches[1]
    } else {
        $exe = ($rawPath -split '\s+')[0]
    }
    if (-not $exe) { return "" }
    try {
        return [System.IO.Path]::GetDirectoryName([System.IO.Path]::GetFullPath($exe)).TrimEnd('\')
    } catch {
        return (Split-Path -Parent $exe).TrimEnd('\')
    }
}

function Test-InstallPathsEqual {
    param([string]$A, [string]$B)
    if ([string]::IsNullOrWhiteSpace($A) -or [string]::IsNullOrWhiteSpace($B)) { return $false }
    try {
        $na = [System.IO.Path]::GetFullPath($A).TrimEnd('\', '/')
        $nb = [System.IO.Path]::GetFullPath($B).TrimEnd('\', '/')
        return $na.Equals($nb, [System.StringComparison]::OrdinalIgnoreCase)
    } catch {
        return $A.TrimEnd('\', '/').Equals($B.TrimEnd('\', '/'), [System.StringComparison]::OrdinalIgnoreCase)
    }
}

# Allow dot-sourcing for unit tests
if ($MyInvocation.InvocationName -eq '.') {
    return
}

if (-not (Test-InstallIsAdmin)) {
    Write-Host "【エラー】管理者権限の PowerShell で実行してください。" -ForegroundColor Red
    return
}

$osVer = [System.Environment]::OSVersion.Version
if ($osVer.Major -lt 10) {
    throw "Windows 10 / 11 以上が必要です (検出: $osVer)。"
}

$legacyProgramFilesDir = if ($env:ProgramFiles) { Join-Path $env:ProgramFiles "otokuman" } else { "C:\Program Files\otokuman" }
$existingSvcDir = Get-ExistingOtokumanServiceDir
$isLegacyMigration = $false

if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    $suggestedDir = "C:\otokuman"
    if ($existingSvcDir -and (-not (Test-InstallPathsEqual -A $existingSvcDir -B $legacyProgramFilesDir))) {
        $suggestedDir = $existingSvcDir
        Write-Host "既存のデプロイ先が検出されました: $existingSvcDir" -ForegroundColor Cyan
    } elseif ($existingSvcDir -and (Test-InstallPathsEqual -A $existingSvcDir -B $legacyProgramFilesDir)) {
        Write-Host "旧既定パス ($legacyProgramFilesDir) の導入が検出されました。" -ForegroundColor Yellow
        Write-Host "新しい単一デプロイ先 (既定: C:\otokuman) へ移行します（DB・画像・設定は $DataDir に保持されます）。" -ForegroundColor Yellow
    }

    if (-not $NonInteractive) {
        $inputDir = Read-Host "デプロイ先フォルダを入力してください [Enter で既定: $suggestedDir]"
        if ([string]::IsNullOrWhiteSpace($inputDir)) {
            $InstallDir = $suggestedDir
        } else {
            $InstallDir = $inputDir.Trim().Trim('"')
        }
    } else {
        $InstallDir = $suggestedDir
    }
}

$InstallDir = [System.IO.Path]::GetFullPath($InstallDir).TrimEnd('\')

if ($existingSvcDir -and (-not (Test-InstallPathsEqual -A $existingSvcDir -B $InstallDir))) {
    if (Test-InstallPathsEqual -A $existingSvcDir -B $legacyProgramFilesDir) {
        $isLegacyMigration = $true
    } else {
        Write-Host "【エラー】すでに別フォルダ ($existingSvcDir) で otokuman サービスが登録されています。" -ForegroundColor Red
        Write-Host "重複配置を防ぐため中止しました。既存先を更新する場合は -InstallDir `"$existingSvcDir`" を指定するか、先に旧環境で --uninstall を実行してください。" -ForegroundColor Yellow
        return
    }
}

[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
$apiUrl = if ($Version) {
    "https://api.github.com/repos/$Repo/releases/tags/$Version"
} else {
    "https://api.github.com/repos/$Repo/releases/latest"
}

Write-Host "==> otokuman リリース情報を取得しています ($Repo)..." -ForegroundColor Cyan
$headers = @{ "User-Agent" = "otokuman-installer"; "Accept" = "application/vnd.github+json" }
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

if ($WhatIfPreference) {
    Write-Host "WhatIf: $tag を一時フォルダへダウンロード・検証し、$InstallDir へ直接展開してセットアップを実行します。"
    return
}

$tmpDir = Join-Path $env:TEMP ("otokuman-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null

try {
    $zipPath = Join-Path $tmpDir "otokuman-win-x64.zip"
    $chkPath = Join-Path $tmpDir "checksums.txt"

    Write-Host "==> $tag を一時フォルダへダウンロードしています..." -ForegroundColor Cyan
    $prevProg = $ProgressPreference
    $ProgressPreference = 'SilentlyContinue'
    Invoke-WebRequest -Uri $chkAsset.browser_download_url -OutFile $chkPath -Headers $headers -UseBasicParsing
    Invoke-WebRequest -Uri $zipAsset.browser_download_url -OutFile $zipPath -Headers $headers -UseBasicParsing
    $ProgressPreference = $prevProg

    $chkLine = @(Get-Content $chkPath) | Where-Object { $_ -match 'otokuman-win-x64\.zip\s*$' } | Select-Object -First 1
    if (-not $chkLine) { throw "checksums.txt に otokuman-win-x64.zip のハッシュがありません。" }
    $expectedHash = ($chkLine -split '\s+')[0].ToLowerInvariant()
    $actualHash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actualHash -ne $expectedHash) {
        throw "SHA-256 チェックサムが一致しません (expected=$expectedHash actual=$actualHash)"
    }
    Write-Host "==> SHA-256 検証 OK ($tag)" -ForegroundColor Green

    $extractDir = Join-Path $tmpDir "extracted"
    Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force

    $newWeb = Join-Path $extractDir "otokuman.exe"
    $newUpd = Join-Path $extractDir "updater.exe"
    $newCtl = Join-Path $extractDir "otokuman-ctl.ps1"
    if (-not (Test-Path $newWeb) -or -not (Test-Path $newUpd) -or -not (Test-Path $newCtl)) {
        throw "展開した ZIP に必要なファイル (otokuman.exe / updater.exe / otokuman-ctl.ps1) が揃っていません。"
    }

    Write-Host "==> 新版の事前検証 (selftest) を実行しています..." -ForegroundColor Cyan
    & $newWeb selftest
    if ($LASTEXITCODE -ne 0) {
        throw "selftest に失敗しました (exit code: $LASTEXITCODE)。既存環境は変更されていません。"
    }

    # Stop existing services before updating files or migrating from legacy Program Files
    foreach ($svcName in @("otokuman-updater", "otokuman")) {
        $svcObj = Get-Service -Name $svcName -ErrorAction SilentlyContinue
        if ($svcObj) {
            if ($svcObj.Status -ne 'Stopped') {
                Stop-Service -Name $svcName -Force -ErrorAction SilentlyContinue
                try {
                    $svcObj.Refresh()
                    $svcObj.WaitForStatus([System.ServiceProcess.ServiceControllerStatus]::Stopped, [TimeSpan]::FromSeconds(15))
                } catch {}
            }
            if ($isLegacyMigration) {
                sc.exe delete $svcName | Out-Null
            }
        }
    }
    if ($isLegacyMigration) {
        Start-Sleep -Seconds 1
    }

    if (-not (Test-Path $InstallDir)) {
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    }

    Write-Host "==> $InstallDir へデプロイしています..." -ForegroundColor Cyan
    foreach ($fileName in @("otokuman.exe", "updater.exe", "otokuman-ctl.ps1", "config.yaml.example", "README.md")) {
        $src = Join-Path $extractDir $fileName
        if (Test-Path $src) {
            Copy-Item -Path $src -Destination (Join-Path $InstallDir $fileName) -Force
        }
    }

    $deployedCtl = Join-Path $InstallDir "otokuman-ctl.ps1"
    $ctlArgs = @("-InstallDir", $InstallDir, "-DataDir", $DataDir)
    if ($SkipOllama) { $ctlArgs += "-SkipOllama" }

    Write-Host "==> 初期セットアップを実行しています ($deployedCtl)..." -ForegroundColor Cyan
    & $deployedCtl @ctlArgs
    if ($LASTEXITCODE -ne 0) {
        throw "otokuman-ctl.ps1 の実行に失敗しました (exit code: $LASTEXITCODE)。"
    }

    if ($SetupRapidOcr) {
        $rapidArgs = @("--setup-rapidocr", "-InstallDir", $InstallDir, "-DataDir", $DataDir)
        if ($SkipOllama) { $rapidArgs += "-SkipOllama" }
        & $deployedCtl @rapidArgs
        if ($LASTEXITCODE -ne 0) {
            throw "RapidOCR セットアップに失敗しました (exit code: $LASTEXITCODE)。"
        }
    }

    if ($isLegacyMigration -and (Test-Path $legacyProgramFilesDir)) {
        Write-Host ""
        Write-Host "【移行案内】旧フォルダ ($legacyProgramFilesDir) は不要になりました。" -ForegroundColor Yellow
        if (-not $NonInteractive) {
            $rmAns = Read-Host "旧フォルダ ($legacyProgramFilesDir) を今すぐ削除しますか？ [Y/n]"
            if ([string]::IsNullOrWhiteSpace($rmAns) -or $rmAns -match '^[Yy]') {
                Remove-Item -Path $legacyProgramFilesDir -Recurse -Force -ErrorAction SilentlyContinue
                Write-Host "旧フォルダ ($legacyProgramFilesDir) を削除しました。" -ForegroundColor Green
            }
        } else {
            Write-Host "  不要な旧フォルダは手動で削除してください: Remove-Item -Recurse -Force `"$legacyProgramFilesDir`"" -ForegroundColor Yellow
        }
    }

    Write-Host ""
    Write-Host "============================================================" -ForegroundColor Green
    Write-Host "otokuman ($tag) のデプロイが完了しました！" -ForegroundColor Green
    Write-Host "  デプロイ先  : $InstallDir" -ForegroundColor Green
    Write-Host "  データ保存先: $DataDir" -ForegroundColor Green
    Write-Host "  管理コマンド: 新しい PowerShell からどこでも 'otokuman-ctl --status' 等を実行できます" -ForegroundColor Green
    Write-Host "============================================================" -ForegroundColor Green
} finally {
    Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
}
