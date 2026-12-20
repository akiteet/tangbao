package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"sync"
	"unicode/utf8"

	"tangbao/internal/events"
)

// ErrApprovalInvalidated marks a pending tool approval invalidated because
// the user sent updated instructions before the tool started executing.
var ErrApprovalInvalidated = errors.New("approval invalidated by user steering")

type TurnToolState struct {
	mu                  sync.RWMutex
	currentID           string
	currentInput        json.RawMessage
	approvalCancel      context.CancelCauseFunc
	EmitPermission      func(string, ToolApprovalPayload)
	ResolvePermission   func(events.ApprovalResolved)
	EmitOutput          func(string)
	EmitPlan            func([]TodoItem)
	EmitWidget          func(events.WidgetRef)
	PermissionMode      func() string
	PermissionRule      func(ToolApprovalPayload) (mode, rule string, err error)
	RememberPermission  func(ToolApprovalPayload) error
	PreparingPermission func()
	failed              bool
	generatedImages     int
}

// FileSnapshot is the pre-write content captured by a native session's tools.
type FileSnapshot struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Exists  bool   `json:"exists"`
	Binary  bool   `json:"binary,omitempty"`
}

// FileSnapshots belongs to one native tool registry and is never persisted.
type FileSnapshots struct {
	mu    sync.Mutex
	files map[string]FileSnapshot
}

func (s *FileSnapshots) Mutate(path, displayPath string, mutate func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.files[path]; ok {
		return mutate()
	}
	data, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := mutate(); err != nil {
		return err
	}
	if s.files == nil {
		s.files = make(map[string]FileSnapshot)
	}
	snapshot := FileSnapshot{Path: displayPath, Content: string(data), Exists: exists}
	if !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		snapshot.Binary = true
		snapshot.Content = base64.StdEncoding.EncodeToString(data)
	}
	s.files[path] = snapshot
	return nil
}

func (s *FileSnapshots) List() []FileSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]FileSnapshot, 0, len(s.files))
	for _, snapshot := range s.files {
		result = append(result, snapshot)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result
}

type FileSnapshotSource interface {
	FileSnapshots() []FileSnapshot
}

func (s *TurnToolState) SetCurrent(id string, input json.RawMessage) {
	s.mu.Lock()
	s.currentID, s.currentInput = id, input
	s.mu.Unlock()
}

func (s *TurnToolState) Current() (string, json.RawMessage) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentID, s.currentInput
}

type turnToolStateKey struct{}

func MarkToolFailure(ctx context.Context) {
	if state, ok := ctx.Value(turnToolStateKey{}).(*TurnToolState); ok {
		state.mu.Lock()
		state.failed = true
		state.mu.Unlock()
	}
}

type TodoItem struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

type ToolApprovalPayload struct {
	Tool        string `json:"tool"`
	Path        string `json:"path,omitempty"`
	Command     string `json:"command,omitempty"`
	Destination string `json:"destination,omitempty"`
	Recursive   bool   `json:"recursive,omitempty"`
}

func WithToolState(ctx context.Context, state *TurnToolState) context.Context {
	return context.WithValue(ctx, turnToolStateKey{}, state)
}
func ToolState(ctx context.Context) *TurnToolState {
	state, _ := ctx.Value(turnToolStateKey{}).(*TurnToolState)
	return state
}

// EmitWidget delivers an out-of-band widget attachment from a running tool
// to the active turn without altering the LLM tool return string.
func EmitWidget(ctx context.Context, ref events.WidgetRef) {
	if state := ToolState(ctx); state != nil && state.EmitWidget != nil {
		state.EmitWidget(ref)
	}
}

func (s *TurnToolState) ResetFailure() { s.mu.Lock(); s.failed = false; s.mu.Unlock() }
func (s *TurnToolState) Failed() bool  { s.mu.RLock(); defer s.mu.RUnlock(); return s.failed }

// RecordImageGeneration enforces a per-turn/session cap on paid image generation calls.
func (s *TurnToolState) RecordImageGeneration(limit int) error {
	if s == nil || limit <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generatedImages >= limit {
		return errors.New("image generation limit reached for this turn")
	}
	s.generatedImages++
	return nil
}

func (s *TurnToolState) SetApprovalCancel(cancel context.CancelCauseFunc) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.approvalCancel = cancel
	s.mu.Unlock()
}

func (s *TurnToolState) CancelPendingApproval(cause error) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	cancel := s.approvalCancel
	s.approvalCancel = nil
	s.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel(cause)
	return true
}
