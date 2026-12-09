package acphost

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"tangbao/acp"
	"testing"
	"time"
)

func TestACPConfigHelper(t *testing.T) {
	if os.Getenv("TANGBAO_CONFIG_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage                             `json:"id"`
			Method string                                      `json:"method"`
			Params struct{ SessionID, ConfigID, Value string } `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(2)
		}
		if request.Method != "session/set_config_option" || request.Params.SessionID != "s" || request.Params.ConfigID != "model" || request.Params.Value != "b" {
			os.Exit(3)
		}
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"a","options":[]}]}}}`)
		fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"b","options":[{"group":"Group","options":[{"value":"b","name":"B"}]}]}]}}`+"\n", request.ID)
	}
	os.Exit(0)
}

func TestACPConfigOptionsLifecycle(t *testing.T) {
	session := &acpSession{session: "s"}
	initial := json.RawMessage(`{"configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"a","options":[{"value":"a","name":"A"}]}]}`)
	if !session.applyConfigOptions(initial) || len(session.getConfigOptions()) != 1 {
		t.Fatal("initial options not retained")
	}
	if session.applyConfigOptions(json.RawMessage(`{}`)) || session.applyConfigOptions(json.RawMessage(`{"configOptions":{}}`)) {
		t.Fatal("missing or invalid options replaced state")
	}
	if session.applyConfigUpdate(json.RawMessage(`{"sessionId":"other","update":{"sessionUpdate":"config_option_update","configOptions":[]}}`)) {
		t.Fatal("accepted another session's update")
	}
	if !session.applyConfigUpdate(json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[]}}`)) || len(session.getConfigOptions()) != 0 {
		t.Fatal("empty update not applied")
	}
}

func TestACPConfigUpdateEmitsFrame(t *testing.T) {
	service := newTestService(testDeps())
	session := &acpSession{session: "s"}
	var frames []AgentUpdateFrame
	service.Sink = wire.Sink(func(frame AgentUpdateFrame) error { frames = append(frames, frame); return nil })
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"b","options":[]}]}}`)}, nil)
	if len(frames) != 2 || frames[0].Type != "config_options" || frames[1].Type != "acp_models" {
		t.Fatalf("missing configuration frame: %+v", frames)
	}
	options, ok := frames[0].Options.([]ACPConfigOption)
	if !ok || len(options) != 1 || options[0].CurrentValue != "b" {
		t.Fatalf("unexpected configuration frame: %+v", frames[0])
	}
}

func TestACPModelConfigNotifications(t *testing.T) {
	service := newTestService(testDeps())
	session := &acpSession{session: "s", models: &ACPModels{CurrentModelID: "a", AvailableModels: []ACPModel{{ModelID: "a", Name: "A"}}, CanSetModel: true}}
	service.sessions["tab"] = session
	session.applyConfigOptions(json.RawMessage(`{"configOptions":[{"id":"model","category":"model","type":"select","currentValue":"a"}]}`))
	var frames []AgentUpdateFrame
	service.Sink = wire.Sink(func(frame AgentUpdateFrame) error { frames = append(frames, frame); return nil })
	// A custom set_model result must survive repeated, unchanged config values.
	session.models.CurrentModelID = "fable"
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","category":"model","type":"select","currentValue":"a"},{"id":"effort","type":"select","currentValue":"high"}]}}`)}, nil)
	if got := session.getModels().CurrentModelID; got != "fable" {
		t.Fatalf("custom model overwritten: %q", got)
	}
	if len(frames) != 1 || frames[0].Type != "config_options" {
		t.Fatalf("unchanged model frames: %+v", frames)
	}
	frames = nil
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"config_options_update","configOptions":[{"id":"model","category":"model","type":"select","currentValue":"b"}]}}`)}, nil)
	metadata, _, err := service.SessionCapabilities("tab")
	if err != nil || metadata.Models == nil || metadata.Models.CurrentModelID != "b" {
		t.Fatalf("model metadata: %+v, %v", metadata, err)
	}
	if len(frames) != 2 || frames[1].Type != "acp_models" {
		t.Fatalf("missing model frame: %+v", frames)
	}
	models, ok := frames[1].Options.(*ACPModels)
	if !ok || models.CurrentModelID != "b" {
		t.Fatalf("model frame: %+v", frames[1])
	}
}

func TestACPConfigOptionsPopulateModelsWhenNil(t *testing.T) {
	session := &acpSession{session: "claude-s"}
	initial := json.RawMessage(`{"configOptions":[{"id":"model","category":"model","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"},{"value":"opus","name":"Opus"}]}]}`)
	if !session.applyConfigOptions(initial) {
		t.Fatal("expected initial configOptions to apply")
	}
	models := session.getModels()
	if models == nil || models.CurrentModelID != "default" || len(models.AvailableModels) != 2 || models.AvailableModels[1].ModelID != "opus" {
		t.Fatalf("expected models populated from configOptions, got %+v", models)
	}
	if !session.applyConfigUpdate(json.RawMessage(`{"sessionId":"claude-s","update":{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","category":"model","type":"select","currentValue":"opus","options":[{"value":"default","name":"Default"},{"value":"opus","name":"Opus"}]}]}}`)) {
		t.Fatal("expected model update via configOptions to return changed=true")
	}
	if got := session.getModels().CurrentModelID; got != "opus" {
		t.Fatalf("expected CurrentModelID opus after config update, got %q", got)
	}
}

