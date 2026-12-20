// Package dialect normalizes provider streaming responses into one event
// vocabulary and builds the matching request body.
//
// A Dialect owns one wire protocol end to end: the JSON body it sends and the
// SSE event shape it reads back. The agent loop consumes only Event values and
// never sees vendor JSON.
package dialect

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ProviderError retains the original terminal payload when a provider fails.
type ProviderError struct {
	Raw     string
	Message string
}

func (e *ProviderError) Error() string { return e.Message }

// Termination classifies a turn independently of the provider's finish reason.
func Termination(reason StopReason) string {
	switch reason {
	case StopStop:
		return "completed"
	case StopLength:
		return "output_limit"
	case StopContentFilter:
		return "provider_rejected"
	case StopError:
		return "provider_rejected"
	case StopAborted:
		return "cancelled"
	default:
		return ""
	}
}

// Kind identifies a normalized stream event.
type Kind int

// StopReason is the provider-independent outcome of a response.
type StopReason string

const (
	StopPending       StopReason = "pending"
	StopStop          StopReason = "stop"
	StopLength        StopReason = "length"
	StopToolUse       StopReason = "tool_use"
	StopError         StopReason = "error"
	StopAborted       StopReason = "aborted"
	StopContentFilter StopReason = "content_filter"
	StopUnknown       StopReason = "unknown"
)

func normalizeStopReason(raw string) StopReason {
	switch raw {
	case "stop", "end_turn", "stop_sequence", "completed":
		return StopStop
	case "length", "max_tokens", "max_output_tokens", "model_context_window_exceeded":
		return StopLength
	case "tool_calls", "function_call", "tool_use":
		return StopToolUse
	case "content_filter", "refusal":
		return StopContentFilter
	case "error", "failed":
		return StopError
	case "aborted", "cancelled", "canceled":
		return StopAborted
	case "":
		return StopUnknown
	default:
		return StopUnknown
	}
}

const (
	// KindText is assistant visible text.
	KindText Kind = iota
	// KindReasoning is thinking/reasoning text.
	KindReasoning
	// KindThinkingBlock carries one complete provider thinking block (with
	// signature or redacted payload) for unmodified replay.
	KindThinkingBlock
	// KindToolCallStart opens a tool call; ToolCallID and ToolName are set.
	KindToolCallStart
	// KindToolArgs carries one raw JSON argument fragment; concatenate in order.
	KindToolArgs
	// KindToolCallEnd closes a tool call after its last argument fragment.
	KindToolCallEnd
	// KindUsage reports cumulative token usage for the response.
	KindUsage
	// KindDone is the last event of a successful stream.
	KindDone
)

func (k Kind) String() string {
	switch k {
	case KindText:
		return "text"
	case KindReasoning:
		return "reasoning"
	case KindThinkingBlock:
		return "thinking_block"
	case KindToolCallStart:
		return "tool_call_start"
	case KindToolArgs:
		return "tool_args"
	case KindToolCallEnd:
		return "tool_call_end"
	case KindUsage:
		return "usage"
	case KindDone:
		return "done"
	default:
		return fmt.Sprintf("Kind(%d)", int(k))
	}
}

// Usage is cumulative token accounting for one response. CacheRead and
// CacheWrite are reported separately and are never subtracted from Input.
// InputIncludesCache is true when Input already includes CacheRead/CacheWrite
// (OpenAI ChatCompletions/Responses) rather than only uncached input (Anthropic).
type Usage struct {
	Input              int
	Output             int
	CacheRead          int
	CacheWrite         int
	CacheReadReported  bool
	InputIncludesCache bool
}

// ThinkingBlock preserves a structured provider reasoning block (such as
// Anthropic extended thinking with signature or redacted_thinking) for
// unmodified replay across tool-use turns and resumed sessions.
type ThinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// Valid reports whether the block carries the required fields for unmodified
// Anthropic Messages replay.
func (b ThinkingBlock) Valid() bool {
	switch b.Type {
	case "thinking":
		return b.Signature != ""
	case "redacted_thinking":
		return b.Data != ""
	default:
		return false
	}
}

// Event is one normalized stream fragment.
type Event struct {
	Kind          Kind
	StopReason    StopReason
	RawStopReason string
	// Text is set for KindText and KindReasoning.
	Text string
	// ThinkingBlock is set for KindThinkingBlock.
	ThinkingBlock *ThinkingBlock
	// ToolCallID and ToolName identify the call for tool events.
	ToolCallID string
	ToolName   string
	// ArgsFragment is one raw fragment of the JSON arguments object.
	ArgsFragment string
	// Usage is set for KindUsage.
	Usage *Usage
}

