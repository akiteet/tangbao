package codediff

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// HashSnippet returns a normalized SHA-256 hex digest of a code snippet.
func HashSnippet(snippet string) string {
	norm := normalizeNewlines(snippet)
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// ReanchorComment attempts to re-attach a saved review comment to currentContent.
//   - Exact match at original [StartLine..EndLine] -> AnchorExact
//   - Unique match at a shifted line range         -> AnchorRelocated
//   - Multiple ambiguous matches or missing/edited -> AnchorStale (never mis-attaches)
func ReanchorComment(input AnchorInput, currentContent string) AnchorResult {
	normSnippet := normalizeNewlines(input.Snippet)
	snippetLines := splitAnchorLines(normSnippet)
	contentLines := splitAnchorLines(normalizeNewlines(currentContent))

	if len(snippetLines) == 0 {
		return AnchorResult{
			State:           AnchorStale,
			OriginalSnippet: input.Snippet,
			Reason:          "empty snippet cannot be anchored",
		}
	}

	// 1. Check exact match at the original 1-indexed line range.
	if input.StartLine >= 1 && input.EndLine >= input.StartLine && input.EndLine <= len(contentLines) {
		origSlice := strings.Join(contentLines[input.StartLine-1:input.EndLine], "\n")
		if origSlice == normSnippet || (input.SnippetHash != "" && HashSnippet(origSlice) == input.SnippetHash) {
			return AnchorResult{
				State:           AnchorExact,
				NewStartLine:    input.StartLine,
				NewEndLine:      input.EndLine,
				OriginalSnippet: input.Snippet,
			}
		}
	}

	// 2. Search for exact snippet matches anywhere in currentContent.
	window := len(snippetLines)
	var matches []int
	for i := 0; i+window <= len(contentLines); i++ {
		candidate := strings.Join(contentLines[i:i+window], "\n")
		if candidate == normSnippet {
			matches = append(matches, i+1) // 1-indexed start line
		}
	}

	if len(matches) == 1 {
		start := matches[0]
		return AnchorResult{
			State:           AnchorRelocated,
			NewStartLine:    start,
			NewEndLine:      start + window - 1,
			OriginalSnippet: input.Snippet,
			Reason:          fmt.Sprintf("relocated from L%d-L%d to L%d-L%d", input.StartLine, input.EndLine, start, start+window-1),
		}
	}

	if len(matches) > 1 {
		return AnchorResult{
			State:           AnchorStale,
			OriginalSnippet: input.Snippet,
			Reason:          fmt.Sprintf("ambiguous: %d matching occurrences found", len(matches)),
		}
	}

	return AnchorResult{
		State:           AnchorStale,
		OriginalSnippet: input.Snippet,
		Reason:          "snippet modified or deleted",
	}
}

// BuildReviewHandoffPrompt formats a batch of selected review comments into a
// clean, explicit Markdown prompt for handing off to tangma or an external ACP
// review/implementation session.
func BuildReviewHandoffPrompt(comments []ReviewCommentItem, scope DiffScope, verifySummary string) string {
	var b strings.Builder
	b.WriteString("### Review Comments Handoff\n")
	if scope != "" {
		fmt.Fprintf(&b, "- **Diff Scope**: `%s`\n", scope)
	}
	if strings.TrimSpace(verifySummary) != "" {
		fmt.Fprintf(&b, "- **Verification Summary**: %s\n", strings.TrimSpace(verifySummary))
	}
	fmt.Fprintf(&b, "- **Comments**: %d\n\n", len(comments))

	for i, c := range comments {
		loc := c.FilePath
		if c.StartLine > 0 {
			if c.EndLine > c.StartLine {
				loc = fmt.Sprintf("%s:L%d-L%d", c.FilePath, c.StartLine, c.EndLine)
			} else {
				loc = fmt.Sprintf("%s:L%d", c.FilePath, c.StartLine)
			}
		}
		header := fmt.Sprintf("%d. `%s`", i+1, loc)
		if c.AnchorState == AnchorStale {
			header += " [stale anchor — verify against original snippet]"
		}
		b.WriteString(header + "\n")
		if strings.TrimSpace(c.Snippet) != "" {
			b.WriteString("```text\n")
			b.WriteString(strings.TrimRight(normalizeNewlines(c.Snippet), "\n"))
			b.WriteString("\n```\n")
		}
		fmt.Fprintf(&b, "**Feedback**: %s\n\n", strings.TrimSpace(c.Body))
	}
	return b.String()
}

func normalizeNewlines(s string) string {
	return strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

func splitAnchorLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