func TestACPMetadataSnapshots(t *testing.T) {
	service := newTestService(testDeps())
	session := &acpSession{session: "s", client: &acp.Client{}}
	service.sessions["tab"] = session
	if !session.applyModels(json.RawMessage(`{"models":{"currentModelId":"a","availableModels":[{"modelId":"a","name":"A"}]}}`)) {
		t.Fatal("models not applied")
	}
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"other","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"wrong"}]}}`)}, nil)
	metadata, _, err := service.SessionCapabilities("tab")
	if err != nil || metadata.Models == nil || metadata.Models.CurrentModelID != "a" || string(metadata.AvailableCommands) != `[]` {
		t.Fatalf("initial metadata: %+v, %v", metadata, err)
	}
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review","description":"Review","input":{"hint":"path"}}]}}`)}, nil)
	// Snapshot retrieval must not wait for the lock held by an active Send.
	session.sendMu.Lock()
	metadata, _, err = service.SessionCapabilities("tab")
	session.sendMu.Unlock()
	if err != nil || string(metadata.AvailableCommands) != `[{"name":"review","description":"Review","input":{"hint":"path"}}]` {
		t.Fatalf("updated metadata: %+v, %v", metadata, err)
	}
	metadata.Models.AvailableModels[0].Name = "changed"
	metadata.AvailableCommands[0] = 'x'
	again, _, err := service.SessionCapabilities("tab")
	if err != nil || again.Models.AvailableModels[0].Name != "A" || again.AvailableCommands[0] != '[' {
		t.Fatalf("snapshot leaked mutable state: %+v, %v", again, err)
	}
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}`)}, nil)
	metadata, _, err = service.SessionCapabilities("tab")
	if err != nil || string(metadata.AvailableCommands) != `[]` {
		t.Fatalf("empty commands not applied: %+v, %v", metadata, err)
	}
}

func TestACPSetConfigOption(t *testing.T) {
	t.Setenv("TANGBAO_CONFIG_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acp.New(exe, []string{"-test.run=^TestACPConfigHelper$"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session := &acpSession{session: "s", client: client}
	session.applyConfigOptions(json.RawMessage(`{"configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"a","options":[{"value":"b","name":"B"}]}]}`))
	service := newTestService(testDeps())
	service.sessions["key"] = session
	service.tabs["tab"] = &acpTab{key: "key"}
	options, err := service.SetConfigOption("tab", "model", "b")
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].CurrentValue != "b" || string(options[0].Options) != `[{"group":"Group","options":[{"value":"b","name":"B"}]}]` {
		t.Fatalf("unexpected options: %+v", options)
	}
	_, got, err := service.SessionCapabilities("tab")
	if err != nil || len(got) != 1 || got[0].CurrentValue != "b" {
		t.Fatalf("get: %+v, %v", got, err)
	}
	got[0].Options[0] = 'x'
	if service.sessions["key"].getConfigOptions()[0].Options[0] == 'x' {
		t.Fatal("options leaked mutable storage")
	}
	if _, err := service.SetConfigOption("tab", "unknown", "b"); err == nil {
		t.Fatal("accepted unknown option")
	}
}

