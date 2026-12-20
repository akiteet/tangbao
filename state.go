package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"tangbao/internal/indexdb"
)

type State struct {
	Revision    uint64           `json:"revision"`
	Settings    map[string]any   `json:"settings"`
	Providers   []map[string]any `json:"providers"`
	Projects    []map[string]any `json:"projects"`
	Sessions    []map[string]any `json:"sessions"`
	PinnedOrder []string         `json:"pinnedOrder"`
	Layout      map[string]any   `json:"layout"`
	baseline    *State
}

var stateDirectoryLocks sync.Map

type StateService struct {
	dir     string
	index   *indexdb.DB
	history map[uint64]State
}

// ErrRevisionConflict is what Save fails with when the caller's revision
// is stale: another caller, possibly in another service of the same
// process, wrote state.json first. Callers that read, change one field
// and save retry after reloading.
var ErrRevisionConflict = errors.New("revision conflict")

func (s *StateService) load() (State, error) {
	if s.index != nil {
		return s.loadIndexed()
	}
	var state State
	b, err := os.ReadFile(filepath.Join(s.dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	err = json.Unmarshal(b, &state)
	return state, err
}
func (s *StateService) lock() func() {
	dir, err := filepath.Abs(s.dir)
	if err != nil {
		dir = s.dir
	}
	lock, _ := stateDirectoryLocks.LoadOrStore(filepath.Clean(dir), &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// cloneState keeps snapshots independent of caller mutations and JSON number types.
func cloneState(state State) State {
	b, _ := json.Marshal(state)
	var copy State
	_ = json.Unmarshal(b, &copy)
	return copy
}

func (s *StateService) remember(state State) {
	if s.history == nil {
		s.history = make(map[uint64]State)
	}
	s.history[state.Revision] = cloneState(state)
}
func removeRetiredEngineSettings(settings map[string]any) bool {
	changed := false
	for _, key := range []string{"native.code.hiddenEngines", "native.code.defaultUIMode", "native.code.engineModes"} {
		if _, ok := settings[key]; ok {
			delete(settings, key)
			changed = true
		}
	}
	return changed
}

// migrateLegacyCompanionSettings performs a one-time boundary migration moving
// native.ui.baoziOrder to native.ui.companionOrder when unset and deleting the
// legacy key.
func migrateLegacyCompanionSettings(settings map[string]any) bool {
	if settings == nil {
		return false
	}
	raw, ok := settings["native.ui.baoziOrder"]
	if !ok {
		return false
	}
	if _, exists := settings["native.ui.companionOrder"]; !exists {
		settings["native.ui.companionOrder"] = raw
	}
	delete(settings, "native.ui.baoziOrder")
	return true
}

func (s *StateService) Load() (State, error) {
	defer s.lock()()
	state, err := s.load()
	if err == nil {
		migrated := removeRetiredEngineSettings(state.Settings)
		if migrateLegacyCompanionSettings(state.Settings) {
			migrated = true
		}
		if migrated {
			state.Revision++
			if s.index != nil {
				err = s.saveIndexed(state)
			} else {
				var data []byte
				data, err = json.MarshalIndent(state, "", "  ")
				if err == nil {
					err = writeAtomic(s.dir, "state.json", data)
				}
			}
		}
	}
	if err == nil {
		s.remember(state)
		base := cloneState(state)
		state.baseline = &base
	}
	return state, err
}
func (s *StateService) Save(state State) (State, error)         { return s.save(state, false, false) }
func (s *StateService) saveSessions(state State) (State, error) { return s.save(state, false, true) }
func (s *StateService) saveProjects(state State) (State, error) { return s.save(state, true, false) }

func mergeStateKeys(current, incoming, base map[string]any, stale bool) (map[string]any, error) {
	result := make(map[string]any, len(current)+len(incoming))
	for k, v := range current {
		result[k] = v
	}
	for k, v := range incoming {
		prior, existed := base[k]
		if stale && existed && reflect.DeepEqual(v, prior) {
			continue
		}
		if stale && !reflect.DeepEqual(current[k], prior) && !reflect.DeepEqual(current[k], v) {
			return nil, fmt.Errorf("%w: key %s", ErrRevisionConflict, k)
		}
		result[k] = v
	}
	return result, nil
}
func (s *StateService) save(state State, projectsOwned, sessionsOwned bool) (State, error) {
	defer s.lock()()
	old, err := s.load()
	if err != nil {
		return State{}, err
	}
	base, ok := s.history[state.Revision]
	if state.baseline != nil {
		base, ok = *state.baseline, true
	}
	if !ok {
		if state.Revision != old.Revision {
			return State{}, fmt.Errorf("%w: unknown revision %d", ErrRevisionConflict, state.Revision)
		}
		base = cloneState(old)
	}
	// Normalize incoming values to the same JSON representation as disk snapshots.
	raw, err := json.Marshal(state)
	if err != nil {
		return State{}, err
	}
	var incoming State
	if err = json.Unmarshal(raw, &incoming); err != nil {
		return State{}, err
	}
	// Provider metadata is owned by ProviderService, not renderer snapshots.
	if state.baseline == nil && incoming.Settings != nil {
		delete(incoming.Settings, "providers")
	}
	stale := state.Revision != old.Revision
	settings, err := mergeStateKeys(old.Settings, incoming.Settings, base.Settings, stale)
	if err != nil {
		return State{}, err
	}
	layout, err := mergeStateKeys(old.Layout, incoming.Layout, base.Layout, stale)
	if err != nil {
		return State{}, err
	}
	next := old
	removeRetiredEngineSettings(settings)
	migrateLegacyCompanionSettings(settings)
	next.Settings, next.Layout = settings, layout
	// A Go caller receives an unexported baseline from Load; renderer JSON never does.
	// Explicit host collection writers and host read-modify-write calls own these fields.
	if state.baseline != nil || projectsOwned || sessionsOwned {
		if state.baseline != nil || projectsOwned {
			if stale && !reflect.DeepEqual(incoming.Projects, base.Projects) && !reflect.DeepEqual(old.Projects, base.Projects) {
				return State{}, fmt.Errorf("%w: projects", ErrRevisionConflict)
			}
			if !stale || !reflect.DeepEqual(incoming.Projects, base.Projects) {
				next.Projects = incoming.Projects
			}
		}
		if state.baseline != nil || sessionsOwned {
			if stale && !reflect.DeepEqual(incoming.Sessions, base.Sessions) && !reflect.DeepEqual(old.Sessions, base.Sessions) {
				return State{}, fmt.Errorf("%w: sessions", ErrRevisionConflict)
			}
			if !stale || !reflect.DeepEqual(incoming.Sessions, base.Sessions) {
				next.Sessions = incoming.Sessions
			}
		}
		if state.baseline != nil {
			if stale && !reflect.DeepEqual(incoming.Providers, base.Providers) && !reflect.DeepEqual(old.Providers, base.Providers) {
				return State{}, fmt.Errorf("%w: providers", ErrRevisionConflict)
			}
			if !stale || !reflect.DeepEqual(incoming.Providers, base.Providers) {
				next.Providers = incoming.Providers
			}
			if stale && !reflect.DeepEqual(incoming.PinnedOrder, base.PinnedOrder) && !reflect.DeepEqual(old.PinnedOrder, base.PinnedOrder) {
				return State{}, fmt.Errorf("%w: pinnedOrder", ErrRevisionConflict)
			}
			if !stale || !reflect.DeepEqual(incoming.PinnedOrder, base.PinnedOrder) {
				next.PinnedOrder = incoming.PinnedOrder
			}
		}
	}
	next.Revision = old.Revision + 1
	if s.index != nil {
		if err := s.saveIndexed(next); err != nil {
			return State{}, err
		}
	} else {
		b, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return State{}, err
		}
		if err := writeAtomic(s.dir, "state.json", b); err != nil {
			return State{}, err
		}
	}
	s.remember(old)
	s.remember(next)
	result := cloneState(next)
	result.baseline = &next
	return result, nil
}
func writeAtomic(dir, name string, b []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tangbao-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	for i := 0; i < 8; i++ {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
		if err == nil {
			return nil
		}
		time.Sleep(time.Duration(1<<i) * 10 * time.Millisecond)
	}
	return err
}
