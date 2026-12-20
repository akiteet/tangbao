package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestValidatePublicWebURL(t *testing.T) {
	blocked := []string{
		"",
		"file:///etc/passwd",
		"ftp://example.com/a",
		"gopher://127.0.0.1:70/",
		"https:///missing-host",
		"http://localhost/admin",
		"http://localhost./admin",
		"http://foo.localhost/admin",
		"http://foo.localhost./admin",
		"http://0.0.0.0:8080/",
		"http://0.1.2.3/",
		"http://127.0.0.1/admin",
		"http://10.0.0.1/",
		"http://172.16.5.4/",
		"http://192.168.1.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/",
		"http://100.127.255.254/",
		"http://224.0.0.1/",
		"http://255.255.255.255/",
		"http://[::]/",
		"http://[::1]/",
		"http://[fe80::1]/",
		"http://[fc00::1]/",
		"http://[ff02::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[::ffff:10.0.0.1]/",
		"http://[::ffff:169.254.169.254]/",
		"http://[::ffff:100.64.0.1]/",
	}
	for _, raw := range blocked {
		if _, err := ValidatePublicWebURL(raw, false); err == nil {
			t.Errorf("ValidatePublicWebURL(%q, false) succeeded, want error", raw)
		}
	}

	allowed := []string{
		"https://example.com/docs",
		"http://8.8.8.8/dns",
		"https://[2606:4700:4700::1111]/",
	}
	for _, raw := range allowed {
		if _, err := ValidatePublicWebURL(raw, false); err != nil {
			t.Errorf("ValidatePublicWebURL(%q, false) = %v, want nil", raw, err)
		}
	}

	// allowLoopback permits loopback only; private/link-local/CGNAT remain blocked.
	if _, err := ValidatePublicWebURL("http://127.0.0.1:8080/ok", true); err != nil {
		t.Fatalf("expected loopback allowed when allowLoopback=true: %v", err)
	}
	if _, err := ValidatePublicWebURL("http://[::1]:8080/ok", true); err != nil {
		t.Fatalf("expected IPv6 loopback allowed when allowLoopback=true: %v", err)
	}
	for _, stillBlocked := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://100.64.0.1/",
		"http://[::ffff:10.0.0.1]/",
	} {
		if _, err := ValidatePublicWebURL(stillBlocked, true); err == nil {
			t.Errorf("ValidatePublicWebURL(%q, true) succeeded, want non-loopback private IP blocked", stillBlocked)
		}
	}
}

func TestSafePublicTransportBlocksDNSRebindingAndPrivateIPs(t *testing.T) {
	cases := []struct {
		name      string
		resolved  []net.IPAddr
		wantBlock bool
	}{
		{"loopback_v4", []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, true},
		{"loopback_v6", []net.IPAddr{{IP: net.ParseIP("::1")}}, true},
		{"rfc1918_10", []net.IPAddr{{IP: net.ParseIP("10.1.2.3")}}, true},
		{"rfc1918_172", []net.IPAddr{{IP: net.ParseIP("172.16.0.5")}}, true},
		{"rfc1918_192", []net.IPAddr{{IP: net.ParseIP("192.168.10.20")}}, true},
		{"link_local_metadata", []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, true},
		{"link_local_v6_zoned", []net.IPAddr{{IP: net.ParseIP("fe80::1"), Zone: "eth0"}}, true},
		{"cgnat", []net.IPAddr{{IP: net.ParseIP("100.64.0.1")}}, true},
		{"unspecified", []net.IPAddr{{IP: net.ParseIP("0.0.0.0")}}, true},
		{"multicast", []net.IPAddr{{IP: net.ParseIP("224.0.0.251")}}, true},
		{"v4_mapped_v6_private", []net.IPAddr{{IP: net.ParseIP("::ffff:192.168.1.1")}}, true},
		{"v4_mapped_v6_loopback", []net.IPAddr{{IP: net.ParseIP("::ffff:127.0.0.1")}}, true},
		{"mixed_public_and_private", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("10.0.0.1")}}, true},
		{"public_v4", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dialedAddr string
			var dialCount atomic.Int32
			base := &http.Transport{
				DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
					dialCount.Add(1)
					dialedAddr = addr
					return nil, errors.New("sentinel dial")
				},
			}
			rt := newSafePublicTransport(base, false, func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return tc.resolved, nil
			})
			req, _ := http.NewRequest(http.MethodGet, "http://rebind.example.com:8080/test", nil)
			_, err := rt.RoundTrip(req)
			if err == nil {
				t.Fatal("expected error from sentinel/blocked dial")
			}
			if tc.wantBlock {
				if dialCount.Load() != 0 {
					t.Fatalf("expected non-public IP to be blocked before dialing, dialed %q", dialedAddr)
				}
			} else {
				if dialCount.Load() != 1 || dialedAddr != "93.184.216.34:8080" {
					t.Fatalf("expected pinned public IP dial 93.184.216.34:8080, got count=%d addr=%q (err=%v)", dialCount.Load(), dialedAddr, err)
				}
			}
		})
	}
}

func TestSafePublicTransportPreservesProxyAndTLS(t *testing.T) {
	proxyURL, _ := url.Parse("http://127.0.0.1:7890")
	var dialed []string
	base := &http.Transport{
		Proxy:           func(*http.Request) (*url.URL, error) { return proxyURL, nil },
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			return nil, errors.New("sentinel proxy dial")
		},
	}
	rt := newSafePublicTransport(base, false, func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "rebind.example.com" {
			return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	})
	if rt.tr.TLSClientConfig == nil || rt.tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("expected TLSClientConfig to be preserved on cloned transport")
	}

	// Public target through local proxy is permitted to dial the proxy address.
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/ok", nil)
	_, _ = rt.RoundTrip(req)
	if len(dialed) != 1 || dialed[0] != "127.0.0.1:7890" {
		t.Fatalf("expected proxy dial 127.0.0.1:7890, got %v", dialed)
	}

	// Private-resolving hostname is still blocked even when a local proxy is configured.
	dialed = nil
	badReq, _ := http.NewRequest(http.MethodGet, "http://rebind.example.com/secret", nil)
	if _, err := rt.RoundTrip(badReq); err == nil {
		t.Fatal("expected proxied request to private-resolving host to fail")
	}
	if len(dialed) != 0 {
		t.Fatalf("expected zero proxy dials for blocked target, got %v", dialed)
	}

	// Custom non-*http.Transport RoundTripper still works for public URLs and blocks private ones.
	mock := rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})
	safeMock := NewSafePublicTransport(mock, false)
	if _, err := safeMock.RoundTrip(req); err != nil {
		t.Fatalf("expected mock RoundTripper public URL to pass: %v", err)
	}
	privReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1/admin", nil)
	if _, err := safeMock.RoundTrip(privReq); err == nil {
		t.Fatal("expected mock RoundTripper private URL to be rejected")
	}
}
