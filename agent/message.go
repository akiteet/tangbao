package agent

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"tangbao/agent/dialect"
)

type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type Attachment struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	MediaType string `json:"mediaType,omitempty"`
}

// IsImage reports whether the attachment represents a supported image file based
// on its recorded MediaType or filename extension fallback.
func (a Attachment) IsImage() bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.MediaType)), "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(a.Path))) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	default:
		return false
	}
}

const ImagePlaceholder = "[图片]"

type Message struct {
	Role           string                  `json:"role"`
	Content        string                  `json:"content"`
	Reasoning      string                  `json:"reasoning,omitempty"`
	ThinkingBlocks []dialect.ThinkingBlock `json:"thinkingBlocks,omitempty"`
	Attachments    []Attachment            `json:"attachments,omitempty"`
	AttachmentText string `json:"-"`
	Ephemeral      bool   `json:"-"`
	Relay          bool   `json:"-"`
	Images     []string   `json:"images,omitempty"`
	ToolCallID string     `json:"toolCallID,omitempty"`
	ToolName   string     `json:"toolName,omitempty"`
	Name       string     `json:"name,omitempty"`
	SummaryAt  *int       `json:"summaryAt,omitempty"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	StopReason dialect.StopReason `json:"stopReason,omitempty"`
	RawStopReason string `json:"rawStopReason,omitempty"`
	MsgID      string     `json:"msg_id,omitempty"`
	ReplyTo    string     `json:"reply_to,omitempty"`
	RunID      string     `json:"run_id,omitempty"`
	Lane       string     `json:"lane,omitempty"`
	CompanionID    string     `json:"companion_id,omitempty"`
	Mentions   []string   `json:"mentions,omitempty"`
	Epoch      int        `json:"epoch,omitempty"`
	RangeStart int        `json:"range_start,omitempty"`
	RangeEnd   int        `json:"range_end,omitempty"`
	PinnedFacts []string  `json:"pinned_facts,omitempty"`
	ArchivedThrough int  `json:"archived_through,omitempty"`
}

func cloneMessage(m Message) Message {
	m.Images = append([]string(nil), m.Images...)
	m.ThinkingBlocks = append([]dialect.ThinkingBlock(nil), m.ThinkingBlocks...)
	m.Attachments = append([]Attachment(nil), m.Attachments...)
	m.Mentions = append([]string(nil), m.Mentions...)
	m.PinnedFacts = append([]string(nil), m.PinnedFacts...)
	if m.SummaryAt != nil {
		cut := *m.SummaryAt
		m.SummaryAt = &cut
	}
	m.ToolCalls = append([]ToolCall(nil), m.ToolCalls...)
	for i := range m.ToolCalls {
		m.ToolCalls[i].Input = append(json.RawMessage(nil), m.ToolCalls[i].Input...)
	}
	return m
}

// IsConversation reports whether a message is a user, assistant or tool message.
func (m Message) IsConversation() bool {
	return m.Role == "user" || m.Role == "assistant" || m.Role == "tool"
}

func containsAttachmentPath(text, path string) bool {
	if path == "" {
		return false
	}
	return strings.Contains(text, path) || strings.Contains(text, fmt.Sprintf("%q", path))
}

// ModelTextOptions controls how attachment guidance is rendered for the active model.
type ModelTextOptions struct {
	// AcceptsImages reports whether the active model natively accepts image inputs.
	AcceptsImages bool
	// CanInspectImages reports whether an inspect_image fallback tool is available
	// when AcceptsImages is false.
	CanInspectImages bool
	// Historical marks a message from a prior completed turn rather than the
	// current user turn.
	Historical bool
}

// ModelText includes transient inline attachments and keeps restored attachments
// useful by pointing at their local files. Callers with model capability context
// should prefer ModelTextWith.
func (m Message) ModelText() string {
	return m.ModelTextWith(ModelTextOptions{
		AcceptsImages:    false,
		CanInspectImages: true,
		Historical:       false,
	})
}

// ModelTextWith renders message text according to the active model's vision
// capabilities and whether the message belongs to a prior completed turn.
func (m Message) ModelTextWith(opts ModelTextOptions) string {
	if len(m.Attachments) == 0 && m.AttachmentText == "" {
		return m.Content
	}
	text := m.Content
	hasImageAttachment := false
	for _, file := range m.Attachments {
		if file.IsImage() {
			hasImageAttachment = true
			break
		}
	}
	appendImageHint := func(path string) {
		if len(m.Images) > 0 || opts.AcceptsImages || opts.Historical || !opts.CanInspectImages {
			return
		}
		if !containsAttachmentPath(text, path) {
			text += fmt.Sprintf("\n\n图片附件 %q。当前模型仅支持文本输入，如需查看图片内容，请调用 inspect_image 工具并传入该 path。", path)
		}
	}
	if m.AttachmentText != "" {
		text = strings.TrimSpace(text + "\n\n" + m.AttachmentText)
		for _, file := range m.Attachments {
			if file.IsImage() {
				appendImageHint(file.Path)
			}
		}
	} else {
		for _, file := range m.Attachments {
			if file.IsImage() {
				appendImageHint(file.Path)
				continue
			}
			text += fmt.Sprintf("\n\n附件 %q。如需查看，请使用 read 工具。", file.Path)
		}
	}
	text = strings.TrimSpace(text)
	if text == "" && hasImageAttachment && len(m.Images) == 0 {
		return ImagePlaceholder
	}
	return text
}

// DropImages leaves a valid text message for providers that reject images.
func (m *Message) DropImages() {
	if len(m.Images) != 0 && strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 && strings.TrimSpace(m.AttachmentText) == "" {
		m.Content = ImagePlaceholder
	}
	m.Images = nil
}
