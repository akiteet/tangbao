package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const maxPublicRedirects = 5

var (
	cgnatPrefix   = netip.MustParsePrefix("100.64.0.0/10")
	thisNetPrefix = netip.MustParsePrefix("0.0.0.0/8")
)

type proxyAddrCtxKey struct{}

type lookupIPFunc func(ctx context.Context, host string) ([]net.IPAddr, error)
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// SafePublicTransport wraps an http.RoundTripper with fail-closed SSRF checks:
// URL validation, DNS resolution pinning to validated public IPs, and proxy/TLS preservation.
type SafePublicTransport struct {
	base          http.RoundTripper
	tr            *http.Transport
	allowLoopback bool
	lookupIP      lookupIPFunc
	baseDial      dialFunc
	baseDialTLS   dialFunc
}

// NewSafePublicTransport wraps base so outbound HTTP(S) requests only dial validated public IPs.
// When base is *http.Transport, its proxy, TLS, and timeout settings are preserved on a clone.
// When base is a custom RoundTripper (e.g., a unit-test mock), RoundTrip still enforces ValidatePublicWebURL.
func NewSafePublicTransport(base http.RoundTripper, allowLoopback bool) http.RoundTripper {
	return newSafePublicTransport(base, allowLoopback, nil)
}

func newSafePublicTransport(base http.RoundTripper, allowLoopback bool, lookup lookupIPFunc) *SafePublicTransport {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	s := &SafePublicTransport{
		base:          base,
		allowLoopback: allowLoopback,
		lookupIP:      lookup,
	}
	if tr, ok := base.(*http.Transport); ok && tr != nil {
		cloned := tr.Clone()
		if cloned.DialContext != nil {
			s.baseDial = cloned.DialContext
		} else if cloned.Dial != nil {
			legacyDial := cloned.Dial
			s.baseDial = func(_ context.Context, network, addr string) (net.Conn, error) {
				return legacyDial(network, addr)
			}
			cloned.Dial = nil
		} else {
			d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
			s.baseDial = d.DialContext
		}
		if cloned.DialTLSContext != nil {
			s.baseDialTLS = cloned.DialTLSContext
			cloned.DialTLSContext = s.safeDialTLSContext
		} else if cloned.DialTLS != nil {
			legacyDialTLS := cloned.DialTLS
			s.baseDialTLS = func(_ context.Context, network, addr string) (net.Conn, error) {
				return legacyDialTLS(network, addr)
			}
			cloned.DialTLS = nil
			cloned.DialTLSContext = s.safeDialTLSContext
		}
		cloned.DialContext = s.safeDialContext
		s.tr = cloned
	}
	return s
}

// RoundTrip validates the request URL (and resolved target when proxied) before delegating.
func (s *SafePublicTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if s == nil || s.base == nil {
		return nil, errors.New("http transport required")
	}
	if req == nil || req.URL == nil {
		return nil, errors.New("invalid URL")
	}
	if _, err := ValidatePublicWebURL(req.URL.String(), s.allowLoopback); err != nil {
		return nil, err
	}
	if s.tr == nil {
		return s.base.RoundTrip(req)
	}
	if s.tr.Proxy != nil {
		proxyURL, err := s.tr.Proxy(req)
		if err != nil {
			return nil, err
		}
		if proxyURL != nil {
			if err := s.validateProxiedTarget(req.Context(), req.URL.Hostname()); err != nil {
				return nil, err
			}
			ctx := context.WithValue(req.Context(), proxyAddrCtxKey{}, canonicalProxyAddr(proxyURL))
			req = req.WithContext(ctx)
		}
	}
	return s.tr.RoundTrip(req)
}

func (s *SafePublicTransport) validateProxiedTarget(ctx context.Context, host string) error {
	if s.allowLoopback {
		return nil
	}
	trimmed := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if trimmed == "" {
		return errors.New("URL host is required")
	}
	if _, err := netip.ParseAddr(trimmed); err == nil {
		return nil // IP literals were already checked by ValidatePublicWebURL.
	}
	if !strings.Contains(trimmed, ".") {
		return errors.New("local network URLs are not allowed")
	}
	addrs, err := s.lookupIP(ctx, trimmed)
	if err != nil {
		// In proxy-only networks, local DNS may not exist; fail only if DNS actually resolves to a non-public IP.
		return nil
	}
	for _, ia := range addrs {
		addr, ok := netip.AddrFromSlice(ia.IP)
		if !ok || !isAllowedPublicAddr(addr, s.allowLoopback) {
			return errors.New("resolved to non-public IP address")
		}
	}
	return nil
}

