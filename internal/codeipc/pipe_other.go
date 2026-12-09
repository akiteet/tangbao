//go:build !windows

package codeipc

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// DefaultPipeName returns the per-user Unix domain socket path on non-Windows platforms.
func DefaultPipeName() (string, error) {
	return filepath.Join(os.TempDir(), fmt.Sprintf("tangbaod-%d.sock", os.Getuid())), nil
}

// Listen creates a 0600 Unix domain socket listener on non-Windows platforms.
func Listen(pipeName string) (net.Listener, error) {
	if strings.TrimSpace(pipeName) == "" {
		var err error
		pipeName, err = DefaultPipeName()
		if err != nil {
			return nil, err
		}
	}
	_ = os.Remove(pipeName)
	if err := os.MkdirAll(filepath.Dir(pipeName), 0o700); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", pipeName)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(pipeName, 0o600)
	return ln, nil
}

// Dial connects to the Unix domain socket on non-Windows platforms.
func Dial(ctx context.Context, pipeName string) (net.Conn, error) {
	if strings.TrimSpace(pipeName) == "" {
		var err error
		pipeName, err = DefaultPipeName()
		if err != nil {
			return nil, err
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", pipeName)
}
