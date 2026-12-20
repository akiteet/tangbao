package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tangbao/agent"
	"tangbao/internal/events"
)

// ADEBridge lets a Bot observe and drive ADE. Results are JSON text. Resolving
// ADE approvals is deliberately absent: the user must approve in ADE.
type ADEBridge interface {
	Overview(ctx context.Context) (string, error)
	Inspect(ctx context.Context, id string) (string, error)
	CreateTask(ctx context.Context, projectID, title, goal, engineID string) (string, error)
	Send(ctx context.Context, sessionID, text string) (string, error)
	Stop(ctx context.Context, sessionID string) (string, error)
	Verify(ctx context.Context, taskID, command string) (string, error)
}

// deskTool is a table-driven tool; label != nil means the call needs approval.
type deskTool struct {
	goToolRoot
	name, desc, schema string
	label              func(json.RawMessage) string
	run                func(context.Context, json.RawMessage) (string, error)
}

func (t deskTool) Name() string            { return t.name }
func (t deskTool) Description() string     { return t.desc }
func (t deskTool) Schema() json.RawMessage { return json.RawMessage(t.schema) }
func (t deskTool) Run(ctx context.Context, in json.RawMessage) (string, error) {
	if t.label != nil {
		payload := approvalPayload(ToolApprovalPayload{Tool: t.name, Command: t.label(in)})
		if msg, ok, err := t.approve(ctx, payload); !ok {
			return msg, err
		}
	}
	return t.run(ctx, in)
}

func jsonText(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}

func decode[T any](in json.RawMessage) (T, error) {
	var v T
	return v, json.Unmarshal(in, &v)
}

func rawLabel(in json.RawMessage) string { return strings.TrimSpace(string(in)) }

