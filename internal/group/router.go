package group

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"tangbao/agent"
	"tangbao/internal/events"
	"time"
)

// ParseMentions scans text for @name, @slug, or @all/@全体 matching group members, excluding self.
func ParseMentions(text string, members []BaoziID, memberNames map[BaoziID]string, self BaoziID) []BaoziID {
	if !strings.Contains(text, "@") || len(members) == 0 {
		return nil
	}

	type candidate struct {
		ids      []BaoziID
		token    string
		priority int
		foldCase bool
	}
	var allTargets []BaoziID
	for _, m := range members {
		if m != self {
			allTargets = append(allTargets, m)
		}
	}
	var candidates []candidate
	if len(allTargets) > 0 {
		for _, tok := range []string{"@全体成员", "@所有人", "@全体", "@all"} {
			candidates = append(candidates, candidate{
				ids:      allTargets,
				token:    tok,
				priority: 3,
				foldCase: tok == "@all",
			})
		}
	}
	for _, m := range members {
		if m == self {
			continue
		}
		name := strings.TrimSpace(memberNames[m])
		if name != "" && name != m {
			// Disambiguated display mention "@DisplayName(slug)" takes highest priority.
			candidates = append(candidates, candidate{ids: []BaoziID{m}, token: "@" + name + "(" + m + ")", priority: 2})
			candidates = append(candidates, candidate{ids: []BaoziID{m}, token: "@" + name, priority: 1})
		}
		candidates = append(candidates, candidate{ids: []BaoziID{m}, token: "@" + m, priority: 0})
	}

	// Sort candidates by token length descending (then priority) to match longest/most specific mention first.
	sort.SliceStable(candidates, func(i, j int) bool {
		if len(candidates[i].token) != len(candidates[j].token) {
			return len(candidates[i].token) > len(candidates[j].token)
		}
		return candidates[i].priority > candidates[j].priority
	})

	type matchPos struct {
		pos int
		ids []BaoziID
	}
	var matches []matchPos
	matchedRanges := make([][2]int, 0)

	overlaps := func(start, end int) bool {
		for _, r := range matchedRanges {
			if !(end <= r[0] || start >= r[1]) {
				return true
			}
		}
		return false
	}

	lowerText := strings.ToLower(text)
	for _, cand := range candidates {
		haystack := text
		needle := cand.token
		if cand.foldCase {
			haystack = lowerText
			needle = strings.ToLower(cand.token)
		}
		start := 0
		for {
			idx := strings.Index(haystack[start:], needle)
			if idx < 0 {
				break
			}
			absIdx := start + idx
			absEnd := absIdx + len(needle)
			if (absIdx == 0 || !mentionIDByte(text[absIdx-1])) && (absEnd == len(text) || !mentionIDByte(text[absEnd])) && !overlaps(absIdx, absEnd) {
				matchedRanges = append(matchedRanges, [2]int{absIdx, absEnd})
				matches = append(matches, matchPos{pos: absIdx, ids: cand.ids})
			}
			start = absEnd
		}
	}

	sort.Slice(matches, func(i, j int) bool {
		return matches[i].pos < matches[j].pos
	})

	var result []BaoziID
	seen := make(map[BaoziID]bool)
	for _, m := range matches {
		for _, id := range m.ids {
			if !seen[id] {
				seen[id] = true
				result = append(result, id)
			}
		}
	}
	return result
}

func mentionIDByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

type Config struct {
	MaxRelayDepth int
	MaxTurnTokens int
	RecentWindow  int
}

func DefaultConfig() Config {
	return Config{
		MaxRelayDepth: DefaultMaxRelay,
		MaxTurnTokens: DefaultTurnBudget,
		RecentWindow:  DefaultRecentMsgs,
	}
}

var ErrNotRunning = errors.New("group conversation is not running")

// MemberSteerer delivers a mid-turn user interjection directly into the
// currently active speaker's running session. Returning a non-nil error causes
// the group router to fall back to queueing the target on the group turn queue.
type MemberSteerer func(groupID string, baoziID BaoziID, input agent.Message) error

