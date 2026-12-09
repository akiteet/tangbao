package resources

import (
 "errors"
 "os"
 "path/filepath"
)

type AgentMDInfo struct {
 Path string `json:"path"`
 Content string `json:"content"`
 Exists bool `json:"exists"`
}

func ReadGlobalAgentMD(dir string) (AgentMDInfo, error) {
 info := AgentMDInfo{Path: filepath.Join(dir, "AGENT.md")}
 data, err := os.ReadFile(info.Path)
 if errors.Is(err, os.ErrNotExist) { return info, nil }
 if err != nil { return info, err }
 info.Content, info.Exists = string(data), true
 return info, nil
}
func SaveGlobalAgentMD(dir, content string, writeAtomic func(string, string, []byte) error) error {
 return writeAtomic(dir, "AGENT.md", []byte(content))
}
func GlobalAgentInstructions(dir string, settings func() (map[string]any, error), writeAtomic func(string, string, []byte) error) (string, error) {
 info, err := ReadGlobalAgentMD(dir)
 if err != nil || info.Exists { return info.Content, err }
 values, err := settings()
 if err != nil { return "", err }
 legacy, _ := values["codeAgentInstructions"].(string)
 if legacy != "" {
  if err := SaveGlobalAgentMD(dir, legacy, writeAtomic); err != nil { return "", err }
 }
 return legacy, nil
}