type mouseReq struct {
	Action string `json:"action"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	X2     int    `json:"x2"`
	Y2     int    `json:"y2"`
	Button string `json:"button"`
	Amount int    `json:"amount"`
}

type uiaReq struct {
	Window int64  `json:"window"`
	Name   string `json:"name"`
	Action string `json:"action"`
	Value  string `json:"value"`
	Limit  int    `json:"limit"`
}

func runUIA(ctx context.Context, req uiaReq) (string, error) {
	if req.Window == 0 {
		return "", errors.New("window handle required (see window_list)")
	}
	if req.Action == "" {
		req.Action = "inspect"
	}
	if req.Limit <= 0 || req.Limit > 300 {
		req.Limit = 80
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return runPowerShell(ctx, uiaScript, []string{
		"UIA_HWND=" + strconv.FormatInt(req.Window, 10), "UIA_NAME=" + req.Name, "UIA_ACTION=" + req.Action,
		"UIA_VALUE=" + req.Value, "UIA_LIMIT=" + strconv.Itoa(req.Limit),
	})
}

func captureToFile(req struct {
	Window int64 `json:"window"`
}) (string, error) {
	var rect image.Rectangle
	if req.Window != 0 {
		var err error
		if rect, err = windowRect(uintptr(req.Window)); err != nil {
			return "", err
		}
	}
	img, err := captureScreen(rect)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(os.TempDir(), "tangbao-captures")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if old, _ := filepath.Glob(filepath.Join(dir, "capture-*.png")); len(old) > 20 {
		for _, p := range old[:len(old)-20] {
			_ = os.Remove(p)
		}
	}
	path := filepath.Join(dir, fmt.Sprintf("capture-%d.png", time.Now().UnixNano()))
	file, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if err := png.Encode(file, img); err != nil {
		return "", err
	}
	b := img.Bounds()
	return jsonText(map[string]any{"path": path, "width": b.Dx(), "height": b.Dy()})
}

// desktopTools are registered only when the Bot's computer-control capability is on.
func desktopTools(g goToolRoot) []agent.Tool {
	obj := func(props string, required ...string) string {
		req, _ := json.Marshal(required)
		return `{"type":"object","properties":{` + props + `},"required":` + string(req) + `}`
	}
	return []agent.Tool{
		deskTool{goToolRoot: g, name: "screen_capture", label: func(in json.RawMessage) string {
			if s := rawLabel(in); s != "" && s != "{}" {
				return s
			}
			return "screen_capture"
		},
			desc:   "Capture the whole virtual screen, or one window (window handle from window_list), to a PNG file. Returns path and pixel size. Requires approval.",
			schema: obj(`"window":{"type":"integer"}`),
			run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[struct {
					Window int64 `json:"window"`
				}](in)
				if err != nil {
					return "", err
				}
				return captureToFile(req)
			}},
		deskTool{goToolRoot: g, name: "window_list", label: func(json.RawMessage) string { return "window_list" },
			desc:   "List visible top-level windows: handle, title, pid, rectangle, minimized and foreground state. Requires approval.",
			schema: obj(``),
			run: func(context.Context, json.RawMessage) (string, error) {
				list, err := listWindows()
				if err != nil {
					return "", err
				}
				return jsonText(list)
			}},
		deskTool{goToolRoot: g, name: "window_control", label: rawLabel,
			desc:   "Control a window by handle: focus, minimize, maximize, restore or close. Requires approval.",
			schema: obj(`"window":{"type":"integer"},"action":{"type":"string","enum":["focus","minimize","maximize","restore","close"]}`, "window", "action"),
			run: func(_ context.Context, in json.RawMessage) (string, error) {
				req, err := decode[struct {
					Window int64  `json:"window"`
					Action string `json:"action"`
				}](in)
				if err != nil {
					return "", err
				}
				if err := controlWindow(uintptr(req.Window), req.Action); err != nil {
					return "", err
				}
				return "ok", nil
			}},
		deskTool{goToolRoot: g, name: "ui_inspect", label: rawLabel,
			desc:   "Inspect a window's Windows UI Automation tree (name, control type, automation id, rectangle). Optional name filter. Prefer this over screenshots for locating controls. Requires approval.",
			schema: obj(`"window":{"type":"integer"},"name":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":300}`, "window"),
			run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[uiaReq](in)
				if err != nil {
					return "", err
				}
				req.Action = "inspect"
				return runUIA(ctx, req)
			}},
		deskTool{goToolRoot: g, name: "ui_invoke", label: rawLabel,
			desc:   "Act on the first UI Automation element whose name contains `name`: invoke (click), toggle, set_value or focus. Requires approval.",
			schema: obj(`"window":{"type":"integer"},"name":{"type":"string"},"action":{"type":"string","enum":["invoke","toggle","set_value","focus"]},"value":{"type":"string"}`, "window", "name", "action"),
			run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[uiaReq](in)
				if err != nil {
					return "", err
				}
				return runUIA(ctx, req)
			}},
		deskTool{goToolRoot: g, name: "mouse_action", label: rawLabel,
			desc:   "Mouse input in physical screen pixels: move, click, double_click, drag (to x2,y2) or scroll (amount lines, positive is up). button: left, right or middle. Requires approval.",
			schema: obj(`"action":{"type":"string","enum":["move","click","double_click","drag","scroll"]},"x":{"type":"integer"},"y":{"type":"integer"},"x2":{"type":"integer"},"y2":{"type":"integer"},"button":{"type":"string","enum":["left","right","middle"]},"amount":{"type":"integer"}`, "action"),
			run: func(_ context.Context, in json.RawMessage) (string, error) {
				req, err := decode[mouseReq](in)
				if err != nil {
					return "", err
				}
				if err := mouseAction(req); err != nil {
					return "", err
				}
				return "ok", nil
			}},
		deskTool{goToolRoot: g, name: "keyboard_action", label: rawLabel,
			desc:   "Keyboard input: `text` types Unicode text; `keys` presses a chord such as ctrl+c, alt+tab, enter, win+d. Requires approval.",
			schema: obj(`"text":{"type":"string"},"keys":{"type":"string"}`),
			run: func(_ context.Context, in json.RawMessage) (string, error) {
				req, err := decode[struct{ Text, Keys string }](in)
				if err != nil {
					return "", err
				}
				if req.Text == "" && req.Keys == "" {
					return "", errors.New("text or keys required")
				}
				if req.Keys != "" {
					vks, err := parseChord(req.Keys)
					if err != nil {
						return "", err
					}
					if err := pressKeys(vks); err != nil {
						return "", err
					}
				}
				if req.Text != "" {
					if err := typeText(req.Text); err != nil {
						return "", err
					}
				}
				return "ok", nil
			}},
		deskTool{goToolRoot: g, name: "clipboard_get", label: func(json.RawMessage) string { return "clipboard_get" }, desc: "Read the clipboard text. Requires approval.", schema: obj(``),
			run: func(context.Context, json.RawMessage) (string, error) { return clipboardGet() }},
		deskTool{goToolRoot: g, name: "clipboard_set", label: rawLabel, desc: "Replace the clipboard text. Requires approval.",
			schema: obj(`"text":{"type":"string"}`, "text"),
			run: func(_ context.Context, in json.RawMessage) (string, error) {
				req, err := decode[struct{ Text string }](in)
				if err != nil {
					return "", err
				}
				if err := clipboardSet(req.Text); err != nil {
					return "", err
				}
				return "ok", nil
			}},
	}
}