// Request is the dialect-neutral form of one streaming turn.
type Request struct {
	Model               string
	System              string
	Messages            []Message
	Tools               []Tool
	MaxTokens           int
	CacheKey            string
	DisableCacheControl bool
}

// Message is one conversation entry. Assistant messages carry complete tool
// calls; tool results use Role "tool" with ToolCallID set.
type Message struct {
	Role           string
	Content        string
	Images         []string
	ToolCallID     string
	ToolCalls      []ToolCall
	ThinkingBlocks []ThinkingBlock
	Ephemeral      bool
}

// ToolCall is one complete tool invocation.
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// Tool is one tool exposed to the model.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// UserContent encodes user text and data-URL images for a wire protocol.
func UserContent(text string, images []string, protocol string) (any, error) {
	if len(images) == 0 && protocol != "responses" {
		return text, nil
	}
	textType := "text"
	if protocol == "responses" {
		textType = "input_text"
	}
	blocks := make([]map[string]any, 0, len(images)+1)
	if strings.TrimSpace(text) != "" || len(images) == 0 {
		blocks = append(blocks, map[string]any{"type": textType, "text": text})
	}
	for _, image := range images {
		switch protocol {
		case "messages":
			header, data, ok := strings.Cut(image, ",")
			if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") || data == "" {
				return nil, errors.New("dialect: invalid image data URL")
			}
			mediaType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mediaType, "data": data}})
		case "responses":
			blocks = append(blocks, map[string]any{"type": "input_image", "image_url": image})
		default:
			blocks = append(blocks, map[string]any{"type": "image_url", "image_url": map[string]any{"url": image}})
		}
	}
	return blocks, nil
}

// Dialect is one provider wire protocol.
type Dialect interface {
	// Body builds the streaming request JSON. It returns an error when the
	// model or messages are missing.
	Body(req Request) ([]byte, error)
	// Parse reads SSE from r and calls emit for every normalized event in
	// order. Malformed events are skipped; the count is exposed by Skipped on
	// the concrete type. Parse stops at the protocol's terminal event and
	// returns nil for a well-formed stream.
	Parse(r io.Reader, emit func(Event) error) error
}

// errSkipEvent marks one malformed SSE data payload; parseSSE counts it and
// keeps reading.
var errSkipEvent = errors.New("dialect: malformed event")

// errStopStream ends parsing after the terminal event was already emitted.
var errStopStream = errors.New("dialect: stream complete")

type StreamDialect interface {
	Dialect
	ParseEvents(EventStream, func(Event) error) error
}

// EventStream delivers framed SSE payloads to the protocol decoder.
type EventStream func(handle func(string) error) (int, error)

func ReadSSE(r io.Reader) EventStream {
	return func(handle func(string) error) (int, error) { return parseSSE(r, handle) }
}

const (
	// maxSSELineBytes bounds a single SSE line before newline framing to prevent OOM.
	maxSSELineBytes = 8 << 20
	// maxSSEEventBytes bounds accumulated data bytes for one SSE event.
	maxSSEEventBytes = 16 << 20
)

// parseSSE reads bounded SSE lines and calls handle with each event's joined
// data. Lines that are not data fields (comments, event names, ids) are
// ignored; handle returning errSkipEvent counts as one skipped event.
func parseSSE(r io.Reader, handle func(data string) error) (int, error) {
	if r == nil {
		return 0, errors.New("dialect: nil reader")
	}
	reader := bufio.NewReaderSize(r, 64*1024)
	var data []string
	eventBytes := 0
	skipped := 0
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		payload := strings.Join(data, "\n")
		data = data[:0]
		eventBytes = 0
		err := handle(payload)
		if errors.Is(err, errSkipEvent) {
			skipped++
			return nil
		}
		return err
	}
	var lineBuf []byte
	for {
		var eof bool
		var err error
		lineBuf, eof, err = readBoundedSSELine(reader, lineBuf[:0], maxSSELineBytes)
		if err != nil {
			return skipped, err
		}
		if len(lineBuf) > 0 {
			line := strings.TrimSuffix(strings.TrimSuffix(string(lineBuf), "\n"), "\r")
			if line == "" {
				if err := dispatch(); err != nil {
					return skipped, err
				}
			} else if strings.HasPrefix(line, "data:") {
				value := strings.TrimPrefix(line, "data:")
				value = strings.TrimPrefix(value, " ")
				sep := 0
				if len(data) > 0 {
					sep = 1
				}
				if eventBytes+sep+len(value) > maxSSEEventBytes {
					return skipped, fmt.Errorf("dialect: SSE event exceeds %d bytes", maxSSEEventBytes)
				}
				eventBytes += sep + len(value)
				data = append(data, value)
			} else {
				// Comments and other SSE fields (event, id, retry) are valid and
				// carry nothing; a line with no field name at all is malformed.
				if !strings.HasPrefix(line, ":") && !strings.Contains(line, ":") {
					skipped++
				}
			}
			if cap(lineBuf) > 1<<20 {
				lineBuf = nil
			}
		}
		if eof {
			break
		}
	}
	if err := dispatch(); err != nil {
		return skipped, err
	}
	return skipped, nil
}

