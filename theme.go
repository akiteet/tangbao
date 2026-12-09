package main

import (
	"errors"
	"fmt"
	"sync"

	"github.com/egoist/mygo"
)

// ThemeService keeps the native appearance and both persisted theme fields in sync.
type ThemeService struct {
	state *StateService
	mu    sync.Mutex
	apply func(mygo.ThemeSource)
}

func persistedTheme(state State) mygo.ThemeSource {
	for _, fields := range []map[string]any{state.Settings, state.Layout} {
		if mode, ok := fields["theme"].(string); ok {
			switch mygo.ThemeSource(mode) {
			case mygo.ThemeLight, mygo.ThemeDark, mygo.ThemeSystem:
				return mygo.ThemeSource(mode)
			}
		}
	}
	return mygo.ThemeSystem
}

// SetMode persists before applying, so a failed write never changes the shell.
func (s *ThemeService) SetMode(mode string) (uint64, error) {
	source := mygo.ThemeSource(mode)
	if source != mygo.ThemeLight && source != mygo.ThemeDark && source != mygo.ThemeSystem {
		return 0, fmt.Errorf("invalid theme mode: %q", mode)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		state, err := s.state.Load()
		if err != nil {
			return 0, err
		}
		if state.Settings == nil {
			state.Settings = make(map[string]any)
		}
		if state.Layout == nil {
			state.Layout = make(map[string]any)
		}
		state.Settings["theme"] = mode
		state.Layout["theme"] = mode
		state, err = s.state.Save(state)
		if errors.Is(err, ErrRevisionConflict) {
			continue
		}
		if err != nil {
			return 0, err
		}
		s.apply(source)
		return state.Revision, nil
	}
}
