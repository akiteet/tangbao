package codediff

import "time"

// DiffScope identifies one of the three ADE diff layers.
type DiffScope string

const (
	// ScopeTurnAttributed shows changes with provable attribution to the current turn.
	ScopeTurnAttributed DiffScope = "turn_attributed"
	// ScopeTaskBaseline shows changes relative to the task workspace's base commit.
	ScopeTaskBaseline DiffScope = "task_baseline"
	// ScopeWorkingTree shows all tracked and untracked changes in the working tree.
	ScopeWorkingTree DiffScope = "working_tree"
)

// AttributionTier classifies why a file is included in ScopeTurnAttributed.
type AttributionTier string

const (
	TierToolEvidence AttributionTier = "tool_evidence"
	TierBoundaryDiff AttributionTier = "boundary_diff"
	TierUnattributed AttributionTier = "unattributed"
)

// FileChange represents a single file entry in a diff result.
type FileChange struct {
	Path      string          `json:"path"`
	OldPath   string          `json:"oldPath,omitempty"`
	Status    string          `json:"status"` // "added", "modified", "deleted", "renamed"
	IsBinary  bool            `json:"isBinary"`
	Additions int             `json:"additions"`
	Deletions int             `json:"deletions"`
	Patch     string          `json:"patch,omitempty"`
	Tier      AttributionTier `json:"tier,omitempty"`
}

// DiffResult is the structured output of ComputeDiff.
type DiffResult struct {
	Scope             DiffScope    `json:"scope"`
	IsGit             bool         `json:"isGit"`
	Files             []FileChange `json:"files"`
	UnattributedFiles []FileChange `json:"unattributedFiles,omitempty"`
	Degraded          bool         `json:"degraded"`
	DegradedReason    string       `json:"degradedReason,omitempty"`
	BaseRef           string       `json:"baseRef,omitempty"`
	HeadRef           string       `json:"headRef,omitempty"`
}

// PlainFileSnapshot stores content/metadata for a single file in a non-Git workspace.
type PlainFileSnapshot struct {
	Size     int64  `json:"size"`
	Hash     string `json:"hash"`
	Content  string `json:"content,omitempty"`
	IsBinary bool   `json:"isBinary"`
}

// TurnBoundarySnapshot captures the repository or directory state at a turn boundary.
type TurnBoundarySnapshot struct {
	IsGit      bool                         `json:"isGit"`
	HeadCommit string                       `json:"headCommit,omitempty"`
	TreeHash   string                       `json:"treeHash,omitempty"`
	PlainFiles map[string]PlainFileSnapshot `json:"plainFiles,omitempty"`
	CapturedAt time.Time                    `json:"capturedAt"`
}

// TurnAttributionInput supplies 2-tier evidence for ScopeTurnAttributed.
type TurnAttributionInput struct {
	Cwd                   string               `json:"cwd"`
	Before                TurnBoundarySnapshot `json:"before"`
	After                 TurnBoundarySnapshot `json:"after"`
	ToolWritePaths        []string             `json:"toolWritePaths,omitempty"`
	IsolatedWorktree      bool                 `json:"isolatedWorktree"`
	ExternalEditsDetected bool                 `json:"externalEditsDetected"`
}

// DiffRequest specifies the scope and inputs for ComputeDiff.
type DiffRequest struct {
	Cwd           string                `json:"cwd"`
	Scope         DiffScope             `json:"scope"`
	BaseCommit    string                `json:"baseCommit,omitempty"`
	PlainBaseline *TurnBoundarySnapshot `json:"plainBaseline,omitempty"`
	Turn          *TurnAttributionInput `json:"turn,omitempty"`
}

// AnchorState describes the re-anchoring outcome of a review comment.
type AnchorState string

const (
	AnchorExact     AnchorState = "exact"
	AnchorRelocated AnchorState = "relocated"
	AnchorStale     AnchorState = "stale"
)

// AnchorInput describes a saved review comment anchor.
type AnchorInput struct {
	FilePath    string `json:"filePath"`
	StartLine   int    `json:"startLine"`
	EndLine     int    `json:"endLine"`
	Snippet     string `json:"snippet"`
	SnippetHash string `json:"snippetHash,omitempty"`
}

// AnchorResult reports where a review comment now attaches in current file content.
type AnchorResult struct {
	State           AnchorState `json:"state"`
	NewStartLine    int         `json:"newStartLine,omitempty"`
	NewEndLine      int         `json:"newEndLine,omitempty"`
	OriginalSnippet string      `json:"originalSnippet"`
	Reason          string      `json:"reason,omitempty"`
}

// ReviewCommentItem represents a review comment selected for agent handoff.
type ReviewCommentItem struct {
	ID          string      `json:"id"`
	FilePath    string      `json:"filePath"`
	Side        string      `json:"side,omitempty"`
	StartLine   int         `json:"startLine"`
	EndLine     int         `json:"endLine"`
	Snippet     string      `json:"snippet"`
	Body        string      `json:"body"`
	Status      string      `json:"status,omitempty"`
	AnchorState AnchorState `json:"anchorState,omitempty"`
}