func readBoundedSSELine(reader *bufio.Reader, buf []byte, maxBytes int) ([]byte, bool, error) {
	for {
		frag, err := reader.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			return nil, false, fmt.Errorf("dialect: SSE line exceeds %d bytes", maxBytes)
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, false, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return buf, true, nil
		}
		return nil, false, fmt.Errorf("dialect: read stream: %w", err)
	}
}

// validateRequest rejects bodies that no provider would accept.
func validateRequest(req Request) error {
	if strings.TrimSpace(req.Model) == "" {
		return errors.New("dialect: model is required")
	}
	if len(req.Messages) == 0 {
		return errors.New("dialect: messages are required")
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "user", "assistant", "tool", "system":
		default:
			return fmt.Errorf("dialect: invalid message role %q", m.Role)
		}
	}
	return nil
}

// parseArguments returns raw as valid JSON object bytes, falling back to an
// empty object so a tool schema or call input never breaks the request body.
func parseArguments(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return json.RawMessage(`{}`)
	}
	if trimmed[0] != '{' {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}

// toolCallState accumulates one streamed tool call. Identity and argument
// fragments arrive in any order across protocols, so argument bytes seen
// before the call can be named are buffered and flushed on start.
type toolCallState struct {
	id      strings.Builder
	name    strings.Builder
	args    strings.Builder
	total   int
	started bool
	ended   bool
}

// gotArgs reports whether any argument fragment was seen for this call.
func (s *toolCallState) gotArgs() bool { return s.total > 0 }

// addID stores the first non-empty id; providers send it once.
func (s *toolCallState) addID(id string) {
	if id != "" && s.id.Len() == 0 {
		s.id.WriteString(id)
	}
}

// addName appends a name fragment.
func (s *toolCallState) addName(name string) {
	s.name.WriteString(name)
}

// addArgs emits one argument fragment, or buffers it until the call starts.
func (s *toolCallState) addArgs(fragment string, emit func(Event) error) error {
	if fragment == "" {
		return nil
	}
	s.total += len(fragment)
	if !s.started {
		s.args.WriteString(fragment)
		return nil
	}
	return emit(Event{Kind: KindToolArgs, ToolCallID: s.id.String(), ToolName: s.name.String(), ArgsFragment: fragment})
}

func (s *toolCallState) start(emit func(Event) error) error {
	if s.started || s.ended {
		return nil
	}
	s.started = true
	if err := emit(Event{Kind: KindToolCallStart, ToolCallID: s.id.String(), ToolName: s.name.String()}); err != nil {
		return err
	}
	if buffered := s.args.String(); buffered != "" {
		s.args.Reset()
		return emit(Event{Kind: KindToolArgs, ToolCallID: s.id.String(), ToolName: s.name.String(), ArgsFragment: buffered})
	}
	return nil
}

func (s *toolCallState) end(emit func(Event) error) error {
	if s.ended {
		return nil
	}
	// A call always opens before it closes, even when the stream only ever
	// sent argument fragments.
	if err := s.start(emit); err != nil {
		return err
	}
	s.ended = true
	return emit(Event{Kind: KindToolCallEnd, ToolCallID: s.id.String(), ToolName: s.name.String()})
}

// endToolCalls closes every open call in stream order.
func endToolCalls(calls []*toolCallState, emit func(Event) error) error {
	for _, call := range calls {
		if err := call.end(emit); err != nil {
			return err
		}
	}
	return nil
}