func TestACPConfigUnavailable(t *testing.T) {
	service := newTestService(testDeps())
	service.sessions["unavailable"] = &acpSession{}
	_, options, err := service.SessionCapabilities("unavailable")
	if err != nil || options == nil || len(options) != 0 {
		t.Fatalf("expected empty options: %v %v", options, err)
	}
	if _, err := service.SetConfigOption("unavailable", "model", "x"); err == nil {
		t.Fatal("accepted unsupported configuration")
	}
}

// This helper models the ACP adapter's session/new response and notifications,
// without issuing a prompt or contacting a model provider.
func TestACPStartupHelper(t *testing.T) {
	if os.Getenv("TANGBAO_STARTUP_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				ModelID   string `json:"modelId"`
				ModeID    string `json:"modeId"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(2)
		}
		if request.Method == "initialize" {
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}`+"\n", request.ID)
			continue
		}
		if request.Method == "session/close" || request.Method == "session/cancel" {
			continue
		}
		if request.Method == "session/set_mode" {
			if request.Params.SessionID != "s" {
				os.Exit(4)
			}
			if request.Params.ModeID == "plan" || request.Params.ModeID == "unsupported" {
				fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"current_mode_update","currentModeId":"plan"}}}`)
				code := -32000
				if request.Params.ModeID == "unsupported" {
					code = -32601
				}
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":"mode rejected"}}`+"\n", request.ID, code)
				continue
			}
			if request.Params.ModeID != "acceptEdits" {
				os.Exit(4)
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", request.ID)
			continue
		}
		if request.Method == "session/set_model" {
			if request.Params.SessionID != "s" || (request.Params.ModelID != "a" && request.Params.ModelID != "fable") {
				os.Exit(5)
			}
			fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"late","description":"Late command"}]}}}`)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", request.ID)
			continue
		}
		if request.Method != "session/new" {
			os.Exit(2)
		}
		for range 80 {
			fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review","description":"Review changes","input":{"hint":"path"}}]}}}`)
		}
		fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"s","models":{"currentModelId":"a","availableModels":[{"modelId":"a","name":"Model A"},{"modelId":"b","name":"Model B"}]},"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default","description":"Ask"},{"id":"acceptEdits","name":"Accept edits"},{"id":"plan","name":"Plan"},{"id":"unsupported","name":"Unsupported"}]}}}`+"\n", request.ID)
	}
	os.Exit(0)
}

func newACPStartupSession(t *testing.T) (*Service, *acpSession) {
	t.Helper()
	t.Setenv("TANGBAO_STARTUP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := EngineInfo{ID: "startup-test", Command: exe, Args: []string{"-test.run=^TestACPStartupHelper$"}, Kind: "acp", Available: true}
	cwd := t.TempDir()
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })
	if _, err := service.start(cwd, entry.ID, "", "", "", "tab", nil); err != nil {
		t.Fatal(err)
	}
	return service, service.sessions["tab"]
}

func TestACPStartupMetadataWithoutConfigOptions(t *testing.T) {
	service, session := newACPStartupSession(t)
	metadata, _, err := service.SessionCapabilities("tab")
	if err != nil || metadata.Models == nil || !metadata.Models.CanSetModel || metadata.Models.CurrentModelID != "a" || len(metadata.Models.AvailableModels) != 2 || metadata.Models.AvailableModels[0].ModelID != "a" || metadata.Models.AvailableModels[1].ModelID != "b" {
		t.Fatalf("startup model metadata: %+v, %v", metadata, err)
	}
	var commands []struct {
		Name  string `json:"name"`
		Input struct {
			Hint string `json:"hint"`
		} `json:"input"`
	}
	if err := json.Unmarshal(metadata.AvailableCommands, &commands); err != nil || len(commands) != 1 || commands[0].Name != "review" || commands[0].Input.Hint != "path" {
		t.Fatalf("startup commands: %s, %v", metadata.AvailableCommands, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := session.client.SetModel(ctx, "s", "a"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		metadata, _, err = service.SessionCapabilities("tab")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(metadata.AvailableCommands, &commands); err != nil {
			t.Fatal(err)
		}
		if len(commands) == 1 && commands[0].Name == "late" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("late idle update not reflected: %+v", metadata)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestACPCustomModelAndMode(t *testing.T) {
	t.Setenv("TANGBAO_STARTUP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acp.New(exe, []string{"-test.run=^TestACPStartupHelper$"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session := &acpSession{client: client, session: "s", canSetModel: true}
	session.applyModels(json.RawMessage(`{"models":{"currentModelId":"a","availableModels":[{"modelId":"a","name":"A"}]}}`))
	session.applyModes(json.RawMessage(`{"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"acceptEdits","name":"Accept edits"}]}}`))
	service := newTestService(testDeps())
	service.sessions["tab"] = session
	if _, err := service.SetConfigOption("tab", "__acp_model", "fable"); err == nil {
		t.Fatal("unadvertised model accepted")
	}
	options, err := service.SetConfigOption("tab", "__acp_mode", "acceptEdits")
	if err != nil || len(options) != 1 || options[0].CurrentValue != "acceptEdits" {
		t.Fatalf("mode: %+v, %v", options, err)
	}
	if _, err := service.SetConfigOption("tab", "__acp_mode", "bypassPermissions"); err == nil {
		t.Fatal("accepted unadvertised mode")
	}
}

