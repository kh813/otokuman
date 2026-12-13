//go:build !windows

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"time"
)

func DefaultIPCAddr(dataDir string) string {
	p := filepath.Join(dataDir, "update", "updater.sock")
	// macOS sockaddr_un.sun_path is limited to 104 bytes; fall back to a deterministic short /tmp path.
	if len(p) > 95 {
		sum := sha256.Sum256([]byte(dataDir))
		return filepath.Join("/tmp", "otokuman-"+hex.EncodeToString(sum[:8])+".sock")
	}
	return p
}

func listenIPC(addr string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(addr), 0o700); err != nil {
		return nil, err
	}
	_ = os.Remove(addr)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(addr, 0o600)
	return ln, nil
}

func dialIPC(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	d.Timeout = 10 * time.Second
	return d.DialContext(ctx, "unix", addr)
}
