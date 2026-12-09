package provider

import (
	"reflect"
	"testing"
)

func effortValues(opts []EffortOption) []string {
	if len(opts) == 0 {
		return nil
	}
	out := make([]string, len(opts))
	for i, o := range opts {
		out[i] = o.Value
	}
	return out
}

func TestNormalizeReasoningEffort(t *testing.T) {
	cases := map[string]string{
		"":           "",
		"minimal":    "minimal",
		"MINIMAL":    "minimal",
		"low":        "low",
		"medium":     "medium",
		"high":       "high",
		"xhigh":      "xhigh",
		"extra-high": "xhigh",
		"extra_high": "xhigh",
		"max":        "max",
		"ultra":      "",
		"invalid":    "",
	}
	for in, want := range cases {
		if got := NormalizeReasoningEffort(in); got != want {
			t.Errorf("NormalizeReasoningEffort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSupportedReasoningEfforts(t *testing.T) {
	tests := []struct {
		name  string
		kind  string
		model string
		want  []string
	}{
		{name: "gpt-4o non-reasoning", kind: "chat-completions", model: "gpt-4o", want: nil},
		{name: "gpt-4.1 non-reasoning", kind: "chat-completions", model: "gpt-4.1", want: nil},
		{name: "gpt-5-chat non-reasoning", kind: "responses", model: "gpt-5-chat-latest", want: nil},
		{name: "gpt-image-1 non-reasoning", kind: "chat-completions", model: "gpt-image-1", want: nil},
		{name: "dall-e-3 non-reasoning", kind: "chat-completions", model: "dall-e-3", want: nil},
		{name: "claude-3.5 non-reasoning", kind: "messages", model: "claude-3-5-sonnet-20241022", want: nil},
		{name: "deepseek-chat non-reasoning", kind: "chat-completions", model: "deepseek-chat", want: nil},
		{name: "empty model", kind: "chat-completions", model: "", want: nil},
		{name: "codex-oauth gpt-6.2-sol", kind: "codex-oauth", model: "gpt-6.2-sol", want: []string{"", "low", "medium", "high", "xhigh"}},
		{name: "codex-oauth does NOT blindly give xhigh to gpt-5-mini", kind: "codex-oauth", model: "gpt-5-mini", want: []string{"", "minimal", "low", "medium", "high"}},
		{name: "codex-oauth does NOT blindly give xhigh to unknown model", kind: "codex-oauth", model: "custom-codex-model", want: []string{"", "low", "medium", "high"}},
		{name: "gpt-5 base", kind: "responses", model: "openai/gpt-5", want: []string{"", "minimal", "low", "medium", "high"}},
		{name: "gpt-5.3-codex", kind: "codex-oauth", model: "gpt-5.3-codex", want: []string{"", "low", "medium", "high", "xhigh"}},
		{name: "gpt-5.1-codex-mini no fake xhigh", kind: "codex-oauth", model: "gpt-5.1-codex-mini", want: []string{"", "low", "medium", "high"}},
		{name: "o4-mini", kind: "chat-completions", model: "o4-mini", want: []string{"", "low", "medium", "high"}},
		{name: "claude-opus-4-6 supports max", kind: "messages", model: "claude-opus-4-6", want: []string{"", "low", "medium", "high", "max"}},
		{name: "claude-opus-5 supports max", kind: "messages", model: "claude-opus-5", want: []string{"", "low", "medium", "high", "max"}},
		{name: "claude-sonnet-4 no fake max", kind: "messages", model: "claude-sonnet-4", want: []string{"", "low", "medium", "high"}},
		{name: "claude-3.7-sonnet no fake max", kind: "messages", model: "claude-3.7-sonnet", want: []string{"", "low", "medium", "high"}},
		{name: "claude-haiku-4.5 no fake max", kind: "messages", model: "claude-haiku-4-5", want: []string{"", "low", "medium", "high"}},
		{name: "messages kind unknown model no fake max", kind: "messages", model: "my-custom-anthropic-proxy", want: []string{"", "low", "medium", "high"}},
		{name: "gemini-3-flash", kind: "chat-completions", model: "gemini-3-flash", want: []string{"", "minimal", "low", "medium", "high"}},
		{name: "gemini-3-pro", kind: "chat-completions", model: "gemini-3-pro", want: []string{"", "low", "medium", "high"}},
		{name: "gemini-2.5", kind: "chat-completions", model: "gemini-2.5-pro", want: []string{"", "low", "medium", "high"}},
		{name: "deepseek-reasoner", kind: "chat-completions", model: "deepseek-reasoner", want: []string{"", "low", "medium", "high"}},
		{name: "custom fallback", kind: "chat-completions", model: "deepseek-v4.1-flash", want: []string{"", "low", "medium", "high"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := effortValues(SupportedReasoningEfforts(tc.kind, tc.model))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("SupportedReasoningEfforts(%q, %q) = %v, want %v", tc.kind, tc.model, got, tc.want)
			}
		})
	}
}

func TestSupportedReasoningEffortsForModelPriority(t *testing.T) {
	// Priority 1: API-declared levels take strict precedence and are canonically ordered.
	declared := ProviderModel{
		ID:               "gpt-4o", // even if static table says non-reasoning, explicit API declaration wins
		ReasoningEfforts: []string{"xhigh", "low", "extra_high", "minimal"},
	}
	got := effortValues(SupportedReasoningEffortsForModel("codex-oauth", declared))
	want := []string{"", "minimal", "low", "xhigh"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("declared efforts = %v, want %v", got, want)
	}
	if res := ResolveModelReasoningEffortForModel("codex-oauth", declared, "high"); res != "medium" && res != "low" {
		t.Fatalf("high degrading against [minimal,low,xhigh] = %q, want low", res)
	}
	if res := ResolveModelReasoningEffortForModel("codex-oauth", declared, "xhigh"); res != "xhigh" {
		t.Fatalf("xhigh against declared [minimal,low,xhigh] = %q, want xhigh", res)
	}

	// Priority 2: When ReasoningEfforts is empty, falls back to exact model table.
	if got := effortValues(SupportedReasoningEffortsForModel("messages", ProviderModel{ID: "claude-sonnet-4"})); !reflect.DeepEqual(got, []string{"", "low", "medium", "high"}) {
		t.Fatalf("claude-sonnet-4 fallback = %v", got)
	}
}

func TestResolveModelReasoningEffort(t *testing.T) {
	if got := ResolveModelReasoningEffort("chat-completions", "gpt-4o", "high"); got != "" {
		t.Fatalf("non-reasoning model should resolve effort to empty, got %q", got)
	}
	if got := ResolveModelReasoningEffort("chat-completions", "o4-mini", "xhigh"); got != "high" {
		t.Fatalf("o4-mini xhigh should degrade to high, got %q", got)
	}
	if got := ResolveModelReasoningEffort("messages", "claude-sonnet-4", "max"); got != "high" {
		t.Fatalf("claude-sonnet-4 max should degrade to high, got %q", got)
	}
	if got := ResolveModelReasoningEffort("messages", "claude-opus-4-6", "max"); got != "max" {
		t.Fatalf("claude-opus-4-6 max should stay max, got %q", got)
	}
	if got := ResolveModelReasoningEffort("codex-oauth", "gpt-6.2-sol", "minimal"); got != "low" {
		t.Fatalf("codex-oauth minimal should degrade to low, got %q", got)
	}
}