func TestACPModeNotification(t *testing.T) {
	session := &acpSession{session: "s"}
	session.applyModes(json.RawMessage(`{"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"acceptEdits","name":"Accept edits"}]}}`))
	if session.applyModeUpdate(json.RawMessage(`{"sessionId":"other","update":{"sessionUpdate":"current_mode_update","currentModeId":"acceptEdits"}}`)) {
		t.Fatal("accepted update from another session")
	}
	if !session.applyModeUpdate(json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"current_mode_update","currentModeId":"acceptEdits"}}`)) {
		t.Fatal("mode update ignored")
	}
	if got := session.getConfigOptions()[0].CurrentValue; got != "acceptEdits" {
		t.Fatalf("mode = %q", got)
	}
}

func TestACPModesStartupAndRollback(t *testing.T) {
	service, session := newACPStartupSession(t)
	var framesMu sync.Mutex
	var frames []AgentUpdateFrame
	session.emitter.SetSink(wire.Sink(func(frame AgentUpdateFrame) error {
		framesMu.Lock()
		defer framesMu.Unlock()
		frames = append(frames, frame)
		return nil
	}))
	modes := session.getModes()
	if modes == nil || !modes.CanSetMode || modes.CurrentModeID != "default" || len(modes.AvailableModes) != 4 || modes.AvailableModes[0].Description != "Ask" {
		t.Fatalf("parsed modes: %+v", modes)
	}
	modes.AvailableModes[0].Name = "changed"
	metadata, _, err := service.SessionCapabilities("tab")
	if err != nil || metadata.Modes == nil || metadata.Modes.AvailableModes[0].Name != "Default" {
		t.Fatalf("metadata snapshot: %+v, %v", metadata, err)
	}
	if _, err := service.SetConfigOption("tab", "__acp_mode", "acceptEdits"); err != nil {
		t.Fatal(err)
	}
	if got := session.getModes().CurrentModeID; got != "acceptEdits" {
		t.Fatalf("successful mode = %q", got)
	}
	if _, err := service.SetConfigOption("tab", "__acp_mode", "plan"); err == nil {
		t.Fatal("expected rejected mode")
	}
	if got := session.getModes(); got.CurrentModeID != "acceptEdits" || !got.CanSetMode {
		t.Fatalf("failed change not rolled back: %+v", got)
	}
	if _, err := service.SetConfigOption("tab", "__acp_mode", "unsupported"); err == nil {
		t.Fatal("expected unsupported mode")
	}
	if got := session.getModes(); got.CurrentModeID != "acceptEdits" || got.CanSetMode {
		t.Fatalf("unsupported change not rolled back: %+v", got)
	}
	framesMu.Lock()
	defer framesMu.Unlock()
	if len(frames) == 0 {
		t.Fatal("missing rollback frame")
	}
	last := frames[len(frames)-1]
	frameModes, ok := last.Options.(*ACPModes)
	if last.Type != "acp_modes" || !ok || frameModes.CurrentModeID != "acceptEdits" || frameModes.CanSetMode {
		t.Fatalf("rollback frame: %+v", last)
	}
}

func TestACPModesNotificationFrame(t *testing.T) {
	service := newTestService(testDeps())
	session := &acpSession{session: "s", client: &acp.Client{}}
	var frames []AgentUpdateFrame
	session.emitter.SetSink(wire.Sink(func(frame AgentUpdateFrame) error { frames = append(frames, frame); return nil }))
	session.applyModes(json.RawMessage(`{"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"plan","name":"Plan"}]}}`))
	service.emitUpdate(session, acp.Notification{Method: "session/update", Params: json.RawMessage(`{"sessionId":"s","update":{"sessionUpdate":"current_mode_update","currentModeId":"plan"}}`)}, nil)
	if len(frames) < 1 || frames[0].Type != "acp_modes" {
		t.Fatalf("missing mode frame: %+v", frames)
	}
	frame, err := json.Marshal(frames[0])
	if err != nil || string(frame) != `{"type":"acp_modes","options":{"currentModeId":"plan","availableModes":[{"id":"default","name":"Default"},{"id":"plan","name":"Plan"}],"canSetMode":true}}` {
		t.Fatalf("mode frame: %s, %v", frame, err)
	}
}

func TestACPCodexModelSwitchHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_CODEX_MODEL_HELPER")
	if mode == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	currentModel := "gpt-6.2-astra"
	currentEffort := "medium"
	configOptsJSON := func() string {
		return fmt.Sprintf(`[{"id":"model","name":"Model","category":"model","type":"select","currentValue":%q,"options":[{"value":"gpt-6.2-sol","name":"6.2 Sol"},{"value":"gpt-6.2-astra","name":"6.2 Astra"}]},{"id":"reasoning_effort","name":"Reasoning effort","category":"thought_level","type":"select","currentValue":%q,"options":[{"value":"low","name":"Low"},{"value":"medium","name":"Medium"},{"value":"high","name":"High"}]}]`, currentModel, currentEffort)
	}
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				ConfigID  string `json:"configId"`
				Value     string `json:"value"`
				ModelID   string `json:"modelId"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		switch req.Method {
		case "initialize":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}`+"\n", req.ID)
		case "session/cancel", "session/close":
		case "session/new":
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"codex-s","models":{"currentModelId":"gpt-6.2-astra[medium]","availableModels":[{"modelId":"gpt-6.2-sol[low]","name":"6.2 Sol (low)"},{"modelId":"gpt-6.2-sol[medium]","name":"6.2 Sol (medium)"},{"modelId":"gpt-6.2-sol[high]","name":"6.2 Sol (high)"},{"modelId":"gpt-6.2-astra[medium]","name":"6.2 Astra (medium)"}]},"configOptions":%s}}`+"\n", req.ID, configOptsJSON())
		case "session/set_config_option":
			if req.Params.ConfigID == "model" {
				if req.Params.Value != "gpt-6.2-sol" && req.Params.Value != "gpt-6.2-astra" {
					fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params"}}`+"\n", req.ID)
					continue
				}
				currentModel = req.Params.Value
			} else if req.Params.ConfigID == "reasoning_effort" {
				if req.Params.Value != "low" && req.Params.Value != "medium" && req.Params.Value != "high" {
					fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params"}}`+"\n", req.ID)
					continue
				}
				currentEffort = req.Params.Value
			} else {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params"}}`+"\n", req.ID)
				continue
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"configOptions":%s}}`+"\n", req.ID, configOptsJSON())
		case "session/set_model":
			if mode == "no-set-model" {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"Method not found"}}`+"\n", req.ID)
				continue
			}
			base, effort, ok := splitModelEffort(req.Params.ModelID)
			if !ok {
				base = req.Params.ModelID
			}
			if base != "gpt-6.2-sol" && base != "gpt-6.2-astra" {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params"}}`+"\n", req.ID)
				continue
			}
			currentModel = base
			if effort != "" {
				currentEffort = effort
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"codex-s","update":{"sessionUpdate":"config_option_update","configOptions":%s}}}`+"\n", configOptsJSON())
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", req.ID)
		default:
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"unsupported"}}`+"\n", req.ID)
		}
	}
	os.Exit(0)
}

