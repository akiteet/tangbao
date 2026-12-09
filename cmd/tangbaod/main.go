// Command tangbaod is the standalone background daemon owning code.db (SQLite
// WAL), Code runtimes, persistent approvals, Ghostty Mirror sessions, and the
// local Windows Named Pipe (SDDL ACL) / Unix socket IPC server.
//
// Per ADR A2 (Option A), tangbaod exclusively owns code.db and NEVER opens
// index.db; provider configuration snapshots are read one-way from a snapshot
// file written by the desktop settings UI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/codeipc"
	"tangbao/internal/storage"
)

// ProviderSnapshot is the one-way read-only provider configuration snapshot
// synced from the desktop app so tangbaod never touches index.db.
type ProviderSnapshot struct {
	UpdatedAt int64           `json:"updatedAt"`
	Providers json.RawMessage `json:"providers,omitempty"`
}

// DaemonConfig configures a tangbaod Daemon instance.
type DaemonConfig struct {
	DataDir              string
	PipeName             string
	ProviderSnapshotPath string
	HostID               string
}

// Daemon owns code.db, codehost.Service, and the local Named Pipe IPC server.
type Daemon struct {
	cfg              DaemonConfig
	db               *codedb.DB
	service          *codehost.Service
	server           *codeipc.Server
	listener         net.Listener
	providerSnapshot atomic.Value // stores ProviderSnapshot

	mu       sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

// NewDaemon initializes a Daemon without starting the listener yet.
func NewDaemon(cfg DaemonConfig) *Daemon {
	d := &Daemon{cfg: cfg, done: make(chan struct{})}
	d.providerSnapshot.Store(ProviderSnapshot{})
	return d
}

// Start opens code.db, recovers any interrupted runs from a prior crash,
// loads the one-way provider snapshot, and starts serving local IPC.
func (d *Daemon) Start(ctx context.Context) error {
	if strings.TrimSpace(d.cfg.DataDir) == "" {
		return errors.New("tangbaod: data-dir is required")
	}
	pipeName := strings.TrimSpace(d.cfg.PipeName)
	if pipeName == "" {
		var err error
		pipeName, err = codeipc.DefaultPipeName()
		if err != nil {
			return err
		}
		d.cfg.PipeName = pipeName
	}

	db, err := codedb.Open(ctx, d.cfg.DataDir)
	if err != nil {
		return err
	}
	d.db = db

	svc, err := codehost.NewService(codehost.Config{
		DB:        db,
		Approvals: &approval.Service{},
		DataDir:   d.cfg.DataDir,
		HostID:    d.cfg.HostID,
	})
	if err != nil {
		_ = db.Close()
		return err
	}
	d.service = svc

	// Mark any orphaned 'running' verification runs from an unclean shutdown as
	// 'interrupted' without replaying them.
	_, _ = svc.RecoverInterruptedRuns(ctx)

	// Load one-way provider snapshot if configured.
	_ = d.ReloadProviderSnapshot()

	ln, err := codeipc.Listen(pipeName)
	if err != nil {
		_ = db.Close()
		return err
	}
	d.listener = ln

	runCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()

	srv, err := codeipc.NewServer(codeipc.ServerConfig{
		Service:  svc,
		HostID:   d.cfg.HostID,
		PipeName: pipeName,
		OnShutdown: func() {
			_ = d.Stop()
		},
	})
	if err != nil {
		_ = ln.Close()
		_ = db.Close()
		return err
	}
	d.server = srv

	go func() {
		defer close(d.done)
		_ = srv.ServeListener(runCtx, ln)
	}()
	return nil
}

// ReloadProviderSnapshot reads the one-way provider snapshot JSON file without
// opening index.db.
func (d *Daemon) ReloadProviderSnapshot() error {
	path := strings.TrimSpace(d.cfg.ProviderSnapshotPath)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var snap ProviderSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return err
	}
	d.providerSnapshot.Store(snap)
	return nil
}

// ProviderSnapshot returns the last loaded one-way provider snapshot.
func (d *Daemon) ProviderSnapshot() ProviderSnapshot {
	if v := d.providerSnapshot.Load(); v != nil {
		return v.(ProviderSnapshot)
	}
	return ProviderSnapshot{}
}

// PipeName returns the active IPC pipe/socket name.
func (d *Daemon) PipeName() string {
	return d.cfg.PipeName
}

// Wait blocks until the daemon server loop has stopped.
func (d *Daemon) Wait() {
	<-d.done
}

// Stop gracefully closes the IPC listener, terminates hosted terminal mirrors,
// and releases the code.db SQLite handle (enabling safe MigrateDataDir).
func (d *Daemon) Stop() error {
	var closeErr error
	d.stopOnce.Do(func() {
		d.mu.Lock()
		cancel := d.cancel
		d.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if d.listener != nil {
			_ = d.listener.Close()
		}
		<-d.done
		if d.server != nil && d.server.Mirrors() != nil {
			_ = d.server.Mirrors().CloseAll()
		}
		if d.db != nil {
			closeErr = d.db.Close()
		}
	})
	return closeErr
}

func defaultDataDir() string {
	d, err := storage.ResolveDataDir()
	if err == nil && d != "" {
		return d
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(os.TempDir(), storage.DefaultDataDirName)
	}
	return filepath.Join(cfg, storage.DefaultDataDirName)
}

func main() {
	dataDir := flag.String("data-dir", defaultDataDir(), "directory containing code.db")
	pipeName := flag.String("pipe", "", "override local IPC pipe/socket path")
	providerSnap := flag.String("provider-snapshot", "", "optional one-way provider snapshot JSON file")
	hostID := flag.String("host-id", codehost.DefaultHostID, "host identifier for R2/R3 protocol")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d := NewDaemon(DaemonConfig{
		DataDir:              *dataDir,
		PipeName:             *pipeName,
		ProviderSnapshotPath: *providerSnap,
		HostID:               *hostID,
	})
	if err := d.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "tangbaod: failed to start: %v\n", err)
		os.Exit(1)
	}

	d.Wait()
	if err := d.Stop(); err != nil {
		fmt.Fprintf(os.Stderr, "tangbaod: shutdown error: %v\n", err)
		os.Exit(1)
	}
}
