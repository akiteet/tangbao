//go:build ade_measure

package acphost

import (
	"context"
	"encoding/json"
	"testing"
)

// Measures the actual installed catalog protocols without a prompt or user project.
func TestInstalledCapabilityProtocols(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(Deps{DataDir: dir})
	defer svc.Close()
	for _, tc := range []struct {
		id      string
		surface CapabilitySurface
	}{{"omp", ChatCapabilities}, {"codex", TerminalCapabilities}, {"claude-code", TerminalCapabilities}} {
		t.Run(tc.id, func(t *testing.T) {
			entry, ok := svc.resolveEngineForStart(tc.id)
			if !ok || !entry.Available {
				t.Skip("engine unavailable")
			}
			src := entry.CapabilitySource(tc.surface)
			var choices CapabilityChoices
			if err := svc.BrowseCapabilities(context.Background(), entry, dir, tc.surface, func(c CapabilityChoices) { choices = c }); err != nil {
				t.Fatal(err)
			}
			var cmds []json.RawMessage
			if len(choices.Commands) > 0 {
				if err := json.Unmarshal(choices.Commands, &cmds); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("protocol=%s models=%d modes=%d config=%d commands=%d models_with_reasoning=%d", src.Protocol, len(choices.Models), len(choices.Modes), len(choices.Options), len(cmds), len(choices.Reasoning))
		})
	}
}