type Service struct {
	mu                sync.Mutex
	store             *Store
	runner            TurnRunner
	stopper           MemberStopper
	steerer           MemberSteerer
	memberNamesFn     func() map[BaoziID]string
	cfg               Config
	running           map[string]bool
	activeSpeakers    map[string]BaoziID
	cancels           map[string]context.CancelFunc
	speakerCancels    map[string]context.CancelFunc
	steers            map[string][]relayTask
	steeredMsgs       map[string][]GroupMessage
	steerEpoch          map[string]uint64
	speakerSteerEpoch   map[string]uint64
	steeredTargetsEpoch map[string]map[BaoziID]uint64
	seenSteerMsgIDs     map[string]map[string]struct{}
	inflightSteers    map[string]int
	steerIdleCh       map[string]chan struct{}
	activeCallbacks   map[string]func(GroupMessage)
}

func NewService(store *Store, runner TurnRunner, stopper MemberStopper, memberNamesFn func() map[BaoziID]string, cfg Config) *Service {
	if cfg.MaxRelayDepth <= 0 {
		cfg.MaxRelayDepth = DefaultMaxRelay
	}
	if cfg.RecentWindow <= 0 {
		cfg.RecentWindow = DefaultRecentMsgs
	}
	return &Service{
		store:             store,
		runner:            runner,
		stopper:           stopper,
		memberNamesFn:     memberNamesFn,
		cfg:               cfg,
		running:           make(map[string]bool),
		activeSpeakers:    make(map[string]BaoziID),
		cancels:           make(map[string]context.CancelFunc),
		speakerCancels:    make(map[string]context.CancelFunc),
		steers:            make(map[string][]relayTask),
		steeredMsgs:       make(map[string][]GroupMessage),
		steerEpoch:          make(map[string]uint64),
		speakerSteerEpoch:   make(map[string]uint64),
		steeredTargetsEpoch: make(map[string]map[BaoziID]uint64),
		seenSteerMsgIDs:     make(map[string]map[string]struct{}),
		inflightSteers:    make(map[string]int),
		steerIdleCh:       make(map[string]chan struct{}),
		activeCallbacks:   make(map[string]func(GroupMessage)),
	}
}

// SetMemberSteerer registers an optional callback that injects mid-turn user
// steers directly into the currently active member's running session.
func (s *Service) SetMemberSteerer(fn MemberSteerer) {
	s.mu.Lock()
	s.steerer = fn
	s.mu.Unlock()
}

func (s *Service) Store() *Store {
	return s.store
}

// AppendADEAction appends a human ADE card action record to the group's append-only log.
func (s *Service) AppendADEAction(groupID string, rec events.ADEActionRecord) (GroupMessage, error) {
	return s.store.AppendADEAction(groupID, rec)
}

func (s *Service) IsRunning(groupID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[groupID]
}

func (s *Service) ActiveSpeaker(groupID string) BaoziID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeSpeakers[groupID]
}

func (s *Service) StopAll(groupID string) {
	s.mu.Lock()
	cancel := s.cancels[groupID]
	spCancel := s.speakerCancels[groupID]
	speaker := s.activeSpeakers[groupID]
	delete(s.cancels, groupID)
	delete(s.speakerCancels, groupID)
	delete(s.activeSpeakers, groupID)
	delete(s.steers, groupID)
	s.mu.Unlock()

	if spCancel != nil {
		spCancel()
	}
	if cancel != nil {
		cancel()
	}
	if s.stopper != nil && speaker != "" {
		s.stopper(groupID, speaker)
	}
}

// SkipCurrentSpeaker interrupts only the active speaker so the group router
// continues dispatching any remaining queued members or relays.
func (s *Service) SkipCurrentSpeaker(groupID string) bool {
	s.mu.Lock()
	if !s.running[groupID] {
		s.mu.Unlock()
		return false
	}
	spCancel := s.speakerCancels[groupID]
	speaker := s.activeSpeakers[groupID]
	s.mu.Unlock()
	if spCancel == nil {
		return false
	}
	spCancel()
	if s.stopper != nil && speaker != "" {
		s.stopper(groupID, speaker)
	}
	return true
}

