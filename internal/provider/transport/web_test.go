package transport

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"tangbao/agent/dialect"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchWebPageAndSearchParsers(t *testing.T) {
	rt := rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body: io.NopCloser(strings.NewReader(
				`<html><head><title>Magpie &amp; Co</title><script>var secret=1;</script></head><body><h1>Magpie</h1><p>Hello world</p></body></html>`,
			)),
			Request: r,
		}, nil
	})
	res, err := FetchWebPage(context.Background(), rt, "https://example.com/magpie", 5000)
	if err != nil {
		t.Fatalf("FetchWebPage: %v", err)
	}
	if res.Title != "Magpie & Co" || !strings.Contains(res.Content, "Hello world") || strings.Contains(res.Content, "secret") {
		t.Fatalf("unexpected page result: %+v", res)
	}

	if _, err := FetchWebPage(context.Background(), rt, "http://127.0.0.1:8080/admin", 5000); err == nil {
		t.Fatal("expected loopback URL to be rejected")
	}

	ddgHTML := `<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Fyetone%2Fmagpie">yetone/magpie</a><a class="result__snippet">A Go project</a>`
	items := parseDuckDuckGoResults(ddgHTML, 5)
	if len(items) != 1 || items[0].URL != "https://github.com/yetone/magpie" || items[0].Title != "yetone/magpie" {
		t.Fatalf("unexpected DDG results: %+v", items)
	}
}

func TestFetchWebPageBlocksSSRFRedirects(t *testing.T) {
	for _, target := range []string{
		"http://127.0.0.1/admin",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/secret",
		"http://[::ffff:127.0.0.1]/secret",
		"file:///etc/passwd",
	} {
		rt := rtFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{target}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		})
		if _, err := FetchWebPage(context.Background(), rt, "https://example.com/start", 5000); err == nil {
			t.Errorf("expected redirect to %q to be rejected", target)
		}
	}

	hops := 0
	loopRT := rtFunc(func(r *http.Request) (*http.Response, error) {
		hops++
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"https://example.com/next"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})
	if _, err := FetchWebPage(context.Background(), loopRT, "https://example.com/start", 5000); err == nil {
		t.Fatal("expected >5 redirects to be rejected")
	}
}

func TestStreamRetriesTransientEOFBeforeAnyEvent(t *testing.T) {
	var attempts atomic.Int32
	rt := rtFunc(func(r *http.Request) (*http.Response, error) {
		n := attempts.Add(1)
		if n == 1 {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(&errReader{err: io.ErrUnexpectedEOF}),
			}, nil
		}
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
					"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
					"data: [DONE]\n\n",
			)),
		}, nil
	})
	cfg := Config{Kind: "chat-completions", BaseURL: "https://api.example.com/v1", Key: "k", Client: &http.Client{Transport: rt}}
	var got strings.Builder
	err := cfg.Stream(context.Background(), dialect.Request{
		Model:    "m",
		Messages: []dialect.Message{{Role: "user", Content: "hi"}},
	}, "", 0, func(ev dialect.Event) error {
		if ev.Kind == dialect.KindText {
			got.WriteString(ev.Text)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected transient EOF retry to succeed, got %v", err)
	}
	if attempts.Load() != 2 || got.String() != "ok" {
		t.Fatalf("attempts=%d got=%q", attempts.Load(), got.String())
	}
}

type errReader struct{ err error }

func (r *errReader) Read([]byte) (int, error) { return 0, r.err }
