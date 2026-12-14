package tray

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Menu command identifiers shared between UI and action routing.
const (
	CmdHeader         uint32 = 1000
	CmdOpenWebUI      uint32 = 1001
	CmdEditConfig     uint32 = 1002
	CmdReloadConfig   uint32 = 1003
	CmdRestartService uint32 = 1004
	CmdStartService   uint32 = 1005
	CmdStopService    uint32 = 1006
	CmdShowStatus     uint32 = 1007
	CmdRunCheck       uint32 = 1008
	CmdUpgrade        uint32 = 1009
	CmdSetupRapidOCR  uint32 = 1010
	CmdOpenDataDir    uint32 = 1011
	CmdOpenLogsDir    uint32 = 1012
	CmdRefreshStatus  uint32 = 1013
	CmdExitTray       uint32 = 1099
)

// CommandSpec describes a process launch request (executable, arguments, UAC elevation, window style).
type CommandSpec struct {
	Executable string
	Args       string
	WorkDir    string
	Elevate    bool
	Hidden     bool
}

// PSQuoteSingle safely quotes a value for PowerShell single-quoted literals.
func PSQuoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// WinQuoteArg wraps an argument in double quotes when needed for ShellExecuteW.
func WinQuoteArg(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

// BuildCtlCommand constructs a PowerShell command that executes otokuman-ctl.ps1 with the given flag.
// When pauseAfter is true (or on non-zero exit when pauseOnError is true), the console stays open
// until the user presses Enter so errors or status output can be inspected.
func BuildCtlCommand(ctlScriptPath, ctlFlag string, elevate, pauseAlways, pauseOnError bool) CommandSpec {
	qScript := PSQuoteSingle(ctlScriptPath)
	var body string
	if pauseAlways {
		body = fmt.Sprintf("& %s %s; Write-Host ''; Read-Host '確認後 Enter キーで閉じます'", qScript, ctlFlag)
	} else if pauseOnError {
		body = fmt.Sprintf("& %s %s; if ($LASTEXITCODE -ne 0) { Write-Host ''; Read-Host 'エラーを確認後 Enter キーで閉じます' }", qScript, ctlFlag)
	} else {
		body = fmt.Sprintf("& %s %s", qScript, ctlFlag)
	}
	args := fmt.Sprintf(`-NoProfile -ExecutionPolicy Bypass -Command "%s"`, escapeForPSDoubleQuoteArg(body))
	return CommandSpec{
		Executable: "powershell.exe",
		Args:       args,
		WorkDir:    winDirName(ctlScriptPath),
		Elevate:    elevate,
		Hidden:     false,
	}
}

// BuildCheckCommand constructs a PowerShell command that runs `otokuman.exe check` and waits for Enter.
func BuildCheckCommand(webappExePath string) CommandSpec {
	qExe := PSQuoteSingle(webappExePath)
	body := fmt.Sprintf("& %s check; Write-Host ''; Read-Host '確認後 Enter キーで閉じます'", qExe)
	args := fmt.Sprintf(`-NoProfile -ExecutionPolicy Bypass -Command "%s"`, escapeForPSDoubleQuoteArg(body))
	return CommandSpec{
		Executable: "powershell.exe",
		Args:       args,
		WorkDir:    winDirName(webappExePath),
		Elevate:    false,
		Hidden:     false,
	}
}

// ResolveEditorCommand returns a CommandSpec to open config.yaml with the user's associated
// editor if available, falling back cleanly to notepad.exe when .yaml has no association.
// Uses UAC elevation because C:\ProgramData\otokuman is administrator-writable.
func ResolveEditorCommand(associatedExe, configPath string) CommandSpec {
	exe := strings.TrimSpace(associatedExe)
	if exe == "" || strings.EqualFold(winBaseName(exe), "OpenWith.exe") {
		exe = "notepad.exe"
	}
	return CommandSpec{
		Executable: exe,
		Args:       WinQuoteArg(configPath),
		WorkDir:    winDirName(configPath),
		Elevate:    true,
		Hidden:     false,
	}
}

func winBaseName(p string) string {
	s := strings.TrimRight(strings.TrimSpace(p), `\/`)
	if i := strings.LastIndexAny(s, `\/`); i >= 0 {
		return s[i+1:]
	}
	return s
}

func winDirName(p string) string {
	s := strings.TrimRight(strings.TrimSpace(p), `\/`)
	if i := strings.LastIndexAny(s, `\/`); i >= 0 {
		if i == 0 {
			return s[:1]
		}
		return s[:i]
	}
	return filepath.Dir(p)
}

// BuildOpenURLCommand opens a URL in the user's default browser without elevation.
func BuildOpenURLCommand(url string) CommandSpec {
	return CommandSpec{
		Executable: url,
		Args:       "",
		Elevate:    false,
		Hidden:     false,
	}
}

// BuildOpenFolderCommand opens a directory in Windows Explorer.
func BuildOpenFolderCommand(dir string) CommandSpec {
	return CommandSpec{
		Executable: "explorer.exe",
		Args:       WinQuoteArg(dir),
		WorkDir:    dir,
		Elevate:    false,
		Hidden:     false,
	}
}

func escapeForPSDoubleQuoteArg(s string) string {
	return strings.ReplaceAll(s, `"`, `\"`)
}
