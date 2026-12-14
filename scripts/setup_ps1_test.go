package scripts_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSetupPS1SafetyInvariants(t *testing.T) {
	raw, err := os.ReadFile("../otokuman-ctl.ps1")
	if err != nil {
		t.Fatalf("failed to read otokuman-ctl.ps1: %v", err)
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
		"[switch]$Upgrade",
		"[switch]$ForceUpgrade",
		"[switch]$ForceReRegister",
		"[switch]$SetupOcr",
		"[switch]$SetupRapidOcr",
		"Install-PortablePython",
		"Invoke-RapidOcrSetup",
		"Set-ConfigOcrProvider",
		"[switch]$Restart",
		"[switch]$Start",
		"[switch]$Stop",
		"[switch]$Status",
		"[switch]$ReloadConfig",
		"[switch]$NoTray",
		"Register-TrayAutoStart",
		"Unregister-TrayAutoStart",
		"Start-OtokumanTray",
		"otokuman-tray.exe",
		"Stop-OtokumanRuntime",
		"Restart-OtokumanServices",
		"Show-OtokumanStatus",
		"Get-InstalledOtokumanVersion",
		"Show-VersionSummary",
		"Resolve-SetupArguments",
		"Test-ServiceImagePathMatches",
		"Get-ServiceBinaryPath",
		"Get-ExeDirFromServicePath",
		"Update-PathEntryList",
		"Ensure-CliShimAndPath",
		"Remove-CliShimAndPath",
		"Assert-NoConflictingServiceInstallDir",
		"Get-PortListeners",
		"Sync-UpdateStateAfterUpgrade",
		"Ensure-DataDirectoriesAndACLs",
		"Get-RecommendedOcrModel",
		"qwen2.5vl:7b",
		"qwen2.5vl:3b",
		"Get-FileHash",
		"if ($result.KeepData -and $result.PurgeData)",
		"Test-IsAdmin",
		"Test-SafePathForPurge",
		"OLLAMA_HOST",
		"OLLAMA_VULKAN",
		"OLLAMA_KEEP_ALIVE",
		"OLLAMA_NUM_PARALLEL",
		"OLLAMA_MODELS",
		"icacls $DataDir",
		"icacls $InstallDir",
		"Users:(OI)(CI)RX",
		"otokuman.exe",
		"updater.exe",
		"既定により保持されました",
		"DELETE",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(content, tok) {
			t.Errorf("otokuman-ctl.ps1 missing required invariant token: %q", tok)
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
			t.Errorf("otokuman-ctl.ps1 must NOT uninstall shared dependency (%q)", bad)
		}
	}

	// Ensure on-disk PowerShell scripts carry single UTF-8 BOM so Windows PowerShell 5.1 never garbles Japanese strings
	for _, psFile := range []string{"../otokuman-ctl.ps1", "setup.Tests.ps1", "verify.ps1"} {
		b, err := os.ReadFile(psFile)
		if err != nil {
			t.Fatalf("failed to read %s: %v", psFile, err)
		}
		if len(b) < 3 || b[0] != 0xEF || b[1] != 0xBB || b[2] != 0xBF {
			t.Errorf("%s must start with UTF-8 BOM for Windows PowerShell 5.1 compatibility", psFile)
		}
		if len(b) >= 6 && b[3] == 0xEF && b[4] == 0xBB && b[5] == 0xBF {
			t.Errorf("%s has duplicate UTF-8 BOM bytes", psFile)
		}
		if strings.Contains(string(b), ")?.") {
			t.Errorf("%s contains PowerShell 7-only null-conditional syntax", psFile)
		}
	}

	// install.ps1 is invoked via `irm ... | iex` AND may also be parsed from disk by PS 5.1:
	// MUST NOT have UTF-8 BOM and MUST be pure 7-bit ASCII so both `irm | iex` and PS 5.1 `-File` work on every locale!
	instBytes, err := os.ReadFile("../install.ps1")
	if err != nil {
		t.Fatalf("failed to read ../install.ps1: %v", err)
	}
	if len(instBytes) >= 3 && instBytes[0] == 0xEF && instBytes[1] == 0xBB && instBytes[2] == 0xBF {
		t.Errorf("../install.ps1 must NOT have UTF-8 BOM (breaks `irm ... | iex` in Windows PowerShell 5.1)")
	}
	for idx, b := range instBytes {
		if b > 0x7F {
			t.Errorf("../install.ps1 must be pure 7-bit ASCII for PS 5.1 irm|iex & -File compatibility (found byte 0x%02X at offset %d)", b, idx)
			break
		}
	}
	if strings.Contains(string(instBytes), ")?.") {
		t.Errorf("../install.ps1 contains PowerShell 7-only null-conditional syntax")
	}
	instStr := string(instBytes)
	if !strings.Contains(instStr, `C:\Program Files\otokuman`) {
		t.Errorf("../install.ps1 missing expected default install path C:\\Program Files\\otokuman")
	}
}

