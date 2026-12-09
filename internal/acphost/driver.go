package acphost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tangbao/acp"
	"tangbao/internal/events"
)

// redactedACPError keeps the original error available to errors.Is/As without
// exposing its potentially sensitive text to callers.
type redactedACPError struct {
	message string
	err     error
}

func (e redactedACPError) Error() string { return e.message }
func (e redactedACPError) Unwrap() error { return e.err }

func redactEngineText(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[redacted]")
}

func redactEngineFrame(frame events.Event, secret string) events.Event {
	if secret == "" {
		return frame
	}
	switch p := frame.Payload.(type) {
	case events.TextDelta:
		p.Text = redactEngineText(p.Text, secret)
		frame.Payload = p
	case events.ReasoningDelta:
		p.Text = redactEngineText(p.Text, secret)
		frame.Payload = p
	case events.UserMessageChunk:
		p.Text = redactEngineText(p.Text, secret)
		frame.Payload = p
	case events.Notice:
		p.Text = redactEngineText(p.Text, secret)
		frame.Payload = p
	case events.PlanUpdated:
		p.Entries = json.RawMessage(redactEngineText(string(p.Entries), secret))
		frame.Payload = p
	case events.EngineOutput:
		p.Text = redactEngineText(p.Text, secret)
		frame.Payload = p
	case events.ToolStarted:
		p.Output = redactEngineText(p.Output, secret)
		frame.Payload = p
	case events.ToolFinished:
		p.Output = redactEngineText(p.Output, secret)
		p.Error = redactEngineText(p.Error, secret)
		frame.Payload = p
	case events.RunFinished:
		p.Error = redactEngineText(p.Error, secret)
		frame.Payload = p
	}
	return frame
}

func (s *Service) emitFrame(frame events.Event, sink func(events.Event) error) {
	if sink == nil {
		sink = s.channelSink(nil)
	}
	if sink != nil {
		if err := sink(frame); err != nil {
			var ack *startupStageAck
			if errors.As(err, &ack) {
				return
			}
			log.Printf("acphost: frame delivery failed (type=%s)", frame.Type)
		}
	}
}

func (s *Service) emitSessionFrame(session *acpSession, frame events.Event) {
	e := &session.emitter
	e.mu.Lock()
	sink := e.sink
	e.mu.Unlock()
	frame = redactEngineFrame(frame, session.secret)
	s.mu.Lock()
	if frame.BaoziID == "" {
		frame.BaoziID = session.engineID
	}
	tabID := s.sessionTabIDLocked(session)
	var stage *startupStage
	if tabID != "" && s.startupStages != nil {
		stage = s.startupStages[session]
		if stage != nil {
			delete(s.startupStages, session)
		}
	}
	s.mu.Unlock()
	if tabID != "" {
		lock := s.frameLock(tabID)
		lock.Lock()
		defer lock.Unlock()
		if stage != nil {
			stage.flush(tabID)
		}
		s.mu.Lock()
		if s.sessionTabIDLocked(session) != tabID {
			s.mu.Unlock()
			return
		}
		frame = s.publishTaskEventLocked(tabID, frame)
		s.mu.Unlock()
	}
	if sink == nil {
		sink = s.channelSink(nil)
	}
	if sink == nil {
		session.replayMu.Lock()
		if session.replayActive && len(session.replay) < sessionReplayLimit {
			session.replay = append(session.replay, frame)
		}
		session.replayMu.Unlock()
		return
	}
	for _, pending := range session.takeReplay() {
		s.emitFrame(pending, sink)
	}
	if tabID == "" {
		if err := sink(frame); err != nil {
			var ack *startupStageAck
			if errors.As(err, &ack) {
				s.bindStartupStage(session, ack.stage)
				return
			}
			log.Printf("acphost: frame delivery failed (type=%s)", frame.Type)
		}
		return
	}
	s.emitFrame(frame, sink)
}

func (s *Service) Send(tabID, text string, frames func(events.Event) error) error {
	return s.SendWithImages(tabID, text, nil, frames)
}

