package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDownloadBytesBlocksSSRFAndRedirects(t *testing.T) {
	rt := rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
			Body:       io.NopCloser(strings.NewReader("ok")),
			Request:    r,
		}, nil
	})

	data, ct, err := DownloadBytes(context.Background(), rt, "https://example.com/file.bin", 1024)
	if err != nil || string(data) != "ok" || ct != "application/octet-stream" {
		t.Fatalf("DownloadBytes public failed: data=%q ct=%q err=%v", string(data), ct, err)
	}

	for _, bad := range []string{
		"http://127.0.0.1/a.png",
		"http://localhost/a.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/a.png",
		"http://100.64.0.1/a.png",
		"http://[::ffff:127.0.0.1]/a.png",
		"file:///etc/passwd",
	} {
		if _, _, err := DownloadBytes(context.Background(), rt, bad, 1024); err == nil {
			t.Errorf("expected DownloadBytes(%q) to fail", bad)
		}
	}

	for _, redirTarget := range []string{
		"http://127.0.0.1/secret",
		"http://169.254.169.254/latest/meta-data/",
		"file:///C:/Windows/win.ini",
	} {
		redirRT := rtFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{redirTarget}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		})
		if _, _, err := DownloadBytes(context.Background(), redirRT, "https://example.com/a", 1024); err == nil {
			t.Errorf("expected DownloadBytes redirect to %q to be rejected", redirTarget)
		}
	}
}

func TestDownloadBytesLoopbackHelperAndSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("12345"))
		case "/big":
			_, _ = w.Write([]byte("0123456789"))
		case "/redirect-private":
			http.Redirect(w, r, "http://169.254.169.254/meta", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	data, ct, err := downloadBytes(context.Background(), srv.Client().Transport, srv.URL+"/ok", 10, true)
	if err != nil || string(data) != "12345" || ct != "image/png" {
		t.Fatalf("downloadBytes ok = (%q, %q, %v)", string(data), ct, err)
	}
	if _, _, err := downloadBytes(context.Background(), srv.Client().Transport, srv.URL+"/big", 5, true); err == nil {
		t.Fatal("expected size limit error")
	}
	if _, _, err := downloadBytes(context.Background(), srv.Client().Transport, srv.URL+"/redirect-private", 100, true); err == nil {
		t.Fatal("expected redirect to link-local IP to be rejected even with allowLoopback=true")
	}
}
