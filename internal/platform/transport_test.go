package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestIsAllowedUpdateURL(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"https://updates.example.com/update.json", true},
		{"http://localhost:8080/update.json", true},
		{"http://127.0.0.1:9000/update.json", true},
		{"http://[::1]:9000/update.json", true},
		{"http://updates.example.com/update.json", false},
		{"file:///C:/update.json", false},
	} {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.raw, err)
		}
		if got := IsAllowedUpdateURL(u); got != tc.want {
			t.Errorf("IsAllowedUpdateURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	if IsAllowedUpdateURL(nil) {
		t.Error("IsAllowedUpdateURL(nil) = true, want false")
	}
}

func TestOpenUpdateStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/not-found" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("User-Agent"); got != "mygo-updater" {
			http.Error(w, "bad user agent: "+got, http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"version":"0.2.0"}`)
	}))
	defer srv.Close()

	rc, err := OpenUpdateStream(context.Background(), srv.URL+"/update.json")
	if err != nil {
		t.Fatalf("OpenUpdateStream: %v", err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(data) != `{"version":"0.2.0"}` {
		t.Fatalf("stream body = %q (%v)", string(data), err)
	}

	if _, err := OpenUpdateStream(context.Background(), srv.URL+"/not-found"); err == nil {
		t.Fatal("expected error for 404 response")
	}
	if _, err := OpenUpdateStream(context.Background(), "http://updates.example.com/update.json"); err == nil {
		t.Fatal("expected non-loopback HTTP URL to be rejected")
	}
}
