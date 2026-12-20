package tools

import (
	"context"
	"slices"
	"testing"
)

type fakeADE struct{}

func (fakeADE) Overview(context.Context) (string, error)        { return "{}", nil }
func (fakeADE) Inspect(context.Context, string) (string, error) { return "{}", nil }
func (fakeADE) CreateTask(context.Context, string, string, string, string) (string, error) {
	return "{}", nil
}
func (fakeADE) Send(context.Context, string, string) (string, error)   { return "", nil }
func (fakeADE) Stop(context.Context, string) (string, error)           { return "", nil }
func (fakeADE) Verify(context.Context, string, string) (string, error) { return "", nil }

func toolNames(t *testing.T, ws Workspace) []string {
	t.Helper()
	reg, err := NewWorkspaceRegistry(t.TempDir(), ws, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, spec := range reg.Specs() {
		names = append(names, spec.Name)
	}
	return names
}

func TestCapabilityGating(t *testing.T) {
	def := toolNames(t, Workspace{})
	for _, n := range []string{"bash", "web_fetch", "open_local"} {
		if !slices.Contains(def, n) {
			t.Errorf("default registry missing %s", n)
		}
	}
	for _, n := range []string{"screen_capture", "mouse_action", "ade_send"} {
		if slices.Contains(def, n) {
			t.Errorf("default registry must not expose %s", n)
		}
	}
	off := toolNames(t, Workspace{NoShell: true, NoWeb: true, NoOpen: true})
	for _, n := range []string{"bash", "bash_output", "bash_kill", "web_search", "web_fetch", "open_local"} {
		if slices.Contains(off, n) {
			t.Errorf("%s must be gated off", n)
		}
	}
	on := toolNames(t, Workspace{Computer: true, ADE: fakeADE{}})
	for _, n := range []string{"screen_capture", "window_list", "window_control", "ui_inspect", "ui_invoke", "mouse_action", "keyboard_action", "clipboard_get", "clipboard_set", "ade_overview", "ade_send", "ade_verify"} {
		if !slices.Contains(on, n) {
			t.Errorf("missing %s", n)
		}
	}
}

func TestParseChord(t *testing.T) {
	got, err := parseChord("Ctrl+Shift+S")
	if err != nil || !slices.Equal(got, []uint16{0x11, 0x10, 'S'}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if f5, _ := parseChord("f5"); !slices.Equal(f5, []uint16{0x74}) {
		t.Fatalf("f5 = %v", f5)
	}
	if _, err := parseChord("ctrl+nope"); err == nil {
		t.Fatal("expected error")
	}
}

func TestDesktopToolsRequireApproval(t *testing.T) {
	reg, err := NewWorkspaceRegistry(t.TempDir(), Workspace{Computer: true}, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"screen_capture", "window_list", "window_control",
		"ui_inspect", "ui_invoke", "mouse_action", "keyboard_action",
		"clipboard_get", "clipboard_set", "open_local",
	} {
		tool, _ := reg.Get(name)
		out, _ := tool.Run(context.Background(), []byte(`{"action":"move","text":"x","keys":"a","window":1,"name":"n","target":"x"}`))
		if out != "operation denied: approval service unavailable" {
			t.Errorf("%s ran without approval: %q", name, out)
		}
	}
}
