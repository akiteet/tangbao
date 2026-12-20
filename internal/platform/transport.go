package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"
	"tangbao/internal/provider/transport"
)

// ProviderTransport supplies the host proxy-aware HTTP transport.
func ProviderTransport() http.RoundTripper { return netproxy.Transport() }

// FetchWebPage fetches and extracts readable text from rawURL via the host proxy transport.
func FetchWebPage(ctx context.Context, rawURL string, maxChars int) (transport.WebPageResult, error) {
	return transport.FetchWebPage(ctx, ProviderTransport(), rawURL, maxChars)
}

// SearchWeb searches the web via the host proxy transport.
func SearchWeb(ctx context.Context, query string, limit int) ([]transport.WebSearchResult, error) {
	return transport.SearchWeb(ctx, ProviderTransport(), query, limit)
}

// DownloadBytes downloads raw bytes from an http/https URL via the host proxy transport.
func DownloadBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	return transport.DownloadBytes(ctx, ProviderTransport(), rawURL, maxBytes)
}

const (
	updateResponseHeaderTimeout = 30 * time.Second
	updateStreamTimeout         = 10 * time.Minute
)

// IsAllowedUpdateURL reports whether u uses HTTPS or a loopback HTTP origin.
func IsAllowedUpdateURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "" {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// OpenUpdateStream opens an update manifest or asset stream via the host proxy transport.
// Only HTTPS and loopback HTTP URLs (including redirect targets) are permitted.
func OpenUpdateStream(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	return openUpdateStream(ctx, ProviderTransport(), rawURL, updateResponseHeaderTimeout, updateStreamTimeout)
}

func openUpdateStream(ctx context.Context, rt http.RoundTripper, rawURL string, headerTimeout, clientTimeout time.Duration) (io.ReadCloser, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, err
	}
	if !IsAllowedUpdateURL(u) {
		return nil, fmt.Errorf("refusing to download %s: updates need HTTPS", rawURL)
	}
	if rt == nil {
		return nil, errors.New("update transport required")
	}
	if tr, ok := rt.(*http.Transport); ok && tr != nil && headerTimeout > 0 {
		cloned := tr.Clone()
		cloned.ResponseHeaderTimeout = headerTimeout
		rt = cloned
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mygo-updater")
	client := &http.Client{
		Transport: rt,
		Timeout:   clientTimeout,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !IsAllowedUpdateURL(r.URL) {
				return fmt.Errorf("refusing redirect to %s: updates need HTTPS", r.URL.String())
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	return resp.Body, nil
}

// ProxyEnv returns proxy environment overrides resolved from the host system
// proxy settings when HTTP_PROXY/HTTPS_PROXY are not already set.
func ProxyEnv() []string {
	var env []string
	if os.Getenv("HTTPS_PROXY") == "" && os.Getenv("https_proxy") == "" {
		if u, err := netproxy.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "oauth2.googleapis.com", Path: "/"}}); err == nil && u != nil {
			env = append(env, "HTTPS_PROXY="+u.String(), "https_proxy="+u.String())
		}
	}
	if os.Getenv("HTTP_PROXY") == "" && os.Getenv("http_proxy") == "" {
		if u, err := netproxy.Proxy(&http.Request{URL: &url.URL{Scheme: "http", Host: "oauth2.googleapis.com", Path: "/"}}); err == nil && u != nil {
			env = append(env, "HTTP_PROXY="+u.String(), "http_proxy="+u.String())
		}
	}
	return env
}
