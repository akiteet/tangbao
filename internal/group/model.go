package group

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"tangbao/agent"
	"tangbao/internal/events"
	"tangbao/internal/sessionlog"
)

type BaoziID = string

const (
	SenderUser        = "user"
	SenderSystem      = "system"
	DefaultMaxRelay   = 6
	DefaultRecentMsgs = 12
	DefaultTurnBudget = 32000

	RoutingAdmin       = "admin"
	RoutingMentionOnly = "mention_only"
	RoutingAllMembers  = "all"
)

var groupIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func ValidGroupID(id string) bool {
	return groupIDPattern.MatchString(id)
}

// Group represents a multi-Baozi collaborative group.
type Group struct {
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	Members              []BaoziID `json:"members"`
	SharedContext        string    `json:"shared_context,omitempty"`
	Instructions         string    `json:"instructions,omitempty"`
	WorkingDir           string    `json:"working_dir,omitempty"`
	RoutingMode          string    `json:"routing_mode,omitempty"`
	MaxRelayDepth        int       `json:"max_relay_depth,omitempty"`
	MaxRespondersPerTurn int       `json:"max_responders_per_turn,omitempty"`
	MaxTurnTokens        int       `json:"max_turn_tokens,omitempty"`
	RecentWindow         int       `json:"recent_window,omitempty"`
	AdminID              BaoziID   `json:"admin_id"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at,omitempty"`
	SummarizedCount      int       `json:"summarized_count,omitempty"`
	Summary              string    `json:"summary,omitempty"`
}

func (g Group) Validate() error {
	if g.MaxRelayDepth < 0 || g.MaxRelayDepth > 16 {
		return errors.New("群组接力次数应为 1 至 16，或留空使用默认值")
	}
	if g.MaxRespondersPerTurn < 0 || g.MaxRespondersPerTurn > 16 {
		return errors.New("单轮最多回复数应为 1 至 16，或留空不限制")
	}
	if g.MaxTurnTokens < 0 || g.MaxTurnTokens > 500000 {
		return errors.New("单轮 Token 预算应为 1 至 500000，或留空使用默认值")
	}
	if g.RecentWindow < 0 || g.RecentWindow > 64 {
		return errors.New("群组上下文窗口应为 1 至 64 条，或留空使用默认值")
	}
	switch g.RoutingMode {
	case "", RoutingAdmin, RoutingMentionOnly, RoutingAllMembers:
	default:
		return errors.New("不支持的群组路由模式")
	}
	if !ValidGroupID(g.ID) {
		return errors.New("invalid group id")
	}
	if strings.TrimSpace(g.Name) == "" {
		return errors.New("group name is required")
	}
	if len(g.Members) == 0 {
		return errors.New("group must contain at least one member")
	}
	hasAdmin := false
	seen := make(map[BaoziID]bool)
	for _, m := range g.Members {
		if strings.TrimSpace(m) == "" {
			return errors.New("member id cannot be empty")
		}
		if seen[m] {
			return errors.New("duplicate member in group")
		}
		seen[m] = true
		if m == g.AdminID {
			hasAdmin = true
		}
	}
	if !hasAdmin {
		return errors.New("group admin must be one of the members")
	}
	return nil
}

// GroupMessage represents a single message in a group chat.
type GroupMessage struct {
	Attachments  []agent.Attachment        `json:"attachments,omitempty"`
	Usage        *sessionlog.UsageDetail   `json:"usage,omitempty"`
	MsgID        string                    `json:"msg_id"`
	GroupID      string                    `json:"group_id"`
	Sender       string                    `json:"sender"` // "user", "system", or BaoziID
	Role         string                    `json:"role"`   // "user", "assistant", "system"
	Content      string                    `json:"content"`
	Reasoning    string                    `json:"reasoning,omitempty"`
	Mentions     []BaoziID                 `json:"mentions,omitempty"`
	ReplyTo      string                    `json:"reply_to,omitempty"`
	RunID        string                    `json:"run_id,omitempty"`
	RelayDepth   int                       `json:"relay_depth,omitempty"`
	InputTokens  int                       `json:"input_tokens,omitempty"`
	OutputTokens int                       `json:"output_tokens,omitempty"`
	StopReason   string                    `json:"stop_reason,omitempty"`
	CreatedAt    time.Time                 `json:"created_at"`
	Tools        []sessionlog.ToolActivity `json:"tools,omitempty"`
	Widgets      []events.WidgetRef        `json:"widgets,omitempty"`
	ADEAction    *events.ADEActionRecord   `json:"ade_action,omitempty"`
}

// TurnRequest carries parameters for executing one turn of a member Baozi in the group.
type TurnRequest struct {
	Input          agent.Message // Transient attachment payload for the current user turn.
	Group          Group
	TargetBaozi    BaoziID
	TriggerMessage GroupMessage
	RecentMessages []GroupMessage
	Summary        string
	Depth          int
}

// TurnResult captures the output of executing one member Baozi.
type TurnResult struct {
	Usage        *sessionlog.UsageDetail
	Content      string
	Reasoning    string
	Mentions     []BaoziID
	InputTokens  int
	OutputTokens int
	StopReason   string
	RunID        string
	Tools        []sessionlog.ToolActivity
	Widgets      []events.WidgetRef
}

// TurnRunner is an interface for driving single-turn execution of a Baozi in the group.
type TurnRunner interface {
	RunTurn(ctx context.Context, req TurnRequest, onDelta func(text string)) (TurnResult, error)
}

// TurnRunnerFunc is an adapter allowing a plain function to act as TurnRunner.
type TurnRunnerFunc func(ctx context.Context, req TurnRequest, onDelta func(text string)) (TurnResult, error)

func (f TurnRunnerFunc) RunTurn(ctx context.Context, req TurnRequest, onDelta func(text string)) (TurnResult, error) {
	return f(ctx, req, onDelta)
}

// MemberStopper stops an active run for a specific Baozi in a group.
type MemberStopper func(groupID string, baoziID BaoziID)