func TestCodexModelSwitchWithEffortSuffix(t *testing.T) {
	t.Setenv("TANGBAO_CODEX_MODEL_HELPER", "codex")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	entry := EngineInfo{ID: "codex-model-test", Command: exe, Args: []string{"-test.run=^TestACPCodexModelSwitchHelper$"}, Kind: "acp", Available: true}
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })
	if _, err := service.start(cwd, entry.ID, "", "", "", "tab", nil); err != nil {
		t.Fatal(err)
	}

	// Switching via "model" configID with codex's combined "model[effort]" ID must
	// route cleanly through session/set_model without triggering -32602.
	opts, err := service.SetConfigOption("tab", "model", "gpt-6.2-sol[high]")
	if err != nil {
		t.Fatalf("SetConfigOption(model, gpt-6.2-sol[high]) failed: %v", err)
	}
	meta, _, err := service.SessionCapabilities("tab")
	if err != nil || meta.Models == nil || meta.Models.CurrentModelID != "gpt-6.2-sol[high]" {
		t.Fatalf("expected CurrentModelID gpt-6.2-sol[high], got %+v (%v)", meta.Models, err)
	}
	var gotModel, gotEffort string
	for _, opt := range opts {
		if opt.ID == "model" {
			gotModel = opt.CurrentValue
		}
		if opt.ID == "reasoning_effort" {
			gotEffort = opt.CurrentValue
		}
	}
	if gotModel != "gpt-6.2-sol" || gotEffort != "high" {
		t.Fatalf("expected configOptions model=gpt-6.2-sol effort=high, got model=%q effort=%q", gotModel, gotEffort)
	}

	// Switching via base model ID directly must still use session/set_config_option.
	opts, err = service.SetConfigOption("tab", "model", "gpt-6.2-astra")
	if err != nil {
		t.Fatalf("SetConfigOption(model, gpt-6.2-astra) failed: %v", err)
	}
	if len(opts) < 1 || opts[0].CurrentValue != "gpt-6.2-astra" {
		t.Fatalf("expected model gpt-6.2-astra, got %+v", opts)
	}
}

