package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func TestGenerateImageOpenAICompat(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(tinyPNG)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret-key-123" {
			t.Fatalf("unexpected auth header: %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["prompt"] != "a warm glowing lantern" {
			t.Fatalf("unexpected prompt: %v", body["prompt"])
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"b64_json":       b64,
				"revised_prompt": "warm lantern at dusk",
			}},
		})
	}))
	defer srv.Close()

	cfg := Config{
		Kind:    "chat-completions",
		BaseURL: srv.URL,
		Key:     "secret-key-123",
		Client:  srv.Client(),
	}
	res, err := cfg.GenerateImage(context.Background(), ImageRequest{
		Prompt: "a warm glowing lantern",
		Model:  "gpt-image-1",
	})
	if err != nil {
		t.Fatalf("GenerateImage failed: %v", err)
	}
	if len(res.Data) != len(tinyPNG) || res.MediaType != "image/png" || res.RevisedPrompt != "warm lantern at dusk" {
		t.Fatalf("unexpected image result: len=%d media=%q revised=%q", len(res.Data), res.MediaType, res.RevisedPrompt)
	}
}

func TestGenerateImageGeminiAndErrorRedaction(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(tinyPNG)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "bad-model") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid key secret-key-xyz"}`))
			return
		}
		if r.URL.Path != "/v1beta/models/gemini-2.5-flash-image:generateContent" {
			t.Fatalf("unexpected gemini path: %s", r.URL.Path)
		}
		if r.Header.Get("x-goog-api-key") != "secret-key-xyz" {
			t.Fatalf("missing x-goog-api-key header")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []map[string]any{{
				"content": map[string]any{
					"parts": []map[string]any{
						{"text": "generated"},
						{"inlineData": map[string]any{"mimeType": "image/png", "data": b64}},
					},
				},
			}},
		})
	}))
	defer srv.Close()

	cfg := Config{
		Kind:    "chat-completions",
		BaseURL: srv.URL + "/v1beta",
		Key:     "secret-key-xyz",
		Client:  srv.Client(),
	}
	res, err := cfg.GenerateImage(context.Background(), ImageRequest{
		Prompt: "minimal geometric bauhaus poster",
		Model:  "gemini-2.5-flash-image",
	})
	if err != nil {
		t.Fatalf("gemini GenerateImage failed: %v", err)
	}
	if len(res.Data) != len(tinyPNG) || res.MediaType != "image/png" {
		t.Fatalf("unexpected gemini result: len=%d media=%q", len(res.Data), res.MediaType)
	}

	_, err = cfg.GenerateImage(context.Background(), ImageRequest{
		Prompt: "test",
		Model:  "gemini-bad-model-image",
	})
	if err == nil || strings.Contains(err.Error(), "secret-key-xyz") {
		t.Fatalf("expected redacted error, got %v", err)
	}
}

func TestGeminiImageEndpointStripsOpenAISuffix(t *testing.T) {
	got, isPredict, err := geminiImageEndpoint("https://generativelanguage.googleapis.com/v1beta/openai", "gemini-2.5-flash-image")
	want := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash-image:generateContent"
	if err != nil || isPredict || got != want {
		t.Fatalf("geminiImageEndpoint(gemini) = (%q, %v, %v), want (%q, false, nil)", got, isPredict, err, want)
	}
	gotPredict, isPredict2, err := geminiImageEndpoint("https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", "imagen-3.0-generate-002")
	wantPredict := "https://generativelanguage.googleapis.com/v1beta/models/imagen-3.0-generate-002:predict"
	if err != nil || !isPredict2 || gotPredict != wantPredict {
		t.Fatalf("geminiImageEndpoint(imagen) = (%q, %v, %v), want (%q, true, nil)", gotPredict, isPredict2, err, wantPredict)
	}
}

