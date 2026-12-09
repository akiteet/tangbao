//go:build windows

package codeipc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	pipeBufferSize = 64 * 1024
)

// DefaultPipeName returns the per-user Windows Named Pipe path:
// \\.\pipe\tangbaod-<CurrentUserSID>.
func DefaultPipeName() (string, error) {
	sid, err := currentUserSID()
	if err != nil {
		return "", err
	}
	return `\\.\pipe\tangbaod-` + sid, nil
}

func currentUserSID() (string, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return "", fmt.Errorf("codeipc: open current process token: %w", err)
	}
	defer token.Close()
	tu, err := token.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("codeipc: get token user: %w", err)
	}
	return tu.User.Sid.String(), nil
}

// CurrentUserSDDL builds a protected DACL granting full access strictly to
// SYSTEM (SY) and the current user SID, denying all other local/remote users.
func CurrentUserSDDL() (string, error) {
	sid, err := currentUserSID()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;%s)", sid), nil
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type pipeListener struct {
	name       string
	sddl       string
	closeEvent windows.Handle
	closeOnce  sync.Once
	closed     chan struct{}
}

// Listen creates a Windows Named Pipe listener restricted by SDDL ACL to
// SYSTEM and the current user SID.
func Listen(pipeName string) (net.Listener, error) {
	if strings.TrimSpace(pipeName) == "" {
		var err error
		pipeName, err = DefaultPipeName()
		if err != nil {
			return nil, err
		}
	}
	sddl, err := CurrentUserSDDL()
	if err != nil {
		return nil, err
	}
	// Validate SDDL upfront so errors surface immediately.
	if _, err := windows.SecurityDescriptorFromString(sddl); err != nil {
		return nil, fmt.Errorf("codeipc: build SDDL %q: %w", sddl, err)
	}
	closeEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("codeipc: create close event: %w", err)
	}
	return &pipeListener{
		name:       pipeName,
		sddl:       sddl,
		closeEvent: closeEvent,
		closed:     make(chan struct{}),
	}, nil
}

func (l *pipeListener) createInstance() (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString(l.sddl)
	if err != nil {
		return windows.InvalidHandle, err
	}
	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
		InheritHandle:      0,
	}
	namePtr, err := windows.UTF16PtrFromString(l.name)
	if err != nil {
		return windows.InvalidHandle, err
	}
	h, err := windows.CreateNamedPipe(
		namePtr,
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT,
		windows.PIPE_UNLIMITED_INSTANCES,
		pipeBufferSize,
		pipeBufferSize,
		0,
		&sa,
	)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("codeipc: CreateNamedPipe(%q): %w", l.name, err)
	}
	return h, nil
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	default:
	}

	h, err := l.createInstance()
	if err != nil {
		return nil, err
	}

	connectEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	defer windows.CloseHandle(connectEvent)

	var ov windows.Overlapped
	ov.HEvent = connectEvent

	err = windows.ConnectNamedPipe(h, &ov)
	if err != nil {
		switch {
		case errors.Is(err, windows.ERROR_PIPE_CONNECTED):
			// Client already connected between CreateNamedPipe and ConnectNamedPipe.
		case errors.Is(err, windows.ERROR_IO_PENDING):
			handles := []windows.Handle{connectEvent, l.closeEvent}
			waitRes, waitErr := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
			if waitErr != nil {
				_ = windows.CancelIoEx(h, &ov)
				_ = windows.CloseHandle(h)
				return nil, waitErr
			}
			if waitRes == windows.WAIT_OBJECT_0+1 {
				// Listener closed.
				_ = windows.CancelIoEx(h, &ov)
				_ = windows.CloseHandle(h)
				return nil, net.ErrClosed
			}
			var transferred uint32
			if ovErr := windows.GetOverlappedResult(h, &ov, &transferred, false); ovErr != nil {
				_ = windows.CloseHandle(h)
				return nil, ovErr
			}
		default:
			_ = windows.CloseHandle(h)
			return nil, err
		}
	}

	return newPipeConn(h, l.name)
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.closed)
		_ = windows.SetEvent(l.closeEvent)
		_ = windows.CloseHandle(l.closeEvent)
	})
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return pipeAddr(l.name)
}