func TestModelSwitchReturnsUnsupportedMethod(t *testing.T) {
	t.Setenv("TANGBAO_CODEX_MODEL_HELPER", "no-set-model")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	entry := EngineInfo{ID: "codex-fallback-test", Command: exe, Args: []string{"-test.run=^TestACPCodexModelSwitchHelper$"}, Kind: "acp", Available: true}
	service := newTestService(testDeps())
	service.registry = []EngineInfo{entry}
	service.detectedAt = time.Now()
	t.Cleanup(func() { _, _ = service.StopAll(entry.ID); _ = service.Close() })
	if _, err := service.start(cwd, entry.ID, "", "", "", "tab", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := service.SetConfigOption("tab", "model", "gpt-6.2-sol[low]"); err == nil {
		t.Fatal("unsupported set_model should return its protocol error")
	}
}

func TestModelSwitchRejectsUnadvertisedChoice(t *testing.T) {
	t.Setenv("TANGBAO_CODEX_MODEL_HELPER", "codex")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acp.New(exe, []string{"-test.run=^TestACPCodexModelSwitchHelper$"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session := &acpSession{client: client, session: "codex-s", canSetModel: true}
	// Neither model surface advertises this ID.
	session.applyConfigOptions(json.RawMessage(`{"configOptions":[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"gpt-6.2-astra","options":[]}]}`))
	service := newTestService(testDeps())
	service.sessions["tab"] = session
	if _, err := service.SetConfigOption("tab", "model", "gpt-6.2-sol[high]"); err == nil {
		t.Fatal("unadvertised combined model/effort accepted")
	}
}

func splitModelEffort(value string) (base, effort string, ok bool) {
	trimmed := strings.TrimSpace(value)
	if !strings.HasSuffix(trimmed, "]") {
		return "", "", false
	}
	open := strings.LastIndexByte(trimmed, '[')
	if open <= 0 || open >= len(trimmed)-2 {
		return "", "", false
	}
	base = strings.TrimSpace(trimmed[:open])
	effort = strings.TrimSpace(trimmed[open+1 : len(trimmed)-1])
	if base == "" || effort == "" {
		return "", "", false
	}
	return base, effort, true
}

func TestACPModeConfigHelper(t *testing.T) {
	if os.Getenv("TANGBAO_MODE_CONFIG_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage                             `json:"id"`
			Method string                                      `json:"method"`
			Params struct{ SessionID, ConfigID, Value string } `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(2)
		}
		if request.Method != "session/set_config_option" || request.Params.SessionID != "s" || request.Params.ConfigID != "mode" || request.Params.Value != "yolo" {
			os.Exit(3)
		}
		fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"configOptions":[{"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"yolo","options":[{"value":"default","name":"Default"},{"value":"acceptEdits","name":"Accept Edits"},{"value":"yolo","name":"YOLO"}]}]}}`+"\n", request.ID)
	}
	os.Exit(0)
}

func TestACPConfigModeSyncAndSetConfigOptionEmitsModes(t *testing.T) {
	t.Setenv("TANGBAO_MODE_CONFIG_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := acp.New(exe, []string{"-test.run=^TestACPModeConfigHelper$"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	session := &acpSession{session: "s", client: client}
	ok := session.applyConfigOptions(json.RawMessage(`{"configOptions":[{"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"},{"value":"acceptEdits","name":"Accept Edits"},{"value":"yolo","name":"YOLO"}]}]}`))
	if !ok {
		t.Fatal("applyConfigOptions returned false")
	}
	modes := session.getModes()
	if modes == nil || !modes.CanSetMode || modes.CurrentModeID != "default" || len(modes.AvailableModes) != 3 {
		t.Fatalf("expected modes synced from configOptions, got %+v", modes)
	}

	var mu sync.Mutex
	var gotEvents []AgentUpdateFrame
	session.emitter.SetSink(wire.Sink(func(frame AgentUpdateFrame) error {
		mu.Lock()
		gotEvents = append(gotEvents, frame)
		mu.Unlock()
		return nil
	}))

	service := newTestService(testDeps())
	service.sessions["key"] = session
	service.tabs["tab"] = &acpTab{key: "key"}

	opts, err := service.SetConfigOption("tab", "mode", "yolo")
	if err != nil {
		t.Fatalf("SetConfigOption(mode, yolo): %v", err)
	}
	if len(opts) != 1 || opts[0].CurrentValue != "yolo" {
		t.Fatalf("unexpected updated configOptions: %+v", opts)
	}
	if got := session.getModes(); got == nil || got.CurrentModeID != "yolo" {
		t.Fatalf("expected session modes synced to yolo, got %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	sawModes := false
	for _, fr := range gotEvents {
		if fr.Type == "acp_modes" {
			if m, ok := fr.Options.(*ACPModes); ok && m.CurrentModeID == "yolo" {
				sawModes = true
			}
		}
	}
	if !sawModes {
		t.Fatalf("expected acp_modes event with yolo, got %+v", gotEvents)
	}
}

func TestACPThinkingLevelModesDoNotSynthesizePermissionModeOption(t *testing.T) {
	session := &acpSession{session: "pi-s"}
	session.applyModes(json.RawMessage(`{"modes":{"currentModeId":"medium","availableModes":[
		{"id":"off","name":"Thinking: off"},
		{"id":"low","name":"Thinking: low"},
		{"id":"medium","name":"Thinking: medium"},
		{"id":"high","name":"Thinking: high"}
	]}}`))
	session.applyConfigOptions(json.RawMessage(`{"configOptions":[
		{"id":"thought_level","name":"Thinking","category":"thought_level","type":"select","currentValue":"medium","options":[
			{"value":"off","name":"Off"},
			{"value":"low","name":"Low"},
			{"value":"medium","name":"Medium"},
			{"value":"high","name":"High"}
		]}
	]}`))

	opts := session.getConfigOptions()
	for _, opt := range opts {
		if opt.ID == "__acp_mode" || opt.Category == "mode" {
			t.Fatalf("thinking-level legacy modes must not synthesize permission mode option, got %+v", opts)
		}
	}
}
