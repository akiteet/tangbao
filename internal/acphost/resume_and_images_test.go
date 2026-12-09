package acphost

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tangbao/internal/events"
)

// Minimal valid 1x1 PNG bytes.
var testTinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func TestNormalizeIdleMinutes(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{0, 0},
		{1, 1},
		{5, 5},
		{10, 10},
		{15, 15},
		{30, 30},
		{120, 120},
		{1440, 1440},
		{-1, 10},
		{-100, 10},
		{1441, 10},
		{99999, 10},
	}
	for _, tc := range cases {
		if got := NormalizeIdleMinutes(tc.in); got != tc.want {
			t.Errorf("NormalizeIdleMinutes(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestBuildACPPromptBlocksMixedTextAndImages(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(imgPath, testTinyPNG, 0600); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(testTinyPNG)
	dataURL := "data:image/png;base64," + b64

	blocks, err := buildACPPromptBlocks("check these", []string{dataURL, imgPath})
	if err != nil {
		t.Fatalf("buildACPPromptBlocks: %v", err)
	}
	if len(blocks) != 3 {
		t.Fatalf("len(blocks) = %d, want 3", len(blocks))
	}
	if blocks[0].Type != "text" || blocks[0].Text != "check these" {
		t.Fatalf("block[0] = %+v", blocks[0])
	}
	for i := 1; i <= 2; i++ {
		if blocks[i].Type != "image" || blocks[i].MimeType != "image/png" || blocks[i].Data != b64 {
			t.Fatalf("block[%d] = %+v, want png base64", i, blocks[i])
		}
	}

	raw, err := json.Marshal(blocks)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded[1]["type"] != "image" || decoded[1]["mimeType"] != "image/png" || decoded[1]["data"] != b64 {
		t.Fatalf("unexpected JSON: %s", string(raw))
	}
}

// TestACPResumeAndImageHelper is a subprocess ACP test adapter that supports
// session/new, session/load (with replay notifications + state notifications),
// and records received session/prompt blocks to a capture file.
func TestACPResumeAndImageHelper(t *testing.T) {
	mode := os.Getenv("TANGBAO_RESUME_IMG_HELPER")
	if mode == "" {
		return
	}
	captureFile := os.Getenv("TANGBAO_PROMPT_CAPTURE_FILE")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	seq := 0
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(2)
		}
		switch req.Method {
		case "initialize":
			loadCap := "true"
			if mode == "no-load-cap" {
				loadCap = "false"
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":%s}}}`+"\n", req.ID, loadCap)
		case "session/new":
			seq++
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"fresh-%d","modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"code","name":"Code"}]}}}`+"\n", req.ID, seq)
		case "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if mode == "load-fail" {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32002,"message":"session not found"}}`+"\n", req.ID)
				continue
			}
			// Emit historical replay notifications (must be suppressed) AND metadata updates (must be kept).
			sid := p.SessionID
			updates := []string{
				`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"OLD_USER_REPLAY"}}`,
				`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"OLD_THOUGHT_REPLAY"}}`,
				`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"OLD_AGENT_REPLAY"}}`,
				`{"sessionUpdate":"tool_call","toolCallId":"old-tool-1","title":"read","status":"completed"}`,
				`{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review","description":"Review changes"}]}`,
				`{"sessionUpdate":"current_mode_update","currentModeId":"code"}`,
				`{"sessionUpdate":"config_option_update","configOptions":[{"id":"thought_level","name":"Thinking","category":"thought_level","type":"select","currentValue":"high","options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]}]}`,
			}
			for _, u := range updates {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":%s}}`+"\n", sid, u)
			}
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q,"modes":{"currentModeId":"default","availableModes":[{"id":"default","name":"Default"},{"id":"code","name":"Code"}]}}}`+"\n", req.ID, sid)
		case "session/prompt":
			if captureFile != "" {
				_ = os.WriteFile(captureFile, req.Params, 0600)
			}
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"LIVE_REPLY"}}}}`+"\n", p.SessionID)
			fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", req.ID)
		case "session/cancel":
		}
	}
	os.Exit(0)
}

