<#
.SYNOPSIS
    Windows Native ローカル検証スクリプト (仕様書第 17.1・17.2 章)
#>
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if ($PSVersionTable.PSVersion.Major -ge 7) {
    $PSNativeCommandUseErrorActionPreference = $true
}

function Invoke-Checked {
    param([string]$Label, [scriptblock]$Cmd)
    Write-Host "==> $Label"
    & $Cmd
    if ($LASTEXITCODE -ne 0) {
        throw "$Label が失敗しました (exit code: $LASTEXITCODE)"
    }
}

Write-Host "==> 1. gofmt check"
$unformatted = gofmt -l .
if ($LASTEXITCODE -ne 0) { throw "gofmt 実行失敗" }
if ($unformatted) {
    Write-Error "gofmt 差分があります:`n$unformatted"
    exit 1
}

Invoke-Checked "2. go vet" { go vet ./... }

if (Get-Command staticcheck -ErrorAction SilentlyContinue) {
    Invoke-Checked "3. staticcheck" { staticcheck ./... }
} else {
    Write-Warning "staticcheck が見つかりません (skip)"
}

if (Get-Command govulncheck -ErrorAction SilentlyContinue) {
    Invoke-Checked "4. govulncheck" { govulncheck ./... }
} else {
    Write-Warning "govulncheck が見つかりません (skip)"
}

Invoke-Checked "5. Go unit / DB / API / mock / updater / E2E tests" { go test -count=1 -v ./... }

Write-Host "==> 6. Windows CGO_ENABLED=0 native build + version + selftest"
$env:CGO_ENABLED = "0"
New-Item -ItemType Directory -Path ".\bin" -Force | Out-Null
Invoke-Checked "build otokuman.exe" { go build -ldflags "-X otokuman/internal/version.Version=v0.5.0-verify -X otokuman/internal/version.Commit=local" -o ".\bin\otokuman.exe" ./cmd/otokuman }
Invoke-Checked "build updater.exe" { go build -ldflags "-X otokuman/internal/version.Version=v0.5.0-verify -X otokuman/internal/version.Commit=local" -o ".\bin\updater.exe" ./cmd/updater }

Invoke-Checked "otokuman.exe version" { & .\bin\otokuman.exe version }
Invoke-Checked "otokuman.exe selftest" { & .\bin\otokuman.exe selftest }
Invoke-Checked "updater.exe version" { & .\bin\updater.exe version }

Write-Host "==> 7. PowerShell 5.1 syntax parse & invalid-option rejection check on scripts/setup.ps1"
if (Get-Command powershell.exe -ErrorAction SilentlyContinue) {
    Invoke-Checked "PS 5.1 parse setup.ps1" {
        powershell.exe -NoProfile -Command '$errs = $null; [void][System.Management.Automation.Language.Parser]::ParseFile((Resolve-Path .\scripts\setup.ps1), [ref]$null, [ref]$errs); if ($errs -and $errs.Count -gt 0) { $errs | ForEach-Object { Write-Error $_.Message }; exit 1 }'
    }
    Write-Host "==> Checking setup.ps1 rejects invalid options, stray args, and conflicting flags"
    $badCases = @(
        @("-InvalidOption"),
        @("--invalid-opt"),
        @("strayarg"),
        @("-Start", "-Stop"),
        @("-Restart", "-Uninstall")
    )
    foreach ($badArgs in $badCases) {
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $false }
        $out = & powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\setup.ps1 @badArgs 2>&1
        $code = $LASTEXITCODE
        $ErrorActionPreference = $prevEAP
        if ($PSVersionTable.PSVersion.Major -ge 7) { $PSNativeCommandUseErrorActionPreference = $true }
        if ($code -eq 0) {
            throw "setup.ps1 が無効なオプション '$($badArgs -join ' ')' で終了コード 0 を返しました: $out"
        }
    }
    Invoke-Checked "setup.ps1 -Status (read-only status check)" {
        powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\setup.ps1 -Status
    }
}

if (Get-Command Invoke-ScriptAnalyzer -ErrorAction SilentlyContinue) {
    Write-Host "==> 8. PSScriptAnalyzer on scripts/setup.ps1"
    $findings = Invoke-ScriptAnalyzer -Path .\scripts\setup.ps1 -Severity Error
    if ($findings) {
        $findings | Format-Table
        throw "PSScriptAnalyzer でエラーが検出されました"
    }
}

Write-Host "==> ALL WINDOWS VERIFICATION CHECKS PASSED!"
exit 0