func (s *SafePublicTransport) safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if proxyAddr, ok := ctx.Value(proxyAddrCtxKey{}).(string); ok && proxyAddr != "" && addr == proxyAddr {
		return s.baseDial(ctx, network, addr)
	}
	ips, port, err := s.resolveValidatedIPs(ctx, addr)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := s.baseDial(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("failed to dial validated IP")
}

func (s *SafePublicTransport) safeDialTLSContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if proxyAddr, ok := ctx.Value(proxyAddrCtxKey{}).(string); ok && proxyAddr != "" && addr == proxyAddr {
		return s.baseDialTLS(ctx, network, addr)
	}
	ips, port, err := s.resolveValidatedIPs(ctx, addr)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(addr)
	var tlsCfg *tls.Config
	if s.tr != nil && s.tr.TLSClientConfig != nil {
		tlsCfg = s.tr.TLSClientConfig.Clone()
	} else {
		tlsCfg = &tls.Config{}
	}
	if tlsCfg.ServerName == "" {
		tlsCfg.ServerName = host
	}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := s.baseDial(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr != nil {
			lastErr = dialErr
			continue
		}
		tlsConn := tls.Client(conn, tlsCfg)
		if hsErr := tlsConn.HandshakeContext(ctx); hsErr != nil {
			_ = conn.Close()
			lastErr = hsErr
			continue
		}
		return tlsConn, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("failed to dial validated TLS IP")
}

func (s *SafePublicTransport) resolveValidatedIPs(ctx context.Context, addr string) ([]netip.Addr, string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, "", fmt.Errorf("invalid dial address: %w", err)
	}
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return nil, "", errors.New("dial host is required")
	}
	if !s.allowLoopback && (strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost")) {
		return nil, "", errors.New("local network URLs are not allowed")
	}
	if parsed, parseErr := netip.ParseAddr(host); parseErr == nil {
		unmapped := parsed.Unmap()
		if !isAllowedPublicAddr(unmapped, s.allowLoopback) {
			return nil, "", errors.New("private or loopback IP addresses are not allowed")
		}
		return []netip.Addr{unmapped}, port, nil
	}
	resolved, err := s.lookupIP(ctx, host)
	if err != nil {
		return nil, "", fmt.Errorf("resolve host: %w", err)
	}
	if len(resolved) == 0 {
		return nil, "", errors.New("host resolved to no IP addresses")
	}
	out := make([]netip.Addr, 0, len(resolved))
	for _, ia := range resolved {
		parsed, ok := netip.AddrFromSlice(ia.IP)
		if !ok {
			return nil, "", errors.New("invalid resolved IP address")
		}
		// Reject scoped/zoned link-local IPv6 addresses regardless of allowLoopback.
		if parsed.Zone() != "" {
			return nil, "", errors.New("zoned IP addresses are not allowed")
		}
		unmapped := parsed.Unmap()
		if !isAllowedPublicAddr(unmapped, s.allowLoopback) {
			return nil, "", errors.New("resolved to non-public IP address")
		}
		out = append(out, unmapped)
	}
	return out, port, nil
}

func isAllowedPublicAddr(addr netip.Addr, allowLoopback bool) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return allowLoopback
	}
	if addr.IsUnspecified() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		cgnatPrefix.Contains(addr) ||
		thisNetPrefix.Contains(addr) ||
		!addr.IsGlobalUnicast() {
		return false
	}
	return true
}

func canonicalProxyAddr(u *url.URL) string {
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

// ValidatePublicWebURL validates that raw is an http or https URL targeting a public host.
// When allowLoopback is true (for unit tests), loopback hosts/IPs are permitted while private,
// link-local, CGNAT, multicast, and unspecified addresses remain blocked.
func ValidatePublicWebURL(raw string, allowLoopback bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("only http and https URLs are supported")
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "" {
		return nil, errors.New("URL host is required")
	}
	if !allowLoopback {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "0.0.0.0" {
			return nil, errors.New("local network URLs are not allowed")
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isAllowedPublicAddr(addr, allowLoopback) {
			return nil, errors.New("private or loopback IP URLs are not allowed")
		}
	}
	return u, nil
}

func newPublicHTTPClient(rt http.RoundTripper, timeout time.Duration, allowLoopback bool) (*http.Client, error) {
	if rt == nil {
		return nil, errors.New("http transport required")
	}
	return &http.Client{
		Transport: NewSafePublicTransport(rt, allowLoopback),
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxPublicRedirects {
				return errors.New("too many redirects")
			}
			if _, err := ValidatePublicWebURL(req.URL.String(), allowLoopback); err != nil {
				return err
			}
			return nil
		},
	}, nil
}
