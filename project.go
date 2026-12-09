package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/egoist/mygo"
)

type Project struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

type ProjectEvent struct {
	Type    string  `json:"type"`
	Project Project `json:"project"`
}

type ProjectService struct {
	state   *StateService
	mu      sync.Mutex
	current Project
}

func NewProjectService(state *StateService) *ProjectService {
	s := &ProjectService{state: state}
	if snapshot, err := state.Load(); err == nil && snapshot.Settings != nil {
		if path, ok := snapshot.Settings["currentProjectPath"].(string); ok && path != "" {
			if project, err := s.projectAt(path); err == nil {
				s.current = project
			}
		}
	}
	return s
}

func (s *ProjectService) projectAt(path string) (Project, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Project{}, err
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		return Project{}, err
	}
	if !info.IsDir() {
		return Project{}, errors.New("project path is not a directory")
	}
	return Project{Path: abs, Name: filepath.Base(abs)}, nil
}

// PickProjectDir returns a selection. Its caller owns project persistence.
func (s *ProjectService) PickProjectDir() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择项目文件夹", Directory: true})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// PickFiles opens the native multi-file chooser. Cancellation returns an empty
// list. The selection is not persisted; it is attached to the current prompt.
func (s *ProjectService) PickFiles() ([]string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "添加附件", Multiple: true})
	if err != nil {
		return nil, err
	}
	if paths == nil {
		return []string{}, nil
	}
	return paths, nil
}

func (s *ProjectService) Open(path string) (Project, error) {
	if path == "" {
		return Project{}, errors.New("project path required")
	}
	project, err := s.projectAt(path)
	if err != nil {
		return Project{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.state.Load()
	if err != nil {
		return Project{}, err
	}
	found := false
	for i, raw := range state.Projects {
		if raw["path"] == project.Path {
			state.Projects[i] = map[string]any{"path": project.Path, "name": project.Name}
			found = true
			break
		}
	}
	if !found {
		state.Projects = append(state.Projects, map[string]any{"path": project.Path, "name": project.Name})
	}
	if state.Settings == nil {
		state.Settings = make(map[string]any)
	}
	state.Settings["currentProjectPath"] = project.Path
	if _, err = s.state.Save(state); err != nil {
		return Project{}, err
	}
	s.current = project
	return project, nil
}

// Clear explicitly removes all saved projects and the current selection, not
// the project directories. It returns the number of removed project entries.
func (s *ProjectService) Clear() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.state.Load()
	if err != nil {
		return 0, err
	}
	count := len(state.Projects)
	state.Projects = []map[string]any{}
	if state.Settings == nil {
		state.Settings = make(map[string]any)
	}
	// An explicit empty value bypasses omitted-key preservation in State.Save.
	state.Settings["currentProjectPath"] = ""
	if _, err := s.state.saveProjects(state); err != nil {
		return 0, err
	}
	s.current = Project{}
	return count, nil
}

func (s *ProjectService) List() ([]Project, error) {
	state, err := s.state.Load()
	if err != nil {
		return nil, err
	}
	out := make([]Project, 0, len(state.Projects))
	for _, raw := range state.Projects {
		path, _ := raw["path"].(string)
		name, _ := raw["name"].(string)
		if path != "" {
			if name == "" {
				name = filepath.Base(path)
			}
			out = append(out, Project{Path: path, Name: name})
		}
	}
	return out, nil
}

func (s *ProjectService) Current() Project { s.mu.Lock(); defer s.mu.Unlock(); return s.current }
