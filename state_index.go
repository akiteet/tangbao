
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"tangbao/internal/indexdb"
)

const stateMetadataKey = "state"

type stateMetadata struct {
	Revision uint64
	Layout map[string]any
	PinnedOrder []string
	ProviderOrder []string
	ProjectOrder []string
}

func (s *StateService) loadIndexed() (State, error) {
	ctx := context.Background()
	var result State
	settings, err := s.index.ListValues(ctx, indexdb.Settings)
	if err != nil { return result, err }
	var metadata stateMetadata
	if raw := settings[stateMetadataKey]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &metadata); err != nil { return result, err }
	}
	result.Revision, result.Layout, result.PinnedOrder = metadata.Revision, metadata.Layout, metadata.PinnedOrder
	result.Settings = make(map[string]any)
	for key, raw := range settings {
		if key, ok := strings.CutPrefix(key, "setting:"); ok {
			var value any
			if err := json.Unmarshal(raw, &value); err != nil { return result, err }
			result.Settings[key] = value
		}
	}
	result.Providers, err = s.loadIndexedList(ctx, indexdb.Providers, metadata.ProviderOrder)
	if err != nil { return result, err }
	result.Projects, err = s.loadIndexedList(ctx, indexdb.Projects, metadata.ProjectOrder)
	return result, err
}

func (s *StateService) loadIndexedList(ctx context.Context, collection indexdb.Collection, order []string) ([]map[string]any, error) {
	values, err := s.index.ListValues(ctx, collection)
	if err != nil { return nil, err }
	var list []map[string]any
	for _, key := range order {
		raw, ok := values[key]
		if !ok { return nil, fmt.Errorf("missing %s value %q", collection, key) }
		var item map[string]any
		if err := json.Unmarshal(raw, &item); err != nil { return nil, err }
		list = append(list, item)
	}
	return list, nil
}

func (s *StateService) saveIndexed(state State) error {
	providers, providerOrder, err := indexedList(state.Providers, "id")
	if err != nil { return err }
	projects, projectOrder, err := indexedList(state.Projects, "path")
	if err != nil { return err }
	metadata, err := json.Marshal(stateMetadata{
		Revision: state.Revision, Layout: state.Layout, PinnedOrder: state.PinnedOrder,
		ProviderOrder: providerOrder, ProjectOrder: projectOrder,
	})
	if err != nil { return err }
	settings := map[string]json.RawMessage{stateMetadataKey: metadata}
	for key, value := range state.Settings {
		raw, err := json.Marshal(value)
		if err != nil { return err }
		settings["setting:"+key] = raw
	}
	return s.index.ReplaceValues(context.Background(), map[indexdb.Collection]map[string]json.RawMessage{
		indexdb.Settings: settings, indexdb.Providers: providers, indexdb.Projects: projects,
	})
}

func indexedList(list []map[string]any, field string) (map[string]json.RawMessage, []string, error) {
	values := make(map[string]json.RawMessage, len(list))
	order := make([]string, 0, len(list))
	for i, item := range list {
		id, _ := item[field].(string)
		key := "id:" + id
		if _, exists := values[key]; exists || id == "" {
			key = "position:" + strconv.Itoa(i)
		}
		raw, err := json.Marshal(item)
		if err != nil { return nil, nil, err }
		values[key] = raw
		order = append(order, key)
	}
	return values, order, nil
}
