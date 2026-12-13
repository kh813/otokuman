# otokuman Windows one-liner installer (pure 7-bit ASCII, no BOM, no top-level param/CmdletBinding)
# Works cleanly under Windows PowerShell 5.1 `irm ... | iex` and PowerShell 7.
#
# Usage:
#   irm https://raw.githubusercontent.com/kh813/otokuman/main/install.ps1 | iex
#
# Custom deploy directory:
#   $env:OTOKUMAN_DEPLOY_DIR = "C:\Shared\otokuman"; irm https://raw.githubusercontent.com/kh813/otokuman/main/install.ps1 | iex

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

function Invoke-InstallDownloadWithProgress {
    param(
        [string]$Url,
        [string]$OutFile,
        [string]$Label = "Downloading",
        [string]$UserAgent = "otokuman-installer"
    )
    $isTty = $false
    try { $isTty = (-not [Console]::IsOutputRedirected) } catch {}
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
            throw "Download failed ($Label, curl exit code: $code)"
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

function Install-Otokuman {
    [CmdletBinding(SupportsShouldProcess = $true)]
    param(
        [string]$InstallDir = "",
        [string]$DataDir = "",
        [string]$Version = "",
        [string]$Repo = "kh813/otokuman",
        [switch]$SkipOllama,
        [switch]$SetupRapidOcr,
        [switch]$NonInteractive
    )

    if ($env:OTOKUMAN_INSTALLER_DRYRUN -eq "1") {
        Write-Host "OTOKUMAN_INSTALLER_DRYRUN_OK"
        return
    }

    if ([string]::IsNullOrWhiteSpace($DataDir)) {
        $DataDir = if ($env:ProgramData) { Join-Path $env:ProgramData "otokuman" } else { "C:\ProgramData\otokuman" }
    }
    if ([string]::IsNullOrWhiteSpace($InstallDir) -and (-not [string]::IsNullOrWhiteSpace($env:OTOKUMAN_DEPLOY_DIR))) {
        $InstallDir = $env:OTOKUMAN_DEPLOY_DIR.Trim()
    }

    if (-not (Test-InstallIsAdmin)) {
        Write-Host "[ERROR] Please run this installer from an Administrator PowerShell window." -ForegroundColor Red
        return
    }

    $osVer = [System.Environment]::OSVersion.Version
    if ($osVer.Major -lt 10) {
        throw "Windows 10 / 11 or later is required (detected: $osVer)."
    }

    $legacyProgramFilesDir = if ($env:ProgramFiles) { Join-Path $env:ProgramFiles "otokuman" } else { "C:\Program Files\otokuman" }
    $existingSvcDir = Get-ExistingOtokumanServiceDir
    $isLegacyMigration = $false

    if ([string]::IsNullOrWhiteSpace($InstallDir)) {
        $suggestedDir = "C:\otokuman"
        if ($existingSvcDir -and (-not (Test-InstallPathsEqual -A $existingSvcDir -B $legacyProgramFilesDir))) {
            $suggestedDir = $existingSvcDir
            Write-Host "Detected existing deploy directory: $existingSvcDir" -ForegroundColor Cyan
        } elseif ($existingSvcDir -and (Test-InstallPathsEqual -A $existingSvcDir -B $legacyProgramFilesDir)) {
            Write-Host "Detected legacy installation at $legacyProgramFilesDir." -ForegroundColor Yellow
            Write-Host "Migrating to single deploy directory (default: C:\otokuman). Data in $DataDir is preserved." -ForegroundColor Yellow
        }

        if (-not $NonInteractive) {
            $inputDir = Read-Host "Deploy directory [Press Enter for default: $suggestedDir]"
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
            Write-Host "[ERROR] otokuman service is already registered in another folder: $existingSvcDir" -ForegroundColor Red
            Write-Host "To avoid duplicate copies, use '$existingSvcDir' or run --uninstall in the old folder first." -ForegroundColor Yellow
            return
        }
    }

    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    $apiUrl = if ($Version) {
        "https://api.github.com/repos/$Repo/releases/tags/$Version"
    } else {
        "https://api.github.com/repos/$Repo/releases/latest"
    }

    Write-Host "[1/5] Fetching otokuman release metadata ($Repo)..." -ForegroundColor Cyan
    $headers = @{ "User-Agent" = "otokuman-installer"; "Accept" = "application/vnd.github+json" }
    $rel = Invoke-RestMethod -Uri $apiUrl -Headers $headers -Method Get
    $tag = "$($rel.tag_name)".Trim()
    if (-not $tag) {
        throw "Failed to resolve release tag from GitHub Releases."
    }

    $assets = @($rel.assets)
    $zipAsset = $assets | Where-Object { $_.name -eq "otokuman-win-x64.zip" } | Select-Object -First 1
    $chkAsset = $assets | Where-Object { $_.name -eq "checksums.txt" } | Select-Object -First 1
    if (-not $zipAsset -or -not $chkAsset) {
        throw "Release $tag is missing otokuman-win-x64.zip or checksums.txt."
    }
    foreach ($u in @($zipAsset.browser_download_url, $chkAsset.browser_download_url)) {
        if ($u -notmatch '^https://(github\.com|[a-z0-9-]+\.githubusercontent\.com)/') {
            throw "Rejected untrusted download URL: $u"
        }
    }

    if ($WhatIfPreference) {
        Write-Host "WhatIf: would download and verify $tag in %TEMP%, then deploy to $InstallDir."
        return
    }

    $tmpDir = Join-Path $env:TEMP ("otokuman-install-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null

    try {
        $zipPath = Join-Path $tmpDir "otokuman-win-x64.zip"
        $chkPath = Join-Path $tmpDir "checksums.txt"

        Write-Host "[2/5] Downloading $tag to temporary directory..." -ForegroundColor Cyan
        Invoke-InstallDownloadWithProgress -Url $chkAsset.browser_download_url -OutFile $chkPath -Label "checksums.txt"
        Invoke-InstallDownloadWithProgress -Url $zipAsset.browser_download_url -OutFile $zipPath -Label "otokuman-win-x64.zip ($tag)"

        Write-Host "[3/5] Verifying SHA-256 checksum and running pre-deploy selftest..." -ForegroundColor Cyan
        $chkLine = @(Get-Content $chkPath) | Where-Object { $_ -match 'otokuman-win-x64\.zip\s*$' } | Select-Object -First 1
        if (-not $chkLine) { throw "checksums.txt does not contain an entry for otokuman-win-x64.zip." }
        $expectedHash = ($chkLine -split '\s+')[0].ToLowerInvariant()
        $actualHash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA-256 checksum mismatch (expected=$expectedHash actual=$actualHash)"
        }
        Write-Host "  -> SHA-256 verified OK ($tag)" -ForegroundColor Green

        $extractDir = Join-Path $tmpDir "extracted"
        Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force

        $newWeb = Join-Path $extractDir "otokuman.exe"
        $newUpd = Join-Path $extractDir "updater.exe"
        $newCtl = Join-Path $extractDir "otokuman-ctl.ps1"
        if (-not (Test-Path $newWeb) -or -not (Test-Path $newUpd) -or -not (Test-Path $newCtl)) {
            throw "Extracted ZIP is missing required files (otokuman.exe / updater.exe / otokuman-ctl.ps1)."
        }

        & $newWeb selftest
        if ($LASTEXITCODE -ne 0) {
            throw "selftest failed (exit code: $LASTEXITCODE). Existing environment was not modified."
        }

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

        Write-Host "[4/5] Deploying files to $InstallDir..." -ForegroundColor Cyan
        foreach ($fileName in @("otokuman.exe", "updater.exe", "otokuman-ctl.ps1", "config.yaml.example", "README.md")) {
            $src = Join-Path $extractDir $fileName
            if (Test-Path $src) {
                Copy-Item -Path $src -Destination (Join-Path $InstallDir $fileName) -Force
            }
        }

        $deployedCtl = Join-Path $InstallDir "otokuman-ctl.ps1"
        $ctlParams = @{
            InstallDir = $InstallDir
            DataDir    = $DataDir
        }
        if ($SkipOllama) { $ctlParams["SkipOllama"] = $true }

        Write-Host "[5/5] Running initial setup ($deployedCtl)..." -ForegroundColor Cyan
        & $deployedCtl @ctlParams
        if ($LASTEXITCODE -ne 0) {
            throw "otokuman-ctl.ps1 failed (exit code: $LASTEXITCODE)."
        }

        if ($SetupRapidOcr) {
            $rapidParams = @{
                SetupRapidOcr = $true
                InstallDir    = $InstallDir
                DataDir       = $DataDir
            }
            if ($SkipOllama) { $rapidParams["SkipOllama"] = $true }
            & $deployedCtl @rapidParams
            if ($LASTEXITCODE -ne 0) {
                throw "RapidOCR setup failed (exit code: $LASTEXITCODE)."
            }
        }

        if ($isLegacyMigration -and (Test-Path $legacyProgramFilesDir)) {
            Write-Host ""
            Write-Host "[MIGRATION] Legacy folder ($legacyProgramFilesDir) is no longer needed." -ForegroundColor Yellow
            if (-not $NonInteractive) {
                $rmAns = Read-Host "Delete legacy folder ($legacyProgramFilesDir) now? [Y/n]"
                if ([string]::IsNullOrWhiteSpace($rmAns) -or $rmAns -match '^[Yy]') {
                    Remove-Item -Path $legacyProgramFilesDir -Recurse -Force -ErrorAction SilentlyContinue
                    Write-Host "Deleted legacy folder ($legacyProgramFilesDir)." -ForegroundColor Green
                }
            } else {
                Write-Host "  Remove legacy folder manually: Remove-Item -Recurse -Force `"$legacyProgramFilesDir`"" -ForegroundColor Yellow
            }
        }

        Write-Host ""
        Write-Host "============================================================" -ForegroundColor Green
        Write-Host "otokuman ($tag) deployment completed!" -ForegroundColor Green
        Write-Host "  Deploy dir : $InstallDir" -ForegroundColor Green
        Write-Host "  Data dir   : $DataDir" -ForegroundColor Green
        Write-Host "  CLI        : Open a new PowerShell and run 'otokuman-ctl --status' from anywhere" -ForegroundColor Green
        Write-Host "============================================================" -ForegroundColor Green
    } finally {
        Remove-Item -Path $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}

# Execute automatically unless dot-sourced by unit tests
if ($MyInvocation.InvocationName -ne '.') {
    Install-Otokuman
}