// Steer appends a user interjection during an active group turn, injecting
// directly into the active speaker when a MemberSteerer is configured and
// queueing any remaining or fallback targets ahead of auto-relays.
func (s *Service) Steer(groupID string, input agent.Message) error {
	userText := strings.TrimSpace(input.Content)
	if userText == "" && len(input.Attachments) == 0 && len(input.Images) == 0 {
		return errors.New("message is empty")
	}
	s.mu.Lock()
	if !s.running[groupID] {
		s.mu.Unlock()
		return ErrNotRunning
	}
	msgID := strings.TrimSpace(input.MsgID)
	if msgID == "" {
		msgID = randomID()
	}
	seen := s.seenSteerMsgIDs[groupID]
	if seen == nil {
		seen = make(map[string]struct{})
		s.seenSteerMsgIDs[groupID] = seen
	}
	if _, dup := seen[msgID]; dup {
		s.mu.Unlock()
		return nil
	}
	seen[msgID] = struct{}{}
	s.steerEpoch[groupID]++
	epoch := s.steerEpoch[groupID]
	s.inflightSteers[groupID]++
	onMsg := s.activeCallbacks[groupID]
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.inflightSteers[groupID]--
		if s.inflightSteers[groupID] <= 0 {
			delete(s.inflightSteers, groupID)
			if ch := s.steerIdleCh[groupID]; ch != nil {
				delete(s.steerIdleCh, groupID)
				close(ch)
			}
		}
		s.mu.Unlock()
	}()

	g, err := s.store.Get(groupID)
	if err != nil {
		return err
	}
	names := make(map[BaoziID]string)
	if s.memberNamesFn != nil {
		names = s.memberNamesFn()
	}
	userMentions := extractUserMentions(userText, g.Members, names)
	userMsg := GroupMessage{
		MsgID:       msgID,
		GroupID:     groupID,
		Sender:      SenderUser,
		Role:        "user",
		Content:     userText,
		Attachments: input.Attachments,
		Mentions:    userMentions,
		CreatedAt:   time.Now().UTC(),
	}
	if err := s.store.AppendMessage(userMsg); err != nil {
		return fmt.Errorf("append steer message: %w", err)
	}
	if onMsg != nil {
		onMsg(userMsg)
	}

	s.mu.Lock()
	activeSpeaker := s.activeSpeakers[groupID]
	steerer := s.steerer
	s.mu.Unlock()

	steerInput := input
	steerInput.MsgID = msgID

	var targets []BaoziID
	if len(userMentions) > 0 {
		targets = userMentions
	} else if activeSpeaker != "" && isMember(g.Members, activeSpeaker) {
		// Direct un-mentioned corrections at the active speaker; any remaining
		// members already queued in RoutingAllMembers will see the persisted
		// userMsg from the store without duplicate dispatch.
		targets = []BaoziID{activeSpeaker}
	} else if g.RoutingMode == RoutingAllMembers {
		targets = g.Members
	} else {
		admin := g.AdminID
		if admin == "" && len(g.Members) > 0 {
			admin = g.Members[0]
		}
		if admin != "" {
			targets = []BaoziID{admin}
		}
	}

	var nextTasks []relayTask
	s.mu.Lock()
	if s.steeredTargetsEpoch[groupID] == nil {
		s.steeredTargetsEpoch[groupID] = make(map[BaoziID]uint64)
	}
	for _, m := range targets {
		s.steeredTargetsEpoch[groupID][m] = epoch
	}
	s.mu.Unlock()
	for _, m := range targets {
		if m == activeSpeaker && steerer != nil {
			if err := steerer(groupID, m, steerInput); err == nil {
				s.mu.Lock()
				if s.activeSpeakers[groupID] == m && s.speakerSteerEpoch[groupID] < epoch {
					s.speakerSteerEpoch[groupID] = epoch
				}
				s.mu.Unlock()
				continue
			}
		}
		nextTasks = append(nextTasks, relayTask{
			target:          m,
			trigger:         userMsg,
			depth:           1,
			input:           steerInput,
			epoch:           epoch,
			turnAttachments: append([]agent.Attachment(nil), userMsg.Attachments...),
		})
	}

	s.mu.Lock()
	if len(nextTasks) > 0 {
		s.steers[groupID] = append(s.steers[groupID], nextTasks...)
	}
	s.steeredMsgs[groupID] = append(s.steeredMsgs[groupID], userMsg)
	s.mu.Unlock()
	return nil
}

type relayTask struct {
	target          BaoziID
	trigger         GroupMessage
	depth           int
	input           agent.Message
	epoch           uint64
	turnAttachments []agent.Attachment
}