func (s *Service) SendWithImages(tabID, text string, images []string, frames func(events.Event) error) error {
	return s.SendWithImagesIdentified(tabID, text, images, "", frames)
}

func (s *Service) SendWithImagesIdentified(tabID, text string, images []string, submissionID string, frames func(events.Event) error) error {
	s.mu.Lock()
	key := tabID
	if tab := s.tabs[tabID]; tab != nil {
		key = tab.key
	}
	valid := s.sessions[key] != nil && !s.closing
	s.mu.Unlock()
	return s.RunObservedSend(tabID, text, images, submissionID, valid, frames, func(wrapped func(events.Event) error) error {
		return s.sendWithImages(tabID, text, images, wrapped, true)
	})
}

// RunObservedSend wraps a turn execution with submission tracking and task
// snapshot publication without duplicating the frame/snapshot lifecycle.
func (s *Service) RunObservedSend(tabID, text string, images []string, submissionID string, validSession bool, frames func(events.Event) error, run func(func(events.Event) error) error) error {
	sink := s.channelSink(frames)
	var delivery func(events.Event) error
	if sink != nil {
		var mu sync.Mutex
		failed := false
		delivery = func(frame events.Event) error {
			mu.Lock()
			defer mu.Unlock()
			if failed {
				return nil
			}
			if err := sink(frame); err != nil {
				failed = true
				return err
			}
			return nil
		}
	}
	s.mu.Lock()
	stream := s.snapshots[tabID]
	s.mu.Unlock()
	if submissionID == "" {
		submissionID = fmt.Sprintf("submission-%d", events.NextID())
	}
	user := events.UserSubmitted{Text: text, MessageID: submissionID, Status: "submitting", Images: append([]string(nil), images...)}
	var startOnce sync.Once
	started := false
	wrapped := func(event events.Event) error {
		var sendErr error
		if delivery != nil {
			sendErr = delivery(event)
		}
		if validSession && event.Type == events.EventRunStarted && event.Seq != 0 {
			startOnce.Do(func() {
				s.mu.Lock()
				current := s.snapshots[tabID]
				if current == nil || current.StreamID != event.StreamID || (stream != nil && stream != current) {
					s.mu.Unlock()
					return
				}
				stream, started = current, true
				published := s.publishTaskEventLocked(tabID, events.Runtime(user))
				s.mu.Unlock()
				if delivery != nil {
					_ = delivery(published)
				}
			})
		}
		return sendErr
	}
	err := run(wrapped)
	if validSession {
		lock := s.frameLock(tabID)
		lock.Lock()
		defer lock.Unlock()
		s.mu.Lock()
		if current := s.snapshots[tabID]; current != nil && (stream == nil || current == stream) {
			status := "accepted"
			if err != nil {
				status = "failed"
				if errors.Is(err, context.Canceled) && current.Status == "cancelled" {
					status = "cancelled"
				}
			}
			var published events.Event
			if started {
				published = s.publishTaskEventLocked(tabID, events.Runtime(events.SubmissionUpdated{MessageID: submissionID, Status: status}))
			} else {
				user.Status = status
				current.Advance()
				current.Apply(current.Route(events.Runtime(user)))
				s.publishCheckpointLocked(current)
			}
			s.mu.Unlock()
			if published.Payload != nil {
				s.emitFrame(published, wrapped)
			}
		} else {
			s.mu.Unlock()
		}
	}
	return err
}

func (s *Service) sendWithImages(tabID, text string, images []string, frames func(events.Event) error, retry bool) error {
	s.mu.Lock()
	if s.closing {
		reason := s.closeReasonLocked()
		s.mu.Unlock()
		return reason
	}
	key := tabID
	if tab := s.tabs[tabID]; tab != nil {
		if tab.stopping {
			s.mu.Unlock()
			return errors.New("unknown engine session")
		}
		key = tab.key
	}
	session := s.sessions[key]
	if session == nil {
		s.mu.Unlock()
		return errors.New("unknown engine session")
	}
	var reclaimDone <-chan struct{}
	if session.pool != nil {
		session.pool.mu.Lock()
		reclaimDone = session.pool.reclaimDone
		session.pool.mu.Unlock()
	}
	session.activeRequests++
	session.lastActive = time.Now()
	s.mu.Unlock()
	defer func() { s.mu.Lock(); session.activeRequests--; session.lastActive = time.Now(); s.mu.Unlock() }()
	if reclaimDone != nil {
		<-reclaimDone
	}
	if session.client == nil {
		return errors.New("unknown engine session")
	}
	return s.sendACP(session, tabID, key, text, images, frames, retry)
}

