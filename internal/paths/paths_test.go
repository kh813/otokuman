package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveAndEnsureDirs(t *testing.T) {
	tmp := t.TempDir()
	install := filepath.Join(tmp, "install")
	data := filepath.Join(tmp, "data")

	t.Setenv(EnvInstallDir, install)
	t.Setenv(EnvDataDir, data)

	layout, err := Resolve()
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if layout.InstallDir != install {
		t.Fatalf("InstallDir = %q, want %q", layout.InstallDir, install)
	}
	if layout.DataDir != data {
		t.Fatalf("DataDir = %q, want %q", layout.DataDir, data)
	}

	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatalf("EnsureDataDirs failed: %v", err)
	}

	for _, d := range []string{
		layout.UploadsDir(),
		layout.ImagesDir(),
		layout.TmpDir(),
		layout.BackupsDir(),
		layout.LogsDir(),
		layout.UpdateDir(),
	} {
		st, err := os.Stat(d)
		if err != nil || !st.IsDir() {
			t.Fatalf("expected directory %q to exist: %v", d, err)
		}
	}

	// SafeJoinData blocks traversal
	if _, err := layout.SafeJoinData("../escape.txt"); err == nil {
		t.Fatal("expected error for directory traversal")
	}
	if _, err := layout.SafeJoinData("/etc/passwd"); err == nil {
		t.Fatal("expected error for absolute path")
	}
	okPath, err := layout.SafeJoinData("uploads/images/abc.jpg")
	if err != nil {
		t.Fatalf("SafeJoinData valid path failed: %v", err)
	}
	want := filepath.Join(data, "uploads", "images", "abc.jpg")
	if okPath != want {
		t.Fatalf("SafeJoinData = %q, want %q", okPath, want)
	}
}

func TestDefaultInstallDirUsesExecutableDir(t *testing.T) {
	t.Setenv(EnvInstallDir, "")
	t.Setenv(EnvDataDir, t.TempDir())

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable failed: %v", err)
	}
	wantDir, err := filepath.Abs(filepath.Dir(exe))
	if err != nil {
		t.Fatalf("filepath.Abs failed: %v", err)
	}

	layout, err := Resolve()
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if layout.InstallDir != wantDir {
		t.Fatalf("default InstallDir = %q, want executable dir %q", layout.InstallDir, wantDir)
	}
}
