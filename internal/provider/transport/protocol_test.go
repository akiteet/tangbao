package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"tangbao/agent/dialect"
	"testing"
)

func TestGenerationEndpointContract(t *testing.T) {
	for _, kind := range []string{"", "custom", "chat-completions", "messages", "responses", "codex-oauth"} {
		p, err := generationProtocol(kind)
		if err != nil {
			t.Fatal(err)
		}
		path := string(p)
		other := "/responses"
		if p == responsesProtocol {
			other = "/messages"
		}
		for _, tc := range []struct{ base, want string }{
			{"", "/v1" + path}, {"/", "/v1" + path}, {"/api%2Fg/v2/?x=a%2Bb", "/api%2Fg/v2" + path + "?x=a%2Bb"}, {path + "/?x=1", path + "?x=1"}, {"/custom" + other, ""},
		} {
			t.Run(kind+tc.base, func(t *testing.T) {
				var hits int
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits++
					if r.URL.RequestURI() != tc.want {
						t.Errorf("uri=%q want=%q", r.URL.RequestURI(), tc.want)
					}
					w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
					_, _ = io.WriteString(w, terminalFixture(strings.TrimPrefix(path, "/")))
				}))
				defer server.Close()
				c := Config{Kind: kind, BaseURL: server.URL + tc.base, Client: server.Client()}
				req := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
				for _, err := range []error{c.Probe(context.Background(), "m"), c.Stream(context.Background(), req, "", 0, func(dialect.Event) error { return nil })} {
					if tc.want == "" {
						if err == nil || !strings.Contains(err.Error(), "冲突") {
							t.Fatal(err)
						}
					} else if err != nil {
						t.Fatal(err)
					}
				}
				if tc.want == "" && hits != 0 {
					t.Fatalf("sent %d requests for conflicting config", hits)
				}
				if tc.want != "" && hits != 2 {
					t.Fatalf("got %d requests", hits)
				}
			})
		}
	}
}

func TestResponseContractRejectsBeforeEmission(t *testing.T) {
	for _, kind := range []string{"chat-completions", "messages", "responses", "codex-oauth", "custom"} {
		wrong := terminalFixture("responses")
		if kind == "responses" || kind == "codex-oauth" {
			wrong = terminalFixture("messages")
		}
		for _, tc := range []struct{ mime, body string }{
			{"text/html", "<html>hello</html>"}, {"application/json", "{}"}, {"text/event-stream", "<html>wrong header</html>"}, {"text/event-stream", wrong},
		} {
			t.Run(kind+"/"+tc.mime, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", tc.mime)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer server.Close()
				c := Config{Kind: kind, BaseURL: server.URL, Client: server.Client()}
				req := dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
				count := 0
				streamErr := c.Stream(context.Background(), req, "", 0, func(dialect.Event) error { count++; return nil })
				probeErr := c.Probe(context.Background(), "m")
				if kind == "codex-oauth" {
					if streamErr == nil || probeErr == nil || errors.Is(streamErr, errProtocolMismatch) || count != 0 {
						t.Fatalf("Codex stream=%v probe=%v delivered=%d", streamErr, probeErr, count)
					}
					return
				}
				if !errors.Is(streamErr, errProtocolMismatch) || !errors.Is(probeErr, errProtocolMismatch) || count != 0 {
					t.Fatalf("err=%v delivered=%d", streamErr, count)
				}
			})
		}
	}
}

func TestCodexMetadataDoesNotInterruptResponses(t *testing.T) {
	const prefix = "event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\",\"rate_limits\":{}}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, prefix+"data: {\"type\":\"server_metadata\"}\n\n"+"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"+terminalFixture("responses"))
	}))
	defer server.Close()
	cfg := Config{Kind: "codex-oauth", BaseURL: server.URL, Client: server.Client()}
	var reply strings.Builder
	err := cfg.Stream(context.Background(), dialect.Request{Model: "m", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}, "", 0, func(ev dialect.Event) error {
		reply.WriteString(ev.Text)
		return nil
	})
	if err != nil || reply.String() != "hello" {
		t.Fatalf("reply=%q err=%v", reply.String(), err)
	}
}

func TestCodexReadsHTTP200Body(t *testing.T) {
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\r\n\r\n"
	complete := delta + terminalFixture("responses")
	for _, tc := range []struct {
		name, media, body, wantText, wantError string
	}{
		{"missing header", "", ": keepalive\r\n\r\n" + complete, "ok", ""},
		{"UTF-8 BOM", "", "\uFEFF" + complete, "ok", ""},
		{"generic header", "application/octet-stream", complete, "ok", ""},
		{"empty", "", "", "", "空响应"},
		{"HTML", "", " \r\n<html>private</html>", "", "HTML"},
		{"JSON", "application/json", "{\"detail\":\"private\"}", "", "JSON"},
		{"truncated after text", "", delta, "ok", "terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				if r.URL.Path != "/backend-api/codex/responses" || r.Method != "POST" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				if tc.media == "" {
					w.Header()["Content-Type"] = nil // suppress net/http content sniffing
				} else {
					w.Header().Set("Content-Type", tc.media)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			cfg := Config{Kind: "codex-oauth", BaseURL: server.URL + "/backend-api/codex", Client: server.Client()}
			req := dialect.Request{Model: "gpt-6.2-sol", Messages: []dialect.Message{{Role: "user", Content: "hi"}}}
			var reply strings.Builder
			done := false
			err := cfg.Stream(context.Background(), req, "", 0, func(e dialect.Event) error {
				reply.WriteString(e.Text)
				done = done || e.Kind == dialect.KindDone
				return nil
			})
			if (err == nil) != (tc.wantError == "") || err != nil && (!strings.Contains(err.Error(), tc.wantError) || strings.Contains(err.Error(), "private")) {
				t.Fatalf("err=%v, want %q", err, tc.wantError)
			}
			if reply.String() != tc.wantText || done != (err == nil) || hits != 1 {
				t.Fatalf("text=%q done=%t requests=%d", reply.String(), done, hits)
			}
		})
	}
}