const maxACPImageBytes = 20 << 20

func buildACPPromptBlocks(text string, images []string) ([]acp.PromptBlock, error) {
	if len(images) == 0 {
		return []acp.PromptBlock{{Type: "text", Text: text}}, nil
	}
	blocks := make([]acp.PromptBlock, 0, len(images)+1)
	if text != "" {
		blocks = append(blocks, acp.PromptBlock{Type: "text", Text: text})
	}
	for _, raw := range images {
		block, err := buildACPImageBlock(raw)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, block)
	}
	return blocks, nil
}

func buildACPImageBlock(raw string) (acp.PromptBlock, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return acp.PromptBlock{}, errors.New("图片附件为空")
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "data:") {
		header, payload, ok := strings.Cut(trimmed, ",")
		if !ok {
			return acp.PromptBlock{}, errors.New("无效的图片 data URL")
		}
		meta := header[len("data:"):]
		parts := strings.Split(meta, ";")
		mimeType := strings.ToLower(strings.TrimSpace(parts[0]))
		isBase64 := false
		for _, p := range parts[1:] {
			if strings.EqualFold(strings.TrimSpace(p), "base64") {
				isBase64 = true
				break
			}
		}
		if !isBase64 {
			return acp.PromptBlock{}, errors.New("仅支持 base64 编码的图片 data URL")
		}
		cleaned := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
				return -1
			}
			return r
		}, payload)
		if cleaned == "" {
			return acp.PromptBlock{}, errors.New("图片数据为空")
		}
		decoded, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(cleaned)
			if err != nil {
				return acp.PromptBlock{}, fmt.Errorf("图片 base64 解码失败: %w", err)
			}
		}
		if len(decoded) > maxACPImageBytes {
			return acp.PromptBlock{}, errors.New("图片大小超过 20MB 限制")
		}
		if mimeType == "" || !strings.HasPrefix(mimeType, "image/") {
			detected := strings.ToLower(strings.TrimSpace(http.DetectContentType(decoded)))
			if semi := strings.IndexByte(detected, ';'); semi >= 0 {
				detected = strings.TrimSpace(detected[:semi])
			}
			mimeType = detected
		}
		if !strings.HasPrefix(mimeType, "image/") {
			return acp.PromptBlock{}, fmt.Errorf("不支持的图片格式: %s", mimeType)
		}
		return acp.PromptBlock{
			Type:     "image",
			Data:     base64.StdEncoding.EncodeToString(decoded),
			MimeType: mimeType,
		}, nil
	}

	path := trimmed
	if strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return acp.PromptBlock{}, fmt.Errorf("无效的图片路径: %w", err)
		}
		path = parsed.Path
		if len(path) >= 3 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
		path = filepath.FromSlash(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return acp.PromptBlock{}, fmt.Errorf("读取图片失败: %w", err)
	}
	if info.IsDir() {
		return acp.PromptBlock{}, errors.New("图片路径是目录")
	}
	if info.Size() > maxACPImageBytes {
		return acp.PromptBlock{}, errors.New("图片大小超过 20MB 限制")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return acp.PromptBlock{}, fmt.Errorf("读取图片失败: %w", err)
	}
	if len(data) == 0 {
		return acp.PromptBlock{}, errors.New("图片文件为空")
	}
	mimeType := strings.ToLower(strings.TrimSpace(http.DetectContentType(data)))
	if semi := strings.IndexByte(mimeType, ';'); semi >= 0 {
		mimeType = strings.TrimSpace(mimeType[:semi])
	}
	if !strings.HasPrefix(mimeType, "image/") {
		if extMime := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); extMime != "" {
			if semi := strings.IndexByte(extMime, ';'); semi >= 0 {
				extMime = strings.TrimSpace(extMime[:semi])
			}
			mimeType = strings.ToLower(extMime)
		}
	}
	if !strings.HasPrefix(mimeType, "image/") {
		return acp.PromptBlock{}, fmt.Errorf("不支持的图片文件类型: %s", mimeType)
	}
	return acp.PromptBlock{
		Type:     "image",
		Data:     base64.StdEncoding.EncodeToString(data),
		MimeType: mimeType,
	}, nil
}