func openLocalTool(g goToolRoot) agent.Tool {
	return deskTool{goToolRoot: g, name: "open_local", label: rawLabel,
		desc:   "Open a local file, folder, application or http(s) URL with the system default handler. Requires approval.",
		schema: `{"type":"object","properties":{"target":{"type":"string"}},"required":["target"]}`,
		run: func(_ context.Context, in json.RawMessage) (string, error) {
			req, err := decode[struct{ Target string }](in)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(req.Target) == "" {
				return "", errors.New("target required")
			}
			if err := openTarget(req.Target); err != nil {
				return "", err
			}
			return "ok", nil
		}}
}

const adeStatusFreshnessHint = "状态可能已变化，以最新 <ade_status> 为准"

func decorateADEOutput(out string) string {
	asOf := time.Now().UTC().Format(time.RFC3339)
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &obj) == nil && obj != nil {
			changed := false
			if _, ok := obj["as_of"]; !ok {
				if raw, err := json.Marshal(asOf); err == nil {
					obj["as_of"] = raw
					changed = true
				}
			}
			if _, ok := obj["status_note"]; !ok {
				if raw, err := marshalNoEscape(adeStatusFreshnessHint); err == nil {
					obj["status_note"] = json.RawMessage(raw)
					changed = true
				}
			}
			if !changed {
				return out
			}
			if encoded, err := marshalNoEscape(obj); err == nil {
				return encoded
			}
		}
	}
	if strings.Contains(out, "<ade_status>") {
		return out
	}
	suffix := fmt.Sprintf("[as_of: %s；%s]", asOf, adeStatusFreshnessHint)
	if trimmed == "" {
		return suffix
	}
	return out + "\n" + suffix
}

func marshalNoEscape(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func extractADEWidgetRef(out, fallbackTaskID, fallbackSessionID string) (events.WidgetRef, bool) {
	taskID := strings.TrimSpace(fallbackTaskID)
	sessionID := strings.TrimSpace(fallbackSessionID)
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			TaskID         string `json:"taskId"`
			TaskIDSnake    string `json:"task_id"`
			SessionID      string `json:"sessionId"`
			SessionIDSnake string `json:"session_id"`
			Task           *struct {
				ID              string `json:"id"`
				ActiveSessionID string `json:"activeSessionId"`
			} `json:"task"`
			Session *struct {
				ID     string `json:"id"`
				TaskID string `json:"taskId"`
			} `json:"session"`
			Sessions []struct {
				ID string `json:"id"`
			} `json:"sessions"`
		}
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			for _, candidate := range []string{parsed.TaskID, parsed.TaskIDSnake} {
				if v := strings.TrimSpace(candidate); v != "" {
					taskID = v
					break
				}
			}
			if taskID == "" && parsed.Task != nil {
				taskID = strings.TrimSpace(parsed.Task.ID)
			}
			if taskID == "" && parsed.Session != nil {
				taskID = strings.TrimSpace(parsed.Session.TaskID)
			}
			for _, candidate := range []string{parsed.SessionID, parsed.SessionIDSnake} {
				if v := strings.TrimSpace(candidate); v != "" {
					sessionID = v
					break
				}
			}
			if sessionID == "" && parsed.Session != nil {
				sessionID = strings.TrimSpace(parsed.Session.ID)
			}
			if sessionID == "" && parsed.Task != nil {
				sessionID = strings.TrimSpace(parsed.Task.ActiveSessionID)
			}
			if sessionID == "" && len(parsed.Sessions) > 0 {
				sessionID = strings.TrimSpace(parsed.Sessions[0].ID)
			}
		}
	}
	if taskID == "" {
		return events.WidgetRef{}, false
	}
	return events.WidgetRef{
		Kind:      events.WidgetKindADETask,
		TaskID:    taskID,
		SessionID: sessionID,
	}, true
}