// TestRepoEncodingAndLineEndingRules automatically enforces the AGENTS.md encoding,
// BOM, line-ending, and cross-platform script hygiene rules across the entire repository.
func TestRepoEncodingAndLineEndingRules(t *testing.T) {
	repoRoot := ".."

	// 1. Verify .gitattributes locks EOL policy for Windows & Unix scripts
	gitAttr, err := os.ReadFile(filepath.Join(repoRoot, ".gitattributes"))
	if err != nil {
		t.Fatalf("failed to read .gitattributes: %v", err)
	}
	for _, want := range []string{"*.ps1 text eol=crlf", "*.sh text eol=lf", "*.cmd text eol=crlf"} {
		if !strings.Contains(string(gitAttr), want) {
			t.Errorf(".gitattributes missing required EOL rule: %q", want)
		}
	}

	// 2. Walk every file in the repository and validate encoding / BOM / line endings
	skipDirs := map[string]bool{
		".git": true,
		"bin":  true,
		"dist": true,
	}
	lfTextExts := map[string]bool{
		".go": true, ".mod": true, ".sum": true, ".sql": true,
		".yml": true, ".yaml": true, ".json": true, ".md": true,
		".js": true, ".html": true, ".css": true, ".svg": true,
	}
	utf8BOM := []byte{0xEF, 0xBB, 0xBF}
	exitStmtRe := regexp.MustCompile(`(?m)^\s*exit(\s+\d+)?\s*$`)

	err = filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != repoRoot && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			rel = path
		}
		relSlash := filepath.ToSlash(rel)
		ext := strings.ToLower(filepath.Ext(d.Name()))
		base := d.Name()

		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("failed to read %s: %v", relSlash, err)
			return nil
		}

		switch {
		case ext == ".ps1":
			if !utf8.Valid(raw) {
				t.Errorf("%s is not valid UTF-8", relSlash)
			}
			if strings.Contains(string(raw), ")?.") {
				t.Errorf("%s contains PowerShell 7-only null-conditional syntax (')?.')", relSlash)
			}
			if relSlash == "install.ps1" {
				if bytes.HasPrefix(raw, utf8BOM) {
					t.Errorf("%s must NOT have UTF-8 BOM (breaks irm | iex in PS 5.1)", relSlash)
				}
				for idx, b := range raw {
					if b > 0x7F {
						t.Errorf("%s must be pure 7-bit ASCII (found 0x%02X at offset %d)", relSlash, b, idx)
						break
					}
				}
				if exitStmtRe.Match(raw) {
					t.Errorf("%s must NOT use `exit` (closes user's PowerShell window under irm | iex); use `return` or `throw`", relSlash)
				}
				if regexp.MustCompile(`(?m)^\[CmdletBinding`).Match(raw) || regexp.MustCompile(`(?m)^param\s*\(`).Match(raw) {
					t.Errorf("%s must NOT have top-level [CmdletBinding()] or param(...) (Windows PowerShell 5.1 Invoke-Expression rejects them; wrap inside a function)", relSlash)
				}
				if strings.Contains(string(raw), "@ctlArgs") || strings.Contains(string(raw), "@rapidArgs") {
					t.Errorf("%s must use hashtable splatting (@ctlParams / @rapidParams), not array splatting, when invoking otokuman-ctl.ps1", relSlash)
				}
			} else {
				if !bytes.HasPrefix(raw, utf8BOM) {
					t.Errorf("%s must start with UTF-8 BOM for Windows PowerShell 5.1", relSlash)
				}
				if len(raw) >= 6 && bytes.HasPrefix(raw[3:], utf8BOM) {
					t.Errorf("%s has duplicate UTF-8 BOM", relSlash)
				}
			}

		case ext == ".sh":
			if !utf8.Valid(raw) {
				t.Errorf("%s is not valid UTF-8", relSlash)
			}
			if bytes.HasPrefix(raw, utf8BOM) {
				t.Errorf("%s must NOT have UTF-8 BOM", relSlash)
			}
			if bytes.ContainsRune(raw, '\r') {
				t.Errorf("%s must use LF line endings only (found CR)", relSlash)
			}
			if !bytes.HasPrefix(raw, []byte("#!/")) {
				t.Errorf("%s must start with a shebang ('#!/...')", relSlash)
			}
			if runtime.GOOS != "windows" {
				if info, statErr := d.Info(); statErr == nil && info.Mode()&0o111 == 0 {
					t.Errorf("%s must have executable permission (chmod +x)", relSlash)
				}
			}

		case ext == ".cmd" || ext == ".bat":
			if bytes.HasPrefix(raw, utf8BOM) {
				t.Errorf("%s must NOT have UTF-8 BOM (breaks cmd.exe)", relSlash)
			}
			for idx, b := range raw {
				if b > 0x7F {
					t.Errorf("%s must be pure ASCII (found 0x%02X at offset %d)", relSlash, b, idx)
					break
				}
			}

		case lfTextExts[ext] || base == "Makefile":
			if !utf8.Valid(raw) {
				t.Errorf("%s is not valid UTF-8", relSlash)
			}
			if bytes.HasPrefix(raw, utf8BOM) {
				t.Errorf("%s must NOT have UTF-8 BOM", relSlash)
			}
			if bytes.ContainsRune(raw, '\r') {
				t.Errorf("%s must use LF line endings only (found CR)", relSlash)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir failed: %v", err)
	}
}
