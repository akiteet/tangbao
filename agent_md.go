package main

import "tangbao/internal/resources"

type AgentMDInfo = resources.AgentMDInfo
func (s *StateService) ReadGlobalAgentMD() (AgentMDInfo, error) {
 defer s.lock()()
 return resources.ReadGlobalAgentMD(s.dir)
}
func (s *StateService) SaveGlobalAgentMD(content string) error {
 defer s.lock()()
 return resources.SaveGlobalAgentMD(s.dir, content, writeAtomic)
}
func (s *StateService) globalAgentInstructions() (string, error) {
 defer s.lock()()
 return resources.GlobalAgentInstructions(s.dir, func() (map[string]any, error) { state, err := s.load(); return state.Settings, err }, writeAtomic)
}