func emitADEWidget(ctx context.Context, out, fallbackTaskID, fallbackSessionID string) {
	if ref, ok := extractADEWidgetRef(out, fallbackTaskID, fallbackSessionID); ok {
		EmitWidget(ctx, ref)
	}
}

func adeTools(g goToolRoot, ade ADEBridge) []agent.Tool {
	str := func(names ...string) string {
		parts := make([]string, len(names))
		for i, n := range names {
			parts[i] = `"` + n + `":{"type":"string"}`
		}
		return strings.Join(parts, ",")
	}
	obj := func(props string, required ...string) string {
		req, _ := json.Marshal(required)
		return `{"type":"object","properties":{` + props + `},"required":` + string(req) + `}`
	}
	type idReq struct {
		ID, TaskID, SessionID, Text, Command, ProjectID, Title, Goal, EngineID string
	}
	return []agent.Tool{
		deskTool{goToolRoot: g, name: "ade_overview", desc: "List ADE projects, workspaces, sessions (engine, chat/cli/shell kind, status, unread, live), pending approvals, and available engines.",
			schema: obj(``), run: func(ctx context.Context, _ json.RawMessage) (string, error) {
				out, err := ade.Overview(ctx)
				if err != nil {
					return out, err
				}
				return decorateADEOutput(out), nil
			}},
		deskTool{goToolRoot: g, name: "ade_inspect", desc: "Inspect one ADE session or workspace task by id: status, pending approvals, and the latest transcript items.",
			schema: obj(str("id"), "id"), run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[idReq](in)
				if err != nil {
					return "", err
				}
				out, err := ade.Inspect(ctx, req.ID)
				if err != nil {
					return out, err
				}
				emitADEWidget(ctx, out, "", "")
				return decorateADEOutput(out), nil
			}},
		deskTool{goToolRoot: g, name: "ade_create_task", label: rawLabel, desc: "Create an ADE workspace task with its initial Chat session in a project (projectId, title, optional goal and engineId). Only call when the user explicitly requests creating or dispatching an ADE coding task—never use it to offload discussion, research, or unconfirmed ideas. Requires approval.",
			schema: obj(str("projectId", "title", "goal", "engineId"), "projectId", "title"), run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[idReq](in)
				if err != nil {
					return "", err
				}
				out, err := ade.CreateTask(ctx, req.ProjectID, req.Title, req.Goal, req.EngineID)
				if err != nil {
					return out, err
				}
				emitADEWidget(ctx, out, "", "")
				return decorateADEOutput(out), nil
			}},
		deskTool{goToolRoot: g, name: "ade_send", label: rawLabel, desc: "Send a prompt to an ADE Chat-kind session (starting its engine if needed; CLI/Shell sessions are not supported) ONLY when the user explicitly asked to dispatch or instruct that ADE session—never delegate your own analysis/Q&A or start unconfirmed code edits. If the session awaits an ADE approval nothing is sent: tell the user to approve it in ADE. Never approve on the user's behalf. Requires approval.",
			schema: obj(str("sessionId", "text"), "sessionId", "text"), run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[idReq](in)
				if err != nil {
					return "", err
				}
				out, err := ade.Send(ctx, req.SessionID, req.Text)
				if err != nil {
					return out, err
				}
				emitADEWidget(ctx, out, "", req.SessionID)
				return decorateADEOutput(out), nil
			}},
		deskTool{goToolRoot: g, name: "ade_stop", label: rawLabel, desc: "Stop an ADE session and release its engine process. Requires approval.",
			schema: obj(str("sessionId"), "sessionId"), run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[idReq](in)
				if err != nil {
					return "", err
				}
				out, err := ade.Stop(ctx, req.SessionID)
				if err != nil {
					return out, err
				}
				return decorateADEOutput(out), nil
			}},
		deskTool{goToolRoot: g, name: "ade_verify", label: rawLabel, desc: "Run a verification command in an ADE task workspace and return the result. Requires approval.",
			schema: obj(str("taskId", "command"), "taskId", "command"), run: func(ctx context.Context, in json.RawMessage) (string, error) {
				req, err := decode[idReq](in)
				if err != nil {
					return "", err
				}
				out, err := ade.Verify(ctx, req.TaskID, req.Command)
				if err != nil {
					return out, err
				}
				emitADEWidget(ctx, out, req.TaskID, "")
				return decorateADEOutput(out), nil
			}},
	}
}

