//go:build windows

package updater

import (
	"context"
	"net"
	"os"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
)

// DefaultIPCAddr returns the fixed Windows Named Pipe address for the updater service.
func DefaultIPCAddr(_ string) string {
	if custom := strings.TrimSpace(os.Getenv("OTOKUMAN_UPDATER_PIPE")); custom != "" {
		return custom
	}
	return `\\.\pipe\otokuman-updater`
}

func listenIPC(addr string) (net.Listener, error) {
	// Restrict Named Pipe access to LocalSystem (SY), Built-in Administrators (BA),
	// and optionally a configured service SID via OTOKUMAN_WEBAPP_SID (spec 11.2).
	sddl := "D:P(A;;GA;;;SY)(A;;GA;;;BA)"
	if sid := strings.TrimSpace(os.Getenv("OTOKUMAN_WEBAPP_SID")); sid != "" {
		sddl += "(A;;GRGW;;;" + sid + ")"
	} else {
		// Allow LocalService / NetworkService when custom service account SID isn't injected
		sddl += "(A;;GRGW;;;LS)(A;;GRGW;;;NS)"
	}
	return winio.ListenPipe(addr, &winio.PipeConfig{
		SecurityDescriptor: sddl,
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
}

func dialIPC(ctx context.Context, addr string) (net.Conn, error) {
	timeout := 10 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	return winio.DialPipe(addr, &timeout)
}
