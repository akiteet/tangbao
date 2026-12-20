package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const defaultDownloadMaxBytes int64 = 20 << 20

// DownloadBytes fetches raw bytes from a public http/https URL through rt with a size cap.
func DownloadBytes(ctx context.Context, rt http.RoundTripper, rawURL string, maxBytes int64) ([]byte, string, error) {
	return downloadBytes(ctx, rt, rawURL, maxBytes, false)
}

func downloadBytes(ctx context.Context, rt http.RoundTripper, rawURL string, maxBytes int64, allowLoopback bool) ([]byte, string, error) {
	if rt == nil {
		return nil, "", errors.New("http transport required")
	}
	u, err := ValidatePublicWebURL(rawURL, allowLoopback)
	if err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 {
		maxBytes = defaultDownloadMaxBytes
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("build download request: %w", err)
	}
	req.Header.Set("User-Agent", webUserAgent)

	client, err := newPublicHTTPClient(rt, 30*time.Second, allowLoopback)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", fmt.Errorf("download request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("download HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read download body: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("download exceeds %d bytes limit", maxBytes)
	}
	return data, resp.Header.Get("Content-Type"), nil
}