func TestGenerateImageRelayFallbacksAndAuth(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(tinyPNG)
	dataURI := "data:image/png;base64," + b64

	t.Run("fallback_to_chat_completions_message_images", func(t *testing.T) {
		var sawImagesGen, sawChatComp bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer relay-key" {
				t.Fatalf("expected Bearer auth even for messages kind, got %q", got)
			}
			switch r.URL.Path {
			case "/v1/images/generations":
				sawImagesGen = true
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"upstream unsupported"}`))
			case "/v1/chat/completions":
				sawChatComp = true
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{
						"message": map[string]any{
							"content": "here is your image",
							"images": []map[string]any{{
								"image_url": map[string]any{"url": dataURI},
							}},
						},
					}},
				})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		}))
		defer srv.Close()

		cfg := Config{
			Kind:    "messages",
			BaseURL: srv.URL + "/v1",
			Key:     "relay-key",
			Client:  srv.Client(),
		}
		res, err := cfg.GenerateImage(context.Background(), ImageRequest{
			Prompt: "a cozy teapot",
			Model:  "seedream-3.0",
		})
		if err != nil {
			t.Fatalf("GenerateImage fallback failed: %v", err)
		}
		if !sawImagesGen || !sawChatComp {
			t.Fatalf("expected /images/generations -> /chat/completions fallback, saw=(%v,%v)", sawImagesGen, sawChatComp)
		}
		if len(res.Data) != len(tinyPNG) || res.MediaType != "image/png" {
			t.Fatalf("unexpected image result: len=%d media=%q", len(res.Data), res.MediaType)
		}
	})

	t.Run("relay_gemini_falls_back_to_generateContent", func(t *testing.T) {
		var sawImagesGen, sawGemini bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/images/generations":
				sawImagesGen = true
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
			case "/v1/models/gemini-2.5-flash-image:generateContent":
				sawGemini = true
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"candidates": []map[string]any{{
						"content": map[string]any{
							"parts": []map[string]any{
								{"inlineData": map[string]any{"mimeType": "image/png", "data": b64}},
							},
						},
					}},
				})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		}))
		defer srv.Close()

		cfg := Config{
			Kind:    "chat-completions",
			BaseURL: srv.URL + "/v1",
			Key:     "relay-key",
			Client:  srv.Client(),
		}
		res, err := cfg.GenerateImage(context.Background(), ImageRequest{
			Prompt: "blue origami crane",
			Model:  "gemini-2.5-flash-image",
		})
		if err != nil {
			t.Fatalf("relay gemini fallback failed: %v", err)
		}
		if !sawImagesGen || !sawGemini || len(res.Data) != len(tinyPNG) {
			t.Fatalf("unexpected relay gemini flow: saw=(%v,%v) len=%d", sawImagesGen, sawGemini, len(res.Data))
		}
	})

	t.Run("openai_400_strips_size_and_retries", func(t *testing.T) {
		attempts := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if attempts == 1 {
				if body["size"] != "1536x1024" {
					t.Fatalf("expected size on first attempt, got %v", body["size"])
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid size parameter"}`))
				return
			}
			if _, hasSize := body["size"]; hasSize {
				t.Fatalf("expected size stripped on retry, got %v", body)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"b64_json": b64}},
			})
		}))
		defer srv.Close()

		cfg := Config{
			Kind:    "chat-completions",
			BaseURL: srv.URL + "/v1",
			Key:     "k",
			Client:  srv.Client(),
		}
		res, err := cfg.GenerateImage(context.Background(), ImageRequest{
			Prompt: "minimalist logo",
			Model:  "flux-pro",
			Size:   "1536x1024",
		})
		if err != nil || attempts != 2 || len(res.Data) != len(tinyPNG) {
			t.Fatalf("expected 400 retry without size to succeed: attempts=%d len=%d err=%v", attempts, len(res.Data), err)
		}
	})
}

func TestParseModelSpecsRetainsImageCapability(t *testing.T) {
	raw := []byte(`{"data":[
		{"id":"gpt-5","capabilities":{"type":"chat"}},
		{"id":"gpt-image-1","capabilities":{"type":"image"}},
		{"id":"text-embedding-3","capabilities":{"type":"embeddings"}}
	]}`)
	specs, err := parseModelSpecs(raw)
	if err != nil || len(specs) != 2 {
		t.Fatalf("expected chat + image models retained (2), got err=%v %+v", err, specs)
	}
	if specs[0].ID != "gpt-5" || specs[1].ID != "gpt-image-1" {
		t.Fatalf("unexpected specs: %+v", specs)
	}
}
