package scripts_test

import (
	"os"
	"strings"
	"testing"
)

func TestSetupPS1SafetyInvariants(t *testing.T) {
	raw, err := os.ReadFile("setup.ps1")
	if err != nil {
		t.Fatalf("failed to read scripts/setup.ps1: %v", err)
	}
	content := string(raw)

	requiredTokens := []string{
		"SupportsShouldProcess = $true", // -WhatIf support
		"[switch]$Uninstall",
		"[switch]$KeepData",
		"[switch]$PurgeData",
		"PositionalBinding = $false",
		"ValueFromRemainingArguments = $true",
		"Fail-InvalidOption",
		"[switch]$ForceUpgrade",
		"[switch]$SetupOcr",
		"[switch]$Restart",
		"[switch]$Start",
		"[switch]$Stop",
		"[switch]$Status",
		"Stop-OtokumanRuntime",
		"Restart-OtokumanServices",
		"Show-OtokumanStatus",
		"Get-InstalledOtokumanVersion",
		"Show-VersionSummary",
		"Get-RecommendedOcrModel",
		"qwen2.5vl:7b",
		"qwen2.5vl:3b",
		"Get-FileHash",
		"if ($KeepData -and $PurgeData)",
		"Test-IsAdmin",
		"Test-SafePathForPurge",
		"OLLAMA_HOST",
		"OLLAMA_VULKAN",
		"OLLAMA_KEEP_ALIVE",
		"OLLAMA_NUM_PARALLEL",
		"OLLAMA_MODELS",
		"icacls $DataDir",
		"icacls $InstallDir",
		"otokuman.exe",
		"updater.exe",
		"既定により保持されました",
		"DELETE",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(content, tok) {
			t.Errorf("scripts/setup.ps1 missing required invariant token: %q", tok)
		}
	}

	// Ensure shared dependencies Ollama & cloudflared are NEVER uninstalled
	forbiddenPatterns := []string{
		"winget uninstall",
		"cloudflared service uninstall",
		"Remove-Item.*ollama",
		")?.", // PowerShell 7-only null-conditional breaks Windows PowerShell 5.1
	}
	for _, bad := range forbiddenPatterns {
		if strings.Contains(strings.ToLower(content), strings.ToLower(bad)) {
			t.Errorf("scripts/setup.ps1 must NOT uninstall shared dependency (%q)", bad)
		}
	}
}
