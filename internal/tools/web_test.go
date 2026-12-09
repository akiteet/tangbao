package tools

import (
	"context"
	"strings"
	"testing"

	"tangbao/agent"
	"tangbao/internal/provider/transport"
)

func TestWebSearchAndFetchToolsRegistered(t *testing.T) {
	ws := Workspace{
		WebSearch: func(_ context.Context, query string, limit int) ([]transport.WebSearchResult, error) {
			return []transport.WebSearchResult{{Title: "Magpie", URL: "https://github.com/yetone/magpie", Snippet: query}}, nil
		},
		WebFetch: func(_ context.Context, rawURL string, _ int) (transport.WebPageResult, error) {
			return transport.WebPageResult{URL: rawURL, Title: "Magpie Repo", Content: "README content"}, nil
		},
	}
	reg, err := NewWorkspaceRegistry(t.TempDir(), ws, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewWorkspaceRegistry: %v", err)
	}
	var ctx = context.Background()
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"web_search", `{"query":"yetone magpie","limit":3}`, `"title":"Magpie"`},
		{"web_fetch", `{"url":"https://github.com/yetone/magpie"}`, `"content":"README content"`},
	} {
		tool, ok := reg.Get(tc.name)
		if !ok {
			t.Fatalf("missing tool %s", tc.name)
		}
		out, runErr := tool.Run(ctx, []byte(tc.input))
		if runErr != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%s failed: err=%v out=%q", tc.name, runErr, out)
		}
	}
	// Ensure both are advertised in Specs for model tool-calling.
	foundSearch, foundFetch := false, false
	for _, s := range reg.Specs() {
		switch s.Name {
		case "web_search":
			foundSearch = true
		case "web_fetch":
			foundFetch = true
		}
	}
	if !foundSearch || !foundFetch {
		t.Fatalf("missing web tools in Specs: %+v", []agent.Spec(reg.Specs()))
	}
}
