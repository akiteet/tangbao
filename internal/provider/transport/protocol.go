package transport

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"strings"

	"tangbao/agent/dialect"
)

type protocol string

const (
	chatProtocol      protocol = "/chat/completions"
	messagesProtocol  protocol = "/messages"
	responsesProtocol protocol = "/responses"
)

func generationProtocol(kind string) (protocol, error) {
	switch kind {
	case "", "custom", "chat-completions":
		return chatProtocol, nil
	case "messages":
		return messagesProtocol, nil
	case "responses", "codex-oauth":
		return responsesProtocol, nil
	default:
		return "", errors.New("未知的供应商协议")
	}
}

func (p protocol) decoder(kind string) dialect.StreamDialect {
	switch p {
	case responsesProtocol:
		return &dialect.Responses{Codex: kind == "codex-oauth"}
	case messagesProtocol:
		return &dialect.Messages{}
	default:
		return &dialect.ChatCompletions{}
	}
}

func (p protocol) endpoint(baseURL string, models bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", errors.New("供应商接口地址无效")
	}
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	if prefix == "" {
		prefix = "/v1"
	}
	for _, suffix := range []string{string(chatProtocol), string(messagesProtocol), string(responsesProtocol), "/models"} {
		if strings.HasSuffix(prefix, suffix) {
			if suffix != string(p) && !(models && suffix == "/models") {
				return "", errors.New("所选协议与接口地址冲突，请修改接口地址")
			}
			prefix = strings.TrimSuffix(prefix, suffix)
			// A full endpoint has an explicit path, including at the host root.
			break
		}
	}
	resource := string(p)
	if models {
		resource = "/models"
	}
	u.RawPath = prefix + resource
	path, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return "", errors.New("供应商接口地址无效")
	}
	u.Path = path
	return u.String(), nil
}

var errProtocolMismatch = errors.New("所选协议与响应不符")

func eventStreamType(contentType string) bool {
	media, _, err := mime.ParseMediaType(contentType)
	return err == nil && media == "text/event-stream"
}

// Validate the wire envelope before the dialect sees a data frame. A valid
// partial stream retains its normal interruption or provider error.
func (p protocol) responseStream(kind string, body io.Reader, status int) dialect.EventStream {
	if kind == "codex-oauth" {
		return codexResponseStream(body, status)
	}
	return func(handle func(string) error) (int, error) {
		seen := false
		skipped, err := dialect.ReadSSE(body)(func(data string) error {
			if !p.acceptsEvent(data) {
				return errProtocolMismatch
			}
			seen = true
			return handle(data)
		})
		if err == nil && !seen {
			return skipped, errProtocolMismatch
		}
		return skipped, err
	}
}

// Codex requests always ask for SSE. Some intermediaries omit the media type.
// Read under the same idle watchdog as the decoder and leave SSE framing
// (including Codex metadata events) to the regular Responses decoder.
func codexResponseStream(body io.Reader, status int) dialect.EventStream {
	return func(handle func(string) error) (int, error) {
		r := bufio.NewReader(body)
		for {
			c, _, err := r.ReadRune()
			if err == io.EOF {
				return 0, fmt.Errorf("Codex 返回空响应（HTTP %d）", status)
			}
			if err != nil {
				return 0, err
			}
			switch c {
			case '\uFEFF', ' ', '\t', '\r', '\n':
				continue
			case '<':
				return 0, fmt.Errorf("Codex 返回 HTML/XML 页面（HTTP %d）", status)
			case '{', '[':
				return 0, fmt.Errorf("Codex 返回 JSON 正文，缺少 Responses 事件流（HTTP %d）", status)
			default:
				_ = r.UnreadRune()
				return dialect.ReadSSE(r)(handle)
			}
		}
	}
}

func (p protocol) acceptsEvent(data string) bool {
	if data == "[DONE]" {
		return p == chatProtocol
	}
	var frame struct {
		Type    string
		Choices json.RawMessage
		Usage   json.RawMessage
		Error   json.RawMessage
	}
	if json.Unmarshal([]byte(data), &frame) != nil {
		return false
	}
	switch p {
	case chatProtocol:
		return (len(frame.Choices) > 0 && frame.Choices[0] == '[') || (len(frame.Usage) > 0 && frame.Type == "") || len(frame.Error) > 0
	case responsesProtocol:
		return strings.HasPrefix(frame.Type, "response.") || frame.Type == "error"
	case messagesProtocol:
		return strings.HasPrefix(frame.Type, "message_") || strings.HasPrefix(frame.Type, "content_block_") || frame.Type == "ping" || frame.Type == "error"
	}
	return false
}