func (s *Service) sendACP(session *acpSession, tabID, key, text string, images []string, frames func(events.Event) error, retry bool) error {
	blocks, err := buildACPPromptBlocks(text, images)
	if err != nil {
		return err
	}
	session.sendMu.Lock()
	defer session.sendMu.Unlock()
	s.mu.Lock()
	stopped := session.stopped
	replaced := s.sessions[key] != session
	s.mu.Unlock()
	if stopped {
		return errors.New("unknown engine session")
	}
	if replaced {
		return s.sendWithImages(tabID, text, images, frames, retry)
	}
	_, generation := session.emitter.Adopt(frames, false, false, false, s.emitFrame)
	defer session.emitter.ClearSink(generation)
	session.inPrompt.Store(true)
	defer session.inPrompt.Store(false)
	defer s.waitACPUpdatesDrained(session, 2*time.Second)
	s.CommitSnapshotForStart(tabID, key, func(snapshot *events.TaskSnapshot) { snapshot.ResetRun() })
	finish := func(result events.RunFinished) { s.EmitTaskEvent(tabID, events.Runtime(result), frames) }
	cancelled := func(result events.RunFinished) events.RunFinished {
		result.Status, result.StopReason, result.Termination = events.RunStatusCancelled, events.StopReasonAborted, "cancelled"
		result.ErrorCode = events.ErrorCodeCancelled
		s.mu.Lock()
		if s.closing {
			result.CancelSource = "app_exit"
		} else if session.stopped {
			result.CancelSource = "session_close"
		} else {
			result.CancelSource = "user"
		}
		s.mu.Unlock()
		return result
	}
	engineID := session.engineID
	if engineID == "" {
		engineID = "acp"
	}
	s.EmitTaskEvent(tabID, events.Runtime(events.RunStarted{EngineID: engineID, ProviderID: session.providerID, Model: session.model}), frames)
	select {
	case <-session.client.Failed():
		if retry {
			if err := s.restartACP(key, session, frames); err == nil {
				return s.sendWithImages(tabID, text, images, frames, false)
			} else {
				message := redactEngineText(err.Error(), session.secret)
				failure := events.Failure(message, events.ErrorCodeProviderError)
				failure.Termination = message
				finish(failure)
				return errors.New(message)
			}
		}
	default:
	}
	if session.historyPrefix != "" {
		history := acp.PromptBlock{Type: "text", Text: "以下是本会话从所选消息继承的历史记录（JSON），请按角色和时间顺序作为上下文。当前请求在后续内容块。\n" + session.historyPrefix}
		blocks = append([]acp.PromptBlock{history}, blocks...)
	}
	session.promptCount++
	s.mu.Lock()
	s.promptTotalCount++
	totalPrompt := s.promptTotalCount
	s.mu.Unlock()
	log.Printf("[debug] acphost: session/prompt invocation (session_prompt_seq=%d, total_prompts=%d, session_id=%s, tab=%s)", session.promptCount, totalPrompt, session.session, tabID)
	promptCtx, cancelPrompt := context.WithCancel(context.Background())
	s.mu.Lock()
	if session.stopped || s.sessions[key] != session {
		s.mu.Unlock()
		cancelPrompt()
		finish(events.Failure("unknown engine session", events.ErrorCodeInternal))
		return errors.New("unknown engine session")
	}
	session.promptMu.Lock()
	session.promptCancel = cancelPrompt
	session.promptMu.Unlock()
	s.mu.Unlock()
	defer func() {
		session.promptMu.Lock()
		session.promptCancel = nil
		session.promptMu.Unlock()
		cancelPrompt()
	}()
	type promptResult struct {
		raw json.RawMessage
		err error
	}
	result := make(chan promptResult, 1)
	go func() {
		var raw json.RawMessage
		var err error
		if session.pool != nil {
			raw, err = session.pool.driver.Prompt(promptCtx, session.session, blocks)
		} else {
			raw, err = session.client.Prompt(promptCtx, session.session, blocks)
		}
		result <- promptResult{raw, err}
	}()
	notifications := session.client.Notifications()
	for {
		select {
		case notification, ok := <-notifications:
			if !ok {
				notifications = nil
				continue
			}
			s.emitUpdate(session, notification, frames)
		case prompt := <-result:
			if prompt.err == nil {
				session.historyPrefix = ""
			}
			for notifications != nil {
				select {
				case notification, ok := <-notifications:
					if !ok {
						notifications = nil
					} else {
						s.emitUpdate(session, notification, frames)
					}
				default:
					notifications = nil
				}
			}
			if prompt.err != nil {
				wasCancelled := errors.Is(prompt.err, context.Canceled)
				var rpcErr *acp.RPCError
				invalidSession := errors.As(prompt.err, &rpcErr) && rpcErr.Code == -32002
				failed := false
				select {
				case <-session.client.Failed():
					failed = true
				default:
				}
				if retry && !wasCancelled && !failed && invalidSession {
					if err := s.restartACP(key, session, frames); err == nil {
						return s.sendWithImages(tabID, text, images, frames, false)
					} else {
						prompt.err = err
					}
				}
				message := redactEngineText(prompt.err.Error(), session.secret)
				if !wasCancelled {
					message = enrichACPModelUnavailableError(session, message)
				}
				failure := events.Failure(message, events.ErrorCodeProviderError)
				if wasCancelled {
					failure = cancelled(failure)
				} else {
					failure.Termination = message
				}
				finish(failure)
				return redactedACPError{message: message, err: prompt.err}
			}
			var response struct {
				StopReason string `json:"stopReason"`
			}
			_ = json.Unmarshal(prompt.raw, &response)
			result := events.RunFinished{Status: events.RunStatusCompleted, StopReason: events.NormalizeStopReason(response.StopReason), ReportedStopReason: response.StopReason}
			if result.StopReason == events.StopReasonAborted {
				result = cancelled(result)
				result.ReportedStopReason = ""
			}
			finish(result)
			return nil
		}
	}
}