func extractUserMentions(userText string, members []BaoziID, names map[BaoziID]string) []BaoziID {
	var addressed []string
	for _, line := range strings.Split(userText, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), ">") {
			addressed = append(addressed, line)
		}
	}
	return ParseMentions(strings.Join(addressed, "\n"), members, names, "")
}

func memberDisplayLabel(id BaoziID, names map[BaoziID]string) string {
	if name := strings.TrimSpace(names[id]); name != "" && name != id {
		return name
	}
	return "@" + id
}

// SendMessage delivers user input to the group, executes the initial target (Admin or @member),
// and carries out queued mutual @ handoffs subject to safeguards.
func (s *Service) SendMessage(
	ctx context.Context,
	groupID string,
	userText string,
	onMessage func(GroupMessage),
	onDelta func(speaker BaoziID, delta string),
) ([]GroupMessage, error) {
	return s.SendInput(ctx, groupID, agent.Message{Content: userText}, onMessage, onDelta)
}

func (s *Service) SendInput(ctx context.Context, groupID string, input agent.Message, onMessage func(GroupMessage), onDelta func(BaoziID, string)) ([]GroupMessage, error) {
	userText := strings.TrimSpace(input.Content)
	if userText == "" && len(input.Attachments) == 0 && len(input.Images) == 0 {
		return nil, errors.New("message is empty")
	}

	s.mu.Lock()
	if s.running[groupID] {
		s.mu.Unlock()
		return nil, errors.New("group conversation is busy")
	}
	s.running[groupID] = true

	runCtx, cancel := context.WithCancel(ctx)
	s.cancels[groupID] = cancel
	if onMessage != nil {
		s.activeCallbacks[groupID] = onMessage
	}
	delete(s.steers, groupID)
	delete(s.steeredMsgs, groupID)
	s.steerEpoch[groupID] = 0
	delete(s.speakerSteerEpoch, groupID)
	s.steeredTargetsEpoch[groupID] = make(map[BaoziID]uint64)
	s.seenSteerMsgIDs[groupID] = make(map[string]struct{})
	if id := strings.TrimSpace(input.MsgID); id != "" {
		s.seenSteerMsgIDs[groupID][id] = struct{}{}
	}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.cancels, groupID)
		delete(s.speakerCancels, groupID)
		delete(s.activeSpeakers, groupID)
		delete(s.steers, groupID)
		delete(s.steeredMsgs, groupID)
		delete(s.steerEpoch, groupID)
		delete(s.speakerSteerEpoch, groupID)
		delete(s.steeredTargetsEpoch, groupID)
		delete(s.seenSteerMsgIDs, groupID)
		if ch := s.steerIdleCh[groupID]; ch != nil {
			delete(s.steerIdleCh, groupID)
			close(ch)
		}
		delete(s.activeCallbacks, groupID)
		s.running[groupID] = false
		s.mu.Unlock()
		cancel()
	}()

	g, err := s.store.Get(groupID)
	if err != nil {
		return nil, err
	}

	maxRelay := s.cfg.MaxRelayDepth
	if g.MaxRelayDepth > 0 {
		maxRelay = g.MaxRelayDepth
	}
	maxTurnTokens := s.cfg.MaxTurnTokens
	if g.MaxTurnTokens > 0 {
		maxTurnTokens = g.MaxTurnTokens
	}

	names := make(map[BaoziID]string)
	if s.memberNamesFn != nil {
		names = s.memberNamesFn()
	}

	userMentions := extractUserMentions(userText, g.Members, names)
	userMsg := GroupMessage{
		MsgID:   randomID(),
		GroupID: groupID,
		Sender:  SenderUser,
		Role:    "user",
		Content: userText, Attachments: input.Attachments,
		Mentions:  userMentions,
		CreatedAt: time.Now().UTC(),
	}

	if err := s.store.AppendMessage(userMsg); err != nil {
		return nil, fmt.Errorf("append user message: %w", err)
	}
	if onMessage != nil {
		onMessage(userMsg)
	}

	var produced []GroupMessage
	produced = append(produced, userMsg)

	// Determine initial targets
	var queue []relayTask
	turnAtts := append([]agent.Attachment(nil), userMsg.Attachments...)
	if len(userMentions) > 0 {
		for _, m := range userMentions {
			queue = append(queue, relayTask{target: m, trigger: userMsg, depth: 1, input: input, turnAttachments: turnAtts})
		}
	} else if g.RoutingMode == RoutingAllMembers {
		for _, m := range g.Members {
			queue = append(queue, relayTask{target: m, trigger: userMsg, depth: 1, input: input, turnAttachments: turnAtts})
		}
	} else {
		admin := g.AdminID
		if admin == "" && len(g.Members) > 0 {
			admin = g.Members[0]
		}
		queue = append(queue, relayTask{target: admin, trigger: userMsg, depth: 1, input: input, turnAttachments: turnAtts})
	}

	totalTokens := 0
	responders := 0

	prependSteers := func(st []relayTask) {
		if len(st) == 0 {
			return
		}
		// Deduplicate steered targets (keep latest trigger per target in order)
		// and remove superseded pending queue entries for those same targets so
		// a member is never dispatched twice for the same correction.
		dedupSteers := make([]relayTask, 0, len(st))
		steeredTargets := make(map[BaoziID]int, len(st))
		for _, t := range st {
			if idx, ok := steeredTargets[t.target]; ok {
				dedupSteers[idx] = t
			} else {
				steeredTargets[t.target] = len(dedupSteers)
				dedupSteers = append(dedupSteers, t)
			}
		}
		filtered := make([]relayTask, 0, len(queue))
		for _, q := range queue {
			if _, replaced := steeredTargets[q.target]; !replaced {
				filtered = append(filtered, q)
			}
		}
		queue = append(dedupSteers, filtered...)
	}

	drainSteers := func() {
		s.mu.Lock()
		if st := s.steers[groupID]; len(st) > 0 {
			prependSteers(st)
			delete(s.steers, groupID)
		}
		if sm := s.steeredMsgs[groupID]; len(sm) > 0 {
			produced = append(produced, sm...)
			delete(s.steeredMsgs, groupID)
		}
		s.mu.Unlock()
	}

	isQueued := func(target BaoziID) bool {
		for _, q := range queue {
			if q.target == target {
				return true
			}
		}
		s.mu.Lock()
		for _, st := range s.steers[groupID] {
			if st.target == target {
				s.mu.Unlock()
				return true
			}
		}
		s.mu.Unlock()
		return false
	}

