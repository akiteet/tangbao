package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
)

type Tool interface {
	Name() string
	Description() string
	Schema() json.RawMessage
	Run(ctx context.Context, input json.RawMessage) (string, error)
}

type Spec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"parameters"`
}

// Registry supports concurrent registration and lookups.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

func (r *Registry) Register(tool Tool) error {
	if tool == nil || tool.Name() == "" || !json.Valid(tool.Schema()) {
		return fmt.Errorf("invalid tool specification")
	}
	name := tool.Name()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tools == nil {
		r.tools = make(map[string]Tool)
	}
	if _, ok := r.tools[name]; ok {
		return fmt.Errorf("tool %q already registered", name)
	}
	r.tools[name] = tool
	return nil
}
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}
func (r *Registry) List() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Tool, 0, len(names))
	for _, name := range names {
		out = append(out, r.tools[name])
	}
	return out
}
// Specs returns all registered tool specifications in deterministic ascending
// order by Spec.Name so provider prompt prefixes stay stable for KV caching.
func (r *Registry) Specs() []Spec {
	tools := r.List()
	out := make([]Spec, 0, len(tools))
	for _, t := range tools {
		out = append(out, Spec{Name: t.Name(), Description: t.Description(), Schema: append(json.RawMessage(nil), t.Schema()...)})
	}
	return out
}
