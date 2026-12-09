package codeverify

import (
	"fmt"
	"strings"
)

// BuildFixPromptQuote formats a verification failure and user-selected log
// excerpt into a structured Markdown reference ready to hand to a coding agent.
func BuildFixPromptQuote(res RunResult, selectedExcerpt string) string {
	fpSummary := strings.TrimSpace(res.EndFingerprint.Summary)
	if fpSummary == "" {
		fpSummary = strings.TrimSpace(res.StartFingerprint.Summary)
	}
	if fpSummary == "" {
		fpSummary = "unavailable"
	}

	excerpt := strings.TrimSpace(selectedExcerpt)
	if excerpt == "" {
		excerpt = strings.TrimSpace(res.OutputPreview)
	}

	var b strings.Builder
	b.WriteString("### Verification Failure Reference\n")
	fmt.Fprintf(&b, "- **Run ID**: `%s`\n", res.RunID)
	fmt.Fprintf(&b, "- **Command**: `%s`\n", res.Command)
	fmt.Fprintf(&b, "- **Cwd**: `%s`\n", res.Cwd)
	fmt.Fprintf(&b, "- **Exit Code**: `%d` (`%s`)\n", res.ExitCode, res.Status)
	if res.CodeChangedDuringRun {
		fmt.Fprintf(&b, "- **Code Fingerprint**: `%s` (code changed during run)\n", fpSummary)
	} else {
		fmt.Fprintf(&b, "- **Code Fingerprint**: `%s`\n", fpSummary)
	}
	if excerpt != "" {
		b.WriteString("\n**Selected Failure Excerpt**:\n```text\n")
		b.WriteString(excerpt)
		b.WriteString("\n```\n")
	}
	return b.String()
}