func (s *Service) emitUpdate(session *acpSession, notification acp.Notification, _ func(events.Event) error) {
	if notification.Method != "session/update" {
		return
	}
	session.configMu.RLock()
	previousID := ""
	derived := session.configModelCatalog
	if session.models != nil {
		previousID = session.models.CurrentModelID
	}
	session.configMu.RUnlock()
	configChanged := session.applyConfigUpdate(notification.Params)
	modeChanged := session.applyModeUpdate(notification.Params)
	if modeChanged {
		s.emitSessionFrame(session, events.Runtime(events.ModesUpdated{Modes: session.getModes()}))
	}
	if configChanged || modeChanged {
		s.emitSessionFrame(session, events.Runtime(events.ConfigUpdated{Options: session.getConfigOptions()}))
		if configChanged {
			models := session.getModels()
			session.configMu.RLock()
			changed := derived || session.configModelCatalog || (models != nil && models.CurrentModelID != previousID)
			session.configMu.RUnlock()
			if changed {
				s.emitSessionFrame(session, events.Runtime(events.ModelsUpdated{Models: models}))
			}
		}
	}
	commands, commandsChanged := session.availableCommands(notification.Params)
	if commandsChanged {
		s.emitSessionFrame(session, events.Runtime(events.CommandsUpdated{Commands: commands}))
	}
	if configChanged || commandsChanged {
		if err := s.recordCapabilities(session); err != nil {
			s.emitSessionFrame(session, events.Runtime(events.Notice{Text: "保存引擎能力失败：" + err.Error()}))
		}
	}
	if session.suppressingReplay.Load() {
		return
	}
	if session.normalizer == nil {
		session.normalizer = s.newNormalizer()
	}
	frame, valid := session.normalizer.Normalize(session.session, notification.Params)
	if valid {
		if td, ok := frame.Payload.(events.TextDelta); ok && strings.TrimSpace(td.Text) == "" && !session.inPrompt.Load() && !session.isReplaying() {
			return
		}
		if tool, ok := frame.Payload.(events.ToolFinished); ok && tool.Status == events.ToolStatusSuccess && tool.Details.Unified == "" {
			tool.Details.Unified = acpContentPatch(session.cwd, tool.Details.Fields["content"])
			frame.Payload = tool
		}
		s.emitSessionFrame(session, frame)
	}
}

