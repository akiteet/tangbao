package codeipc

import (
	"context"
	"time"
)

const defaultConnectProbeTimeout = 150 * time.Millisecond

// TryConnect probes pipeName with a short timeout and verifies daemon liveness
// via Health. Returns a connected *Client if a live tangbaod is listening, or
// an error so desktop/CLI callers can fall back cleanly to an in-process
// codehost.Service.
func TryConnect(ctx context.Context, pipeName string) (*Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultConnectProbeTimeout)
	defer cancel()

	client := NewClient(pipeName)
	health, err := client.Health(probeCtx)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	if !health.Ready {
		_ = client.Close()
		return nil, context.DeadlineExceeded
	}
	return client, nil
}

// TryConnectDefault probes the current user's default tangbaod Named Pipe
// (\\.\pipe\tangbaod-<CurrentUserSID> on Windows, or per-user socket on Unix).
func TryConnectDefault(ctx context.Context) (*Client, error) {
	pipeName, err := DefaultPipeName()
	if err != nil {
		return nil, err
	}
	return TryConnect(ctx, pipeName)
}
