package main
import ("context"; "net/http"; "tangbao/internal/platform"; "tangbao/internal/provider")
type ChatMessage = provider.ChatMessage
type ChatRequest = provider.ChatRequest
type Usage = provider.Usage
type Delta = provider.Delta
type providerRequest struct { ChatRequest; kind, baseURL, key string; client *http.Client; maxOutput int }
func StreamProvider(ctx context.Context, req providerRequest, emit func(Delta) error) error {
 if req.client == nil { req.client = &http.Client{Transport: platform.ProviderTransport()} }
 return provider.StreamProvider(ctx, provider.Request{ChatRequest: req.ChatRequest, Kind: req.kind, BaseURL: req.baseURL, Key: req.key, Client: req.client, MaxOutput: req.maxOutput}, emit)
}