turnLoop:
	for {
		s.mu.Lock()
		if st := s.steers[groupID]; len(st) > 0 {
			prependSteers(st)
			delete(s.steers, groupID)
		}
		if sm := s.steeredMsgs[groupID]; len(sm) > 0 {
			produced = append(produced, sm...)
			delete(s.steeredMsgs, groupID)
		}
		if runCtx.Err() != nil {
			s.running[groupID] = false
			s.mu.Unlock()
			break turnLoop
		}
		if len(queue) == 0 {
			if s.inflightSteers[groupID] > 0 {
				waitCh := s.steerIdleCh[groupID]
				if waitCh == nil {
					waitCh = make(chan struct{})
					s.steerIdleCh[groupID] = waitCh
				}
				s.mu.Unlock()
				select {
				case <-waitCh:
					continue turnLoop
				case <-runCtx.Done():
					s.mu.Lock()
					s.running[groupID] = false
					s.mu.Unlock()
					break turnLoop
				}
			}
			// Atomically close admission while holding s.mu so no accepted Steer can be dropped.
			s.running[groupID] = false
			s.mu.Unlock()
			break turnLoop
		}
		s.mu.Unlock()

		task := queue[0]
		queue = queue[1:]

		// Safeguard 0: MaxRespondersPerTurn
		if g.MaxRespondersPerTurn > 0 && responders >= g.MaxRespondersPerTurn {
			notice := GroupMessage{
				MsgID:      randomID(),
				GroupID:    groupID,
				Sender:     SenderSystem,
				Role:       "system",
				Content:    fmt.Sprintf("已达到单轮最多回复数上限（%d 次），暂停后续成员回复", g.MaxRespondersPerTurn),
				RelayDepth: task.depth,
				CreatedAt:  time.Now().UTC(),
			}
			_ = s.store.AppendMessage(notice)
			if onMessage != nil {
				onMessage(notice)
			}
			produced = append(produced, notice)
			break
		}

		// Safeguard 1: MaxRelayDepth (strictly relay chain depth, independent of fan-out count)
		if task.depth > maxRelay {
			notice := GroupMessage{
				MsgID:      randomID(),
				GroupID:    groupID,
				Sender:     SenderSystem,
				Role:       "system",
				Content:    fmt.Sprintf("已达到单轮最大接力深度（%d 次），暂停后续 @ 委派", maxRelay),
				RelayDepth: task.depth,
				CreatedAt:  time.Now().UTC(),
			}
			_ = s.store.AppendMessage(notice)
			if onMessage != nil {
				onMessage(notice)
			}
			produced = append(produced, notice)
			break
		}

		// Safeguard 2: MaxTurnTokens
		if maxTurnTokens > 0 && totalTokens >= maxTurnTokens {
			notice := GroupMessage{
				MsgID:      randomID(),
				GroupID:    groupID,
				Sender:     SenderSystem,
				Role:       "system",
				Content:    fmt.Sprintf("已达到单轮 Token 预算上限（%d），停止后续接力", maxTurnTokens),
				RelayDepth: task.depth,
				CreatedAt:  time.Now().UTC(),
			}
			_ = s.store.AppendMessage(notice)
			if onMessage != nil {
				onMessage(notice)
			}
			produced = append(produced, notice)
			break
		}

		speakerCtx, speakerCancel := context.WithCancel(runCtx)
		s.mu.Lock()
		if runCtx.Err() != nil {
			s.mu.Unlock()
			speakerCancel()
			break
		}
		taskEpoch := s.steerEpoch[groupID]
		s.activeSpeakers[groupID] = task.target
		s.speakerCancels[groupID] = speakerCancel
		s.speakerSteerEpoch[groupID] = taskEpoch
		s.mu.Unlock()

		allMsgs, err := s.store.ListMessages(groupID)
		if err != nil {
			speakerCancel()
			return produced, err
		}

		// Build recent messages window
		recentWindow := s.cfg.RecentWindow
		if g.RecentWindow > 0 {
			recentWindow = g.RecentWindow
		}
		var recent []GroupMessage
		if len(allMsgs) > recentWindow {
			recent = allMsgs[len(allMsgs)-recentWindow:]
			// Roll older messages into summary if needed
			cut := len(allMsgs) - recentWindow
			if g.SummarizedCount < cut {
				older := allMsgs[max(0, g.SummarizedCount):cut]
				g.Summary = CompactHistorySummary(g.Summary, older, names)
				g.SummarizedCount = cut
				if err := s.store.Update(g); err != nil {
					speakerCancel()
					return produced, fmt.Errorf("update group summary: %w", err)
				}
			}
		} else {
			recent = allMsgs
		}
		// Ensure a late stale reply from another member cannot appear after the
		// triggering user correction in the prompt: strip the trigger from its
		// earlier slot so BuildTrailingUserPrompt places it last as authoritative.
		if task.trigger.MsgID != "" && len(recent) > 0 {
			cleaned := make([]GroupMessage, 0, len(recent))
			for _, m := range recent {
				if m.MsgID != task.trigger.MsgID {
					cleaned = append(cleaned, m)
				}
			}
			recent = cleaned
		}

		req := TurnRequest{
			Group:          g,
			TargetBaozi:    task.target,
			TriggerMessage: task.trigger,
			RecentMessages: recent,
			Summary:        g.Summary,
			Depth:          task.depth,
		}

		if task.depth == 1 {
			req.Input = task.input
		} else {
			req.Input.Relay = true
			if len(task.trigger.Attachments) > 0 {
				req.Input.Attachments = task.trigger.Attachments
			} else if len(task.turnAttachments) > 0 {
				for _, att := range task.turnAttachments {
					if att.IsImage() {
						req.Input.Attachments = append(req.Input.Attachments, att)
					}
				}
			}
		}

		var deltaCb func(string)
		if onDelta != nil {
			target := task.target
			deltaCb = func(chunk string) {
				onDelta(target, chunk)
			}
		}

		if s.runner == nil {
			speakerCancel()
			return produced, errors.New("no turn runner configured")
		}

		res, runErr := s.runner.RunTurn(speakerCtx, req, deltaCb)
		skippedSpeaker := speakerCtx.Err() != nil && runCtx.Err() == nil
		speakerCancel()
		s.mu.Lock()
		speakerEpoch := s.speakerSteerEpoch[groupID]
		selfSteerEpoch := s.steeredTargetsEpoch[groupID][task.target]
		delete(s.speakerCancels, groupID)
		delete(s.activeSpeakers, groupID)
		delete(s.speakerSteerEpoch, groupID)
		s.mu.Unlock()
		// A speaker whose own task was corrected after it started (and that did
		// not live-consume that correction) must not fan out pre-correction relays.
		selfCorrectedStale := selfSteerEpoch > taskEpoch && speakerEpoch < selfSteerEpoch

		if runCtx.Err() != nil {
			break
		}
		if skippedSpeaker {
			skipNotice := GroupMessage{
				MsgID:      randomID(),
				GroupID:    groupID,
				Sender:     SenderSystem,
				Role:       "system",
				Content:    fmt.Sprintf("已跳过 %s 的当前发言", memberDisplayLabel(task.target, names)),
				RelayDepth: task.depth,
				CreatedAt:  time.Now().UTC(),
			}
			_ = s.store.AppendMessage(skipNotice)
			if onMessage != nil {
				onMessage(skipNotice)
			}
			produced = append(produced, skipNotice)
			continue
		}
		if runErr != nil {
			if errors.Is(runErr, context.Canceled) {
				break
			}
			// Record error notice; continue to remaining members if any queued/steered.
			errNotice := GroupMessage{
				MsgID:      randomID(),
				GroupID:    groupID,
				Sender:     SenderSystem,
				Role:       "system",
				Content:    fmt.Sprintf("成员 %s 执行异常：%v", memberDisplayLabel(task.target, names), runErr),
				RelayDepth: task.depth,
				CreatedAt:  time.Now().UTC(),
			}
			_ = s.store.AppendMessage(errNotice)
			if onMessage != nil {
				onMessage(errNotice)
			}
			produced = append(produced, errNotice)
			drainSteers()
			if len(queue) > 0 {
				continue
			}
			if responders > 0 {
				break
			}
			return produced, runErr
		}

		totalTokens += res.InputTokens + res.OutputTokens
		responders++

		var replyMentions []BaoziID
		if !selfCorrectedStale {
			if res.Mentions != nil {
				replyMentions = res.Mentions
			} else {
				replyMentions = ParseMentions(res.Content, g.Members, names, task.target)
			}
		}
		replyMsg := GroupMessage{
			MsgID:      randomID(),
			GroupID:    groupID,
			Sender:     task.target,
			Role:       "assistant",
			Content:    res.Content,
			Reasoning:  res.Reasoning,
			Tools:      res.Tools,
			Widgets:    append([]events.WidgetRef(nil), res.Widgets...),
			RunID:      res.RunID,
			Mentions:   replyMentions,
			ReplyTo:    task.trigger.MsgID,
			RelayDepth: task.depth,
			Usage:      res.Usage, InputTokens: res.InputTokens,
			OutputTokens: res.OutputTokens,
			StopReason:   res.StopReason,
			CreatedAt:    time.Now().UTC(),
		}

		if err := s.store.AppendMessage(replyMsg); err != nil {
			return produced, fmt.Errorf("append assistant message: %w", err)
		}
		if onMessage != nil {
			onMessage(replyMsg)
		}
		produced = append(produced, replyMsg)

		// Queue next hops for newly mentioned members (disabled in mention_only mode,
		// suppressed when this speaker was itself corrected mid-run, and never
		// re-dispatching a target that already received a newer user steer).
		if g.RoutingMode != RoutingMentionOnly && !selfCorrectedStale {
			nextDepth := task.depth + 1
			for _, nextTarget := range replyMentions {
				s.mu.Lock()
				targetSteeredAfterStart := s.steeredTargetsEpoch[groupID][nextTarget] > taskEpoch
				s.mu.Unlock()
				if isMember(g.Members, nextTarget) && nextTarget != task.target && !targetSteeredAfterStart && !isQueued(nextTarget) {
					queue = append(queue, relayTask{
						target:          nextTarget,
						trigger:         replyMsg,
						depth:           nextDepth,
						turnAttachments: task.turnAttachments,
					})
				}
			}
		}
	}

	drainSteers()
	return produced, nil
}

func isMember(members []BaoziID, id BaoziID) bool {
	for _, m := range members {
		if m == id {
			return true
		}
	}
	return false
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