// Dial connects to a Windows Named Pipe with context cancellation/timeout.
func Dial(ctx context.Context, pipeName string) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(pipeName) == "" {
		var err error
		pipeName, err = DefaultPipeName()
		if err != nil {
			return nil, err
		}
	}
	namePtr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}

	for {
		h, err := windows.CreateFile(
			namePtr,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED,
			0,
		)
		if err == nil {
			return newPipeConn(h, pipeName)
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return nil, fmt.Errorf("codeipc: dial %q: %w", pipeName, err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

type pipeConn struct {
	mu       sync.Mutex
	handle   windows.Handle
	closed   bool
	addr     pipeAddr
	readMu   sync.Mutex
	writeMu  sync.Mutex
	readDL   time.Time
	writeDL  time.Time
}

func newPipeConn(h windows.Handle, name string) (*pipeConn, error) {
	return &pipeConn{
		handle: h,
		addr:   pipeAddr(name),
	}, nil
}

func (c *pipeConn) Read(b []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	h := c.handle
	dl := c.readDL
	c.mu.Unlock()

	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)

	var ov windows.Overlapped
	ov.HEvent = ev

	var n uint32
	err = windows.ReadFile(h, b, &n, &ov)
	if err != nil {
		if errors.Is(err, windows.ERROR_IO_PENDING) {
			waitMs := uint32(windows.INFINITE)
			if !dl.IsZero() {
				rem := time.Until(dl)
				if rem <= 0 {
					_ = windows.CancelIoEx(h, &ov)
					return 0, context.DeadlineExceeded
				}
				waitMs = uint32(rem.Milliseconds())
				if waitMs == 0 {
					waitMs = 1
				}
			}
			res, wErr := windows.WaitForSingleObject(ev, waitMs)
			if wErr != nil {
				_ = windows.CancelIoEx(h, &ov)
				return 0, wErr
			}
			if res == uint32(windows.WAIT_TIMEOUT) {
				_ = windows.CancelIoEx(h, &ov)
				return 0, context.DeadlineExceeded
			}
			err = windows.GetOverlappedResult(h, &ov, &n, false)
		}
		if err != nil {
			if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, syscall.ERROR_HANDLE_EOF) {
				return int(n), io.EOF
			}
			return int(n), err
		}
	}
	return int(n), nil
}

func (c *pipeConn) Write(b []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	h := c.handle
	dl := c.writeDL
	c.mu.Unlock()

	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)

	var ov windows.Overlapped
	ov.HEvent = ev

	var n uint32
	err = windows.WriteFile(h, b, &n, &ov)
	if err != nil {
		if errors.Is(err, windows.ERROR_IO_PENDING) {
			waitMs := uint32(windows.INFINITE)
			if !dl.IsZero() {
				rem := time.Until(dl)
				if rem <= 0 {
					_ = windows.CancelIoEx(h, &ov)
					return 0, context.DeadlineExceeded
				}
				waitMs = uint32(rem.Milliseconds())
				if waitMs == 0 {
					waitMs = 1
				}
			}
			res, wErr := windows.WaitForSingleObject(ev, waitMs)
			if wErr != nil {
				_ = windows.CancelIoEx(h, &ov)
				return 0, wErr
			}
			if res == uint32(windows.WAIT_TIMEOUT) {
				_ = windows.CancelIoEx(h, &ov)
				return 0, context.DeadlineExceeded
			}
			err = windows.GetOverlappedResult(h, &ov, &n, false)
		}
		if err != nil {
			if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA) {
				return int(n), io.ErrClosedPipe
			}
			return int(n), err
		}
	}
	return int(n), nil
}

func (c *pipeConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	h := c.handle
	c.mu.Unlock()

	_ = windows.CancelIoEx(h, nil)
	return windows.CloseHandle(h)
}

func (c *pipeConn) LocalAddr() net.Addr  { return c.addr }
func (c *pipeConn) RemoteAddr() net.Addr { return c.addr }

func (c *pipeConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDL = t
	c.writeDL = t
	c.mu.Unlock()
	return nil
}

func (c *pipeConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDL = t
	c.mu.Unlock()
	return nil
}

func (c *pipeConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDL = t
	c.mu.Unlock()
	return nil
}
