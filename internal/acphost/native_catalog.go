package acphost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"tangbao/internal/winproc"
)

// Windows npm installs ship the actual app-server binary alongside the JS
// entry point. Stay within that installation so its version remains authoritative.
func codexCatalogExecutable(src CapabilitySource) CapabilitySource {
	if runtime.GOOS == "windows" && len(src.Args) == 1 && filepath.Base(src.Args[0]) == "codex.js" {
		platform := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
		arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
		path := filepath.Join(filepath.Dir(filepath.Dir(src.Args[0])), "node_modules", "@openai", "codex-win32-"+platform, "vendor", arch+"-pc-windows-msvc", "bin", "codex.exe")
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
			src.Command = path
			src.Args = nil
		}
	}
	src.Args = append(append([]string(nil), src.Args...), "app-server")
	return src
}

func probeClaudeCatalog(ctx context.Context, src CapabilitySource, cwd string, env []string) (CapabilityChoices, error) {
	args := append(append([]string(nil), src.Args...), "--print", "--verbose", "--input-format", "stream-json", "--output-format", "stream-json", "--no-session-persistence")
	cmd := exec.Command(src.Command, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), env...)
	winproc.Hide(cmd)
	cmd.Stdin = strings.NewReader("{\"type\":\"control_request\",\"request_id\":\"catalog\",\"request\":{\"subtype\":\"initialize\"}}\n")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := winproc.RunInProcessTree(ctx, cmd); err != nil {
		return CapabilityChoices{}, err
	}
	scan := bufio.NewScanner(&stdout)
	scan.Buffer(make([]byte, 4096), stdout.Len()+1)
	for scan.Scan() {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				Subtype string `json:"subtype"`
				ID      string `json:"request_id"`
				Error   string `json:"error"`
				Data    struct {
					Models []struct {
						Value                      string   `json:"value"`
						ID                         string   `json:"id"`
						DisplayName                string   `json:"displayName"`
						DisplayNameSnake           string   `json:"display_name"`
						Description                string   `json:"description"`
						SupportedEffortLevels      []string `json:"supportedEffortLevels"`
						SupportedEffortLevelsSnake []string `json:"supported_effort_levels"`
					} `json:"models"`
					Commands []struct {
						Name        string `json:"name"`
						Description string `json:"description,omitempty"`
					} `json:"commands"`
				} `json:"response"`
			} `json:"response"`
		}
		if err := json.Unmarshal(scan.Bytes(), &msg); err != nil {
			return CapabilityChoices{}, err
		}
		if msg.Type != "control_response" || msg.Response.ID != "catalog" {
			continue
		}
		if msg.Response.Subtype != "success" {
			return CapabilityChoices{}, fmt.Errorf("initialize: %s", msg.Response.Error)
		}
		data := msg.Response.Data
		if data.Models == nil {
			return CapabilityChoices{}, errors.New("initialize returned no models field")
		}
		choices := CapabilityChoices{Reasoning: make(map[string][]string)}
		for _, m := range data.Models {
			modelID := strings.TrimSpace(m.Value)
			if modelID == "" {
				modelID = strings.TrimSpace(m.ID)
			}
			if modelID == "" {
				return CapabilityChoices{}, errors.New("initialize returned an empty model identifier")
			}
			displayName := strings.TrimSpace(m.DisplayName)
			if displayName == "" {
				displayName = strings.TrimSpace(m.DisplayNameSnake)
			}
			choices.Models = append(choices.Models, ACPModel{ModelID: modelID, Name: displayName, Description: m.Description})
			rawEfforts := m.SupportedEffortLevels
			if len(rawEfforts) == 0 {
				rawEfforts = m.SupportedEffortLevelsSnake
			}
			if cleaned := cleanEffortSlice(rawEfforts); len(cleaned) > 0 {
				choices.Reasoning[modelID] = cleaned
			}
		}
		commands, err := json.Marshal(data.Commands)
		choices.Commands = commands
		return choices, err
	}
	if err := scan.Err(); err != nil {
		return CapabilityChoices{}, err
	}
	return CapabilityChoices{}, errors.New("Claude control stream ended before initialize response")
}
