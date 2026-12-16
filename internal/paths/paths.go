package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	AppName       = "otokuman"
	EnvInstallDir = "OTOKUMAN_INSTALL_DIR"
	EnvDataDir    = "OTOKUMAN_DATA_DIR"
)

// Layout holds resolved absolute paths for executable installation and mutable data.
type Layout struct {
	InstallDir string
	DataDir    string
}

// Resolve determines INSTALL_DIR and DATA_DIR independent of the current working directory.
func Resolve() (Layout, error) {
	installDir := strings.TrimSpace(os.Getenv(EnvInstallDir))
	if installDir == "" {
		var err error
		installDir, err = defaultInstallDir()
		if err != nil {
			return Layout{}, err
		}
	}
	installAbs, err := filepath.Abs(installDir)
	if err != nil {
		return Layout{}, fmt.Errorf("INSTALL_DIR の解決に失敗しました: %w", err)
	}

	dataDir := strings.TrimSpace(os.Getenv(EnvDataDir))
	if dataDir == "" {
		var err error
		dataDir, err = defaultDataDir()
		if err != nil {
			return Layout{}, err
		}
	}
	dataAbs, err := filepath.Abs(dataDir)
	if err != nil {
		return Layout{}, fmt.Errorf("DATA_DIR の解決に失敗しました: %w", err)
	}

	return Layout{
		InstallDir: installAbs,
		DataDir:    dataAbs,
	}, nil
}

func defaultInstallDir() (string, error) {
	// Unified across Windows, macOS, and Linux: default INSTALL_DIR is the directory
	// containing the running executable (single deploy directory, no copying elsewhere).
	if exe, err := os.Executable(); err == nil && exe != "" {
		return filepath.Dir(exe), nil
	}
	if runtime.GOOS == "windows" {
		if pf := strings.TrimSpace(os.Getenv("ProgramFiles")); pf != "" {
			return filepath.Join(pf, AppName), nil
		}
		return `C:\Program Files\` + AppName, nil
	}
	return "/opt/" + AppName, nil
}

func defaultDataDir() (string, error) {
	if runtime.GOOS == "windows" {
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, AppName), nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, AppName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", AppName), nil
	}
	return filepath.Join(home, ".local", "share", AppName), nil
}

func (l Layout) ConfigFile() string { return filepath.Join(l.DataDir, "config.yaml") }
func (l Layout) DBFile() string     { return filepath.Join(l.DataDir, "app_data.db") }
func (l Layout) UploadsDir() string { return filepath.Join(l.DataDir, "uploads") }
func (l Layout) ImagesDir() string  { return filepath.Join(l.DataDir, "uploads", "images") }
func (l Layout) TmpDir() string     { return filepath.Join(l.DataDir, "uploads", "tmp") }
func (l Layout) BackupsDir() string { return filepath.Join(l.DataDir, "backups") }
func (l Layout) LogsDir() string    { return filepath.Join(l.DataDir, "logs") }
func (l Layout) CertsDir() string   { return filepath.Join(l.DataDir, "certs") }
func (l Layout) SelfSignedCertFile() string {
	return filepath.Join(l.CertsDir(), "selfsigned.crt")
}
func (l Layout) SelfSignedKeyFile() string {
	return filepath.Join(l.CertsDir(), "selfsigned.key")
}
func (l Layout) UpdateDir() string       { return filepath.Join(l.DataDir, "update") }
func (l Layout) UpdateStateFile() string { return filepath.Join(l.DataDir, "update_state.json") }
func (l Layout) WebappBinary() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(l.InstallDir, "otokuman.exe")
	}
	return filepath.Join(l.InstallDir, "otokuman")
}
func (l Layout) UpdaterBinary() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(l.InstallDir, "updater.exe")
	}
	return filepath.Join(l.InstallDir, "updater")
}
func (l Layout) TrayBinary() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(l.InstallDir, "otokuman-tray.exe")
	}
	return ""
}

// EnsureDataDirs creates all required subdirectories under DATA_DIR without modifying existing files.
func (l Layout) EnsureDataDirs() error {
	dirs := []string{
		l.DataDir,
		l.UploadsDir(),
		l.ImagesDir(),
		l.TmpDir(),
		l.BackupsDir(),
		l.LogsDir(),
		l.CertsDir(),
		l.UpdateDir(),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("ディレクトリの作成に失敗しました (%s): %w", d, err)
		}
	}
	return nil
}

// SafeJoinData validates that rel is safely inside DATA_DIR and returns the resolved path.
func (l Layout) SafeJoinData(rel string) (string, error) {
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("不正な相対パスです: %q", rel)
	}
	cleaned := filepath.Clean(rel)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") || filepath.VolumeName(cleaned) != "" {
		return "", fmt.Errorf("不正な相対パスです: %q", rel)
	}
	full := filepath.Join(l.DataDir, cleaned)
	relCheck, err := filepath.Rel(l.DataDir, full)
	if err != nil || strings.HasPrefix(relCheck, "..") {
		return "", fmt.Errorf("DATA_DIR の外部パスは指定できません: %q", rel)
	}
	return full, nil
}
