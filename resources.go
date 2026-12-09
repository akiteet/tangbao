package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"tangbao/internal/platform"
	"tangbao/internal/resources"
)

type CodeSkill = resources.CodeSkill
type CodePrompt = resources.CodePrompt
type CodeResourceSet = resources.CodeResourceSet

// EngineService provides host state, project-path, and resource helpers for main_nativeui.
type EngineService struct {
	state *StateService
}

func (s *EngineService) resolveProjectPath(project string) (string, error) {
	if project == "" {
		return "", errors.New("project path required")
	}
	if filepath.IsAbs(project) {
		abs, err := filepath.Abs(project)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Errorf("project directory unavailable: %w", err)
		}
		if !info.IsDir() {
			return "", errors.New("project path is not a directory")
		}
		return filepath.Clean(abs), nil
	}
	if s.state == nil {
		return "", errors.New("state service unavailable")
	}
	state, err := s.state.Load()
	if err != nil {
		return "", err
	}
	for _, item := range state.Projects {
		if item["id"] == project {
			path, _ := item["path"].(string)
			if path == "" {
				path, _ = item["root"].(string)
			}
			if path == "" {
				break
			}
			info, err := os.Stat(path)
			if err != nil || !info.IsDir() {
				return "", errors.New("project directory unavailable")
			}
			return filepath.Clean(path), nil
		}
	}
	return "", errors.New("project not found")
}

func (s *EngineService) restoreChoice() (string, string, string, error) {
	if s.state == nil {
		return "", "", "", nil
	}
	state, err := s.state.Load()
	if err != nil {
		return "", "", "", err
	}
	engineID, _ := state.Settings["engine"].(string)
	provider, _ := state.Settings["provider"].(string)
	model, _ := state.Settings["model"].(string)
	return engineID, provider, model, nil
}

func (s *EngineService) resourceService() *resources.Service {
 r := &resources.Service{ResolveProjectPath: s.resolveProjectPath}
 if s.state != nil {
  r.Dir = s.state.dir
  r.Settings = func() (map[string]any, error) { state, err := s.state.Load(); return state.Settings, err }
 }
 return r
}
func (s *EngineService) CodeResources(projectID string) (CodeResourceSet, error) { return s.resourceService().CodeResources(projectID) }
func (s *EngineService) ImportSkill(projectPath, scope, archivePath string) (CodeSkill, error) { return s.resourceService().ImportSkill(projectPath, scope, archivePath) }
func (s *EngineService) GetSkillContent(projectID, name string) (string, error) { return s.resourceService().GetSkillContent(projectID, name) }
func (s *EngineService) PickSkillArchive() (string, error) { return platform.PickSkillArchive() }
func frontmatter(data string) (map[string]string, string, error) { return resources.Frontmatter(data) }
func ensureCodeResourceDirectory(path string, mkdirAll func(string, os.FileMode) error) error { return resources.EnsureCodeResourceDirectory(path, mkdirAll) }
