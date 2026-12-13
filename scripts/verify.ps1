<#
.SYNOPSIS
    Windows Native ローカル検証スクリプト (仕様書第 17.1・17.2 章)
#>
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

Write-Host "==> 1. gofmt check"
$unformatted = gofmt -l .
if ($unformatted) {
    Write-Error "gofmt 差分があります:`n$unformatted"
    exit 1
}

Write-Host "==> 2. go vet"
go vet ./...

if (Get-Command staticcheck -ErrorAction SilentlyContinue) {
    Write-Host "==> 3. staticcheck"
    staticcheck ./...
} else {
    Write-Warning "staticcheck が見つかりません (skip)"
}

if (Get-Command govulncheck -ErrorAction SilentlyContinue) {
    Write-Host "==> 4. govulncheck"
    govulncheck ./...
} else {
    Write-Warning "govulncheck が見つかりません (skip)"
}

Write-Host "==> 5. Go unit / DB / API / mock / updater / E2E tests"
go test -v ./...

Write-Host "==> 6. Windows CGO_ENABLED=0 native build + version + selftest"
$env:CGO_ENABLED = "0"
New-Item -ItemType Directory -Path ".\bin" -Force | Out-Null
go build -ldflags "-X otokuman/internal/version.Version=v0.5.0-verify -X otokuman/internal/version.Commit=local" -o ".\bin\otokuman.exe" ./cmd/otokuman
go build -ldflags "-X otokuman/internal/version.Version=v0.5.0-verify -X otokuman/internal/version.Commit=local" -o ".\bin\updater.exe" ./cmd/updater

& .\bin\otokuman.exe version
& .\bin\otokuman.exe selftest
& .\bin\updater.exe version

Write-Host "==> 7. PowerShell 5.1 syntax parse check on scripts/setup.ps1"
if (Get-Command powershell.exe -ErrorAction SilentlyContinue) {
    powershell.exe -NoProfile -Command '$errs = $null; [void][System.Management.Automation.Language.Parser]::ParseFile((Resolve-Path .\scripts\setup.ps1), [ref]$null, [ref]$errs); if ($errs -and $errs.Count -gt 0) { $errs | ForEach-Object { Write-Error $_.Message }; exit 1 }'
    if ($LASTEXITCODE -ne 0) { exit 1 }
}

if (Get-Command Invoke-ScriptAnalyzer -ErrorAction SilentlyContinue) {
    Write-Host "==> 8. PSScriptAnalyzer on scripts/setup.ps1"
    Invoke-ScriptAnalyzer -Path .\scripts\setup.ps1 -Severity Error
}

Write-Host "==> ALL WINDOWS VERIFICATION CHECKS PASSED!"