type deskWindow struct {
	Handle     int64           `json:"handle"`
	Title      string          `json:"title"`
	PID        uint32          `json:"pid"`
	Rect       image.Rectangle `json:"rect"`
	Minimized  bool            `json:"minimized"`
	Foreground bool            `json:"foreground"`
}

var chordKeys = map[string]uint16{
	"ctrl": 0x11, "control": 0x11, "shift": 0x10, "alt": 0x12, "win": 0x5B, "enter": 0x0D, "return": 0x0D, "tab": 0x09,
	"esc": 0x1B, "escape": 0x1B, "space": 0x20, "backspace": 0x08, "delete": 0x2E, "del": 0x2E, "insert": 0x2D,
	"up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27, "home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
}

// parseChord turns "ctrl+shift+s" into Windows virtual-key codes in press order.
func parseChord(chord string) ([]uint16, error) {
	var out []uint16
	for _, part := range strings.Split(strings.ToLower(strings.TrimSpace(chord)), "+") {
		part = strings.TrimSpace(part)
		switch vk, ok := chordKeys[part]; {
		case ok:
			out = append(out, vk)
		case len(part) == 1 && (part[0] >= 'a' && part[0] <= 'z'):
			out = append(out, uint16(part[0]-'a'+'A'))
		case len(part) == 1 && part[0] >= '0' && part[0] <= '9':
			out = append(out, uint16(part[0]))
		case len(part) >= 2 && part[0] == 'f':
			n, err := strconv.Atoi(part[1:])
			if err != nil || n < 1 || n > 12 {
				return nil, fmt.Errorf("unknown key %q", part)
			}
			out = append(out, uint16(0x70+n-1))
		default:
			return nil, fmt.Errorf("unknown key %q", part)
		}
	}
	return out, nil
}

const uiaScript = `$ErrorActionPreference='Stop'
[Console]::OutputEncoding=[Text.Encoding]::UTF8
Add-Type -AssemblyName UIAutomationClient,UIAutomationTypes
$root=[Windows.Automation.AutomationElement]::FromHandle([IntPtr][int64]$env:UIA_HWND)
$name=$env:UIA_NAME; $action=$env:UIA_ACTION; $limit=[int]$env:UIA_LIMIT
$items=$root.FindAll([Windows.Automation.TreeScope]::Descendants,[Windows.Automation.Condition]::TrueCondition)
$out=@()
foreach($e in $items){
  $c=$e.Current
  if($name -and $c.Name -notlike "*$name*"){continue}
  if($action -eq 'inspect'){
    if($out.Count -ge $limit){break}
    $r=$c.BoundingRectangle
    $out+=[pscustomobject]@{name=$c.Name;type=($c.ControlType.ProgrammaticName -replace '^ControlType\.','');id=$c.AutomationId;x=[int]$r.X;y=[int]$r.Y;w=[int]$r.Width;h=[int]$r.Height;enabled=$c.IsEnabled}
    continue
  }
  if(-not $name){throw 'name required'}
  switch($action){
    'invoke'{$e.GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()}
    'toggle'{$e.GetCurrentPattern([Windows.Automation.TogglePattern]::Pattern).Toggle()}
    'set_value'{$e.GetCurrentPattern([Windows.Automation.ValuePattern]::Pattern).SetValue($env:UIA_VALUE)}
    'focus'{$e.SetFocus()}
    default{throw "unknown action $action"}
  }
  Write-Output "ok: $($c.Name)"; exit 0
}
if($action -eq 'inspect'){ ConvertTo-Json -Compress -InputObject @($out); exit 0 }
throw 'element not found'
`
