package acphost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The v4 snapshot records two-layer discovery results only. Custom commands,
// overrides and their environment are resolved from their own configuration at read time.
const catalogFilename = "engine-catalog-v4.json"

func (s *Service) saveCatalog(engines []DetectedAgent) error {
	if s.deps.DataDir == "" {
		return nil
	}
	data, err := json.Marshal(engines)
	if err != nil {
		return err
	}
	return atomicWriteFileWithPattern(filepath.Join(s.deps.DataDir, catalogFilename), data, ".catalog-*.tmp")
}

func (s *Service) cachedCatalog() ([]EngineInfo, error) {
	if s.deps.DataDir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(s.deps.DataDir, catalogFilename))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []DetectedAgent
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("read engine catalog: %w", err)
	}
	seen := make(map[string]bool, len(records))
	entries := make([]EngineInfo, 0, len(records))
	for _, r := range records {
		if r.ID == "" || seen[r.ID] || (r.Available && r.Command == "" && r.TUICommand == "") {
			return nil, fmt.Errorf("invalid cached engine %q", r.ID)
		}
		seen[r.ID] = true
		entries = append(entries, engineFromDetection(r))
	}
	return entries, nil
}

// BrowseEngines publishes the last launch capabilities, individual discovery
// results, and finally the reconciled catalog. Call on a worker; callbacks are
// serialized and receive their own slice.
func (s *Service) BrowseEngines(force bool, publish func([]EngineInfo)) error {
	var cached []EngineInfo
	if !force {
		var err error
		cached, err = s.cachedCatalog()
		if err != nil {
			return err
		}
	}
	overrides := s.builtinOverridesMap()
	custom := s.customEngineEntries(false, false)
	preview := func(entries []EngineInfo) {
		list := make([]EngineInfo, 0, len(entries)+len(custom))
		for _, e := range entries {
			if ov, ok := overrides[e.ID]; ok {
				e = applyBuiltinOverrideToEntry(e, ov, false)
			}
			if !e.Enabled {
				continue
			}
			list = append(list, e)
		}
		list = append(list, custom...)
		if len(list) > 0 {
			publish(list)
		}
	}
	preview(nil) // Custom launchers are available before built-in detection.
	list, err := s.discoverList(force, false, cached, preview)
	if err != nil {
		return err
	}
	publish(list)
	return nil
}