func TestACPImageForwardingEndToEnd(t *testing.T) {
	dir := t.TempDir()
	captureFile := filepath.Join(dir, "prompt.json")
	imgPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(imgPath, testTinyPNG, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TANGBAO_RESUME_IMG_HELPER", "normal")
	t.Setenv("TANGBAO_PROMPT_CAPTURE_FILE", captureFile)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	svc := newTestService(Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{ID: "img-agent", Kind: "acp", Command: exe, Args: []string{"-test.run=^TestACPResumeAndImageHelper$"}, Available: true}}
		},
	})
	defer svc.Close()

	if _, err := svc.StartSession("tab-img", dir, "img-agent", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(testTinyPNG)
	if err := svc.SendWithImages("tab-img", "analyze both", []string{dataURL, imgPath}, nil); err != nil {
		t.Fatalf("SendWithImages: %v", err)
	}
	raw, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatalf("read captured prompt: %v", err)
	}
	var captured struct {
		Prompt []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"prompt"`
	}
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatal(err)
	}
	wantB64 := base64.StdEncoding.EncodeToString(testTinyPNG)
	if len(captured.Prompt) != 3 ||
		captured.Prompt[0].Type != "text" || captured.Prompt[0].Text != "analyze both" ||
		captured.Prompt[1].Type != "image" || captured.Prompt[1].MimeType != "image/png" || captured.Prompt[1].Data != wantB64 ||
		captured.Prompt[2].Type != "image" || captured.Prompt[2].MimeType != "image/png" || captured.Prompt[2].Data != wantB64 {
		t.Fatalf("unexpected captured prompt blocks: %+v", captured.Prompt)
	}
}

func TestACPSessionResumeEmitsSessionChangedAndDeduplicatesReplay(t *testing.T) {
	t.Setenv("TANGBAO_RESUME_IMG_HELPER", "normal")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var gotEvents []events.Event
	svc := newTestService(Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{ID: "resume-agent", Kind: "acp", Command: exe, Args: []string{"-test.run=^TestACPResumeAndImageHelper$"}, Available: true}}
		},
		FallbackSink: func() func(events.Event) error {
			return func(ev events.Event) error {
				mu.Lock()
				gotEvents = append(gotEvents, ev)
				mu.Unlock()
				return nil
			}
		},
	})
	defer svc.Close()

	cwd := t.TempDir()
	// 1. Initial start emits SessionChanged with fresh external session ID.
	freshID, err := svc.StartSessionWithOptions("tab-initial", cwd, "resume-agent", "", "", SessionStartOptions{TaskID: "task-1"})
	if err != nil {
		t.Fatalf("initial StartSessionWithOptions: %v", err)
	}
	if freshID != "fresh-1" {
		t.Fatalf("freshID = %q, want fresh-1", freshID)
	}
	mu.Lock()
	var sawInitialChanged bool
	for _, ev := range gotEvents {
		if sc, ok := ev.Payload.(events.SessionChanged); ok && ev.SessionID == "tab-initial" && sc.SessionID == "fresh-1" && sc.CanResume {
			sawInitialChanged = true
		}
	}
	gotEvents = nil
	mu.Unlock()
	if !sawInitialChanged {
		t.Fatal("initial startACP did not emit EventSessionChanged with external session ID")
	}

	// Stop initial session to simulate restart.
	if err := svc.StopSession("tab-initial"); err != nil {
		t.Fatal(err)
	}

	// 2. Resume via StartSessionWithOptions{ResumeSessionID} uses session/load,
	// suppresses replayed chunks, and still emits commands/modes/config/sessionChanged.
	resumedID, err := svc.StartSessionWithOptions("tab-resumed", cwd, "resume-agent", "", "", SessionStartOptions{
		TaskID:          "task-1",
		ResumeSessionID: "persisted-ext-42",
	})
	if err != nil {
		t.Fatalf("resumed StartSessionWithOptions: %v", err)
	}
	if resumedID != "persisted-ext-42" {
		t.Fatalf("resumedID = %q, want persisted-ext-42", resumedID)
	}

	mu.Lock()
	var sawChanged, sawCommands, sawModes, sawConfig bool
	for _, ev := range gotEvents {
		if ev.SessionID != "tab-resumed" {
			continue
		}
		switch p := ev.Payload.(type) {
		case events.SessionChanged:
			if p.SessionID == "persisted-ext-42" && p.CanResume {
				sawChanged = true
			}
		case events.CommandsUpdated:
			if strings.Contains(string(p.Commands), "review") {
				sawCommands = true
			}
		case events.ModesUpdated:
			if p.Modes != nil && p.Modes.CurrentModeID == "code" {
				sawModes = true
			}
		case events.ConfigUpdated:
			for _, opt := range p.Options {
				if opt.ID == "thought_level" && opt.CurrentValue == "high" {
					sawConfig = true
				}
			}
		case events.UserMessageChunk:
			t.Errorf("replayed user_message_chunk leaked: %+v", p)
		case events.TextDelta:
			if strings.Contains(p.Text, "OLD_AGENT_REPLAY") {
				t.Errorf("replayed agent_message_chunk leaked: %+v", p)
			}
		case events.ReasoningDelta:
			t.Errorf("replayed agent_thought_chunk leaked: %+v", p)
		case events.ToolStarted, events.ToolFinished:
			t.Errorf("replayed tool event leaked: %+v", p)
		}
	}
	gotEvents = nil
	mu.Unlock()
	if !sawChanged || !sawCommands || !sawModes || !sawConfig {
		t.Fatalf("missing expected state updates during resume: changed=%v commands=%v modes=%v config=%v", sawChanged, sawCommands, sawModes, sawConfig)
	}

	// 3. Subsequent live prompt MUST still deliver TextDelta normally.
	if err := svc.Send("tab-resumed", "next question", nil); err != nil {
		t.Fatalf("Send after resume: %v", err)
	}
	mu.Lock()
	sawLive := false
	for _, ev := range gotEvents {
		if td, ok := ev.Payload.(events.TextDelta); ok && td.Text == "LIVE_REPLY" {
			sawLive = true
		}
	}
	mu.Unlock()
	if !sawLive {
		t.Fatal("live TextDelta after session/load resume was not delivered")
	}
}

func TestACPSessionResumeFallbackToNewSession(t *testing.T) {
	for _, mode := range []string{"load-fail", "no-load-cap"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("TANGBAO_RESUME_IMG_HELPER", mode)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var lastChanged events.SessionChanged
			svc := newTestService(Deps{
				DataDir: t.TempDir(),
				Discover: func(map[string]DetectedAgent) []DetectedAgent {
					return []DetectedAgent{{ID: "fb-agent", Kind: "acp", Command: exe, Args: []string{"-test.run=^TestACPResumeAndImageHelper$"}, Available: true}}
				},
				FallbackSink: func() func(events.Event) error {
					return func(ev events.Event) error {
						if sc, ok := ev.Payload.(events.SessionChanged); ok {
							mu.Lock()
							lastChanged = sc
							mu.Unlock()
						}
						return nil
					}
				},
			})
			defer svc.Close()

			id, err := svc.StartSessionWithOptions("tab-fb", t.TempDir(), "fb-agent", "", "", SessionStartOptions{
				ResumeSessionID: "stale-id-99",
			})
			if err != nil {
				t.Fatalf("fallback StartSessionWithOptions(%s): %v", mode, err)
			}
			if id != "fresh-1" {
				t.Fatalf("fallback session id = %q, want fresh-1", id)
			}
			mu.Lock()
			got := lastChanged
			mu.Unlock()
			if got.SessionID != "fresh-1" {
				t.Fatalf("SessionChanged = %+v, want SessionID=fresh-1", got)
			}
		})
	}
}

func TestManageEngineUpdateAutoStopsIdleAndSkipsBusy(t *testing.T) {
	t.Setenv("TANGBAO_MUX_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	npmRoot := filepath.Join(binDir, "node_modules")
	pkgDir := filepath.Join(npmRoot, "@agentclientprotocol", "codex-acp")
	if err := os.MkdirAll(pkgDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"name":"@agentclientprotocol/codex-acp","version":"1.0.0"}`), 0600); err != nil {
		t.Fatal(err)
	}

	// Create fake npm shim that answers "root -g" with npmRoot and echoes install args.
	var npmName, npmScript string
	if runtime.GOOS == "windows" {
		npmName = "npm.cmd"
		npmScript = "@echo off\r\nif \"%1\"==\"root\" (\r\n  echo " + npmRoot + "\r\n  exit /b 0\r\n)\r\necho %1 %2 %3\r\n"
	} else {
		npmName = "npm"
		npmScript = "#!/bin/sh\nif [ \"$1\" = \"root\" ]; then\n  printf '%s\\n' '" + npmRoot + "'\n  exit 0\nfi\nprintf '%s %s %s\\n' \"$1\" \"$2\" \"$3\"\n"
	}
	if err := os.WriteFile(filepath.Join(binDir, npmName), []byte(npmScript), 0700); err != nil {
		t.Fatal(err)
	}

	// Create a fake codex-acp shim inside binDir referencing node_modules/@agentclientprotocol/codex-acp/.
	var codexShimPath string
	if runtime.GOOS == "windows" {
		codexShimPath = filepath.Join(binDir, "codex-acp.cmd")
		if err := os.WriteFile(codexShimPath, []byte("@echo off\r\nrem node_modules/@agentclientprotocol/codex-acp/bin.js\r\n"), 0700); err != nil {
			t.Fatal(err)
		}
	} else {
		targetJS := filepath.Join(pkgDir, "index.js")
		if err := os.WriteFile(targetJS, []byte("#!/bin/sh\n"), 0700); err != nil {
			t.Fatal(err)
		}
		codexShimPath = filepath.Join(binDir, "codex-acp")
		if err := os.Symlink(targetJS, codexShimPath); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	entry := EngineInfo{
		ID:        "codex",
		Label:     "Codex",
		Kind:      "acp",
		Available: true,
		Path:      codexShimPath,
		Command:   exe,
		Args:      []string{"-test.run=^TestACPMuxAdapter$"},
	}
	svc := newTestService(Deps{
		DataDir: t.TempDir(),
		Discover: func(map[string]DetectedAgent) []DetectedAgent {
			return []DetectedAgent{{
				ID:        entry.ID,
				Label:     entry.Label,
				Kind:      entry.Kind,
				Available: true,
				Path:      entry.Path,
				Command:   entry.Command,
				Args:      entry.Args,
			}}
		},
	})
	defer svc.Close()

	cwd := t.TempDir()
	if _, err := svc.StartSession("codex-tab", cwd, "codex", ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	if _, running := svc.runningACPEngines()["codex"]; !running {
		t.Fatal("expected codex pool to be running")
	}

	// 1. When a session is actively executing a turn, update must NOT interrupt it.
	svc.mu.Lock()
	tab := svc.tabs["codex-tab"]
	sess := svc.sessions[tab.key]
	_, cancel := context.WithCancel(context.Background())
	sess.promptMu.Lock()
	sess.promptCancel = cancel
	sess.promptMu.Unlock()
	svc.mu.Unlock()

	_, err = svc.manageEngineLocked("codex", "update", "")
	if err == nil || !strings.Contains(err.Error(), "引擎正在执行任务") {
		cancel()
		t.Fatalf("busy engine update error = %v, want busy skip error", err)
	}
	if !svc.HasSession("codex-tab") {
		cancel()
		t.Fatal("busy engine session was unexpectedly stopped during update")
	}

	// 2. When all sessions are idle, update auto-stops the running pool and proceeds.
	sess.promptMu.Lock()
	sess.promptCancel = nil
	sess.promptMu.Unlock()
	cancel()

	res, err := svc.manageEngineLocked("codex", "update", "")
	if err != nil {
		t.Fatalf("idle engine update failed: %v", err)
	}
	if !strings.Contains(res.Output, "@agentclientprotocol/codex-acp") {
		t.Fatalf("unexpected update output: %q", res.Output)
	}
	if svc.HasSession("codex-tab") {
		t.Fatal("expected idle codex session to be auto-stopped before update")
	}
	if _, running := svc.runningACPEngines()["codex"]; running {
		t.Fatal("expected codex pool to be stopped after idle auto-stop update")
	}
	_ = time.Second
}

func TestACPBranchContextAppearsOnlyOnFirstPrompt(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "captured.json")
	t.Setenv("TANGBAO_RESUME_IMG_HELPER", "normal")
	t.Setenv("TANGBAO_PROMPT_CAPTURE_FILE", capture)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	svc := newTestService(Deps{DataDir: dir, Discover: func(map[string]DetectedAgent) []DetectedAgent {
		return []DetectedAgent{{ID: "branch-agent", Kind: "acp", Command: exe, Args: []string{"-test.run=^TestACPResumeAndImageHelper$"}, Available: true}}
	}})
	defer svc.Close()
	prefix := `[{"role":"assistant","text":"branch-history-value"}]`
	if _, err := svc.StartSessionWithOptions("branch-tab", dir, "branch-agent", "", "", SessionStartOptions{HistoryPrefix: prefix}); err != nil {
		t.Fatal(err)
	}
	for i, prompt := range []string{"first", "next"} {
		if err := svc.Send("branch-tab", prompt, nil); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(capture)
		if err != nil {
			t.Fatal(err)
		}
		var packet struct {
			Prompt []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		if err := json.Unmarshal(raw, &packet); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(packet.Prompt) != 2 || !strings.Contains(packet.Prompt[0].Text, prefix) || packet.Prompt[1].Text != prompt) {
			t.Fatalf("first prompt: %s", raw)
		}
		if i == 1 && (len(packet.Prompt) != 1 || packet.Prompt[0].Text != prompt) {
			t.Fatalf("subsequent prompt: %s", raw)
		}
	}
}