// Standard ACP tool diffs contain complete old/new text and a workspace path.
// Materialize completed edits in the same format as host fs/write_text_file.
func acpContentPatch(cwd string, content json.RawMessage) string {
	var blocks []struct {
		Type string  `json:"type"`
		Path string  `json:"path"`
		Old  *string `json:"oldText"`
		New  *string `json:"newText"`
	}
	if len(content) == 0 || json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var diffs []string
	for _, b := range blocks {
		if b.Type != "diff" || b.New == nil {
			continue
		}
		path := filepath.Clean(b.Path)
		if filepath.IsAbs(path) {
			rel, err := filepath.Rel(cwd, path)
			if err != nil {
				return ""
			}
			path = rel
		}
		if path == "." || !filepath.IsLocal(path) || strings.ContainsAny(path, "\x00\r\n\t\"") {
			return ""
		}
		before := ""
		if b.Old != nil {
			before = *b.Old
		}
		diff := buildUnifiedDiff(filepath.ToSlash(path), before, b.Old != nil, *b.New)
		if diff != "" {
			diffs = append(diffs, diff)
		}
	}
	return strings.Join(diffs, "\n")
}

func enrichACPModelUnavailableError(session *acpSession, message string) string {
	lower := strings.ToLower(message)
	engineID := ""
	if session != nil {
		engineID = strings.ToLower(strings.TrimSpace(session.engineID))
	}
	if (strings.Contains(lower, "403") || strings.Contains(lower, "pricingurl") || strings.Contains(lower, "remotechat")) && (engineID == "qodercn" || engineID == "qoder") {
		return message + "\n提示：当前 QoderCN / Qoder 账号暂无可用模型额度或未开通套餐，请前往官网检查套餐额度或在终端运行 qoderclicn login 重新登录。"
	}
	if !strings.Contains(lower, "model") || (!strings.Contains(lower, "is unavailable") && !strings.Contains(lower, "is not available") && !strings.Contains(lower, "no models available")) {
		return message
	}
	emptyModels := true
	if session != nil {
		if models := session.getModels(); models != nil && len(models.AvailableModels) > 0 {
			emptyModels = false
		}
	}
	if !emptyModels && engineID != "qodercn" && engineID != "qoder" {
		return message
	}
	switch engineID {
	case "qodercn":
		return message + "\n提示：当前 QoderCN 账号未返回可用模型列表（非糖包配置问题）。请在终端运行 qoderclicn --list-models 检查账号模型权限/套餐额度（或尝试 qoderclicn login 重新登录），并在引擎设置中将 QoderCN 更新至最新版本（qoderclicn update）。"
	case "qoder":
		return message + "\n提示：当前 Qoder CLI 账号未返回可用模型列表。请在终端运行 qodercli --list-models 检查账号模型权限/额度，或运行 qodercli update 更新至最新版本。"
	default:
		if emptyModels {
			return message + "\n提示：当前引擎未返回可用模型列表，请检查该 CLI 的登录状态、账号模型权限或更新 CLI 版本。"
		}
		return message
	}
}

func (session *acpSession) takeReplay() []events.Event {
	session.replayMu.Lock()
	defer session.replayMu.Unlock()
	replay := session.replay
	session.replay = nil
	session.replayActive = false
	return replay
}
