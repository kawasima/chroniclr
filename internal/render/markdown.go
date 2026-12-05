package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/kawasima/chroniclr/internal/query"
)

// Explain writes the explanation as Markdown and ends with the receipt line.
func Explain(w io.Writer, e *query.Explanation) error {
	d := e.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", d.ID)
	fmt.Fprintf(&b, "Force: %s\n", d.Force)
	if d.Question != "" {
		fmt.Fprintf(&b, "Question: %s\n", d.Question)
	}
	fmt.Fprintf(&b, "Scope: %s", strings.Join(d.Scope.Include, ", "))
	if len(d.Scope.Exclude) > 0 {
		fmt.Fprintf(&b, " (excluding %s)", strings.Join(d.Scope.Exclude, ", "))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "Recorded: %s by %s\n\n", d.Recorded.At, d.Recorded.By)
	fmt.Fprintf(&b, "## Decision\n\n%s\n\n", strings.TrimRight(d.Statement, "\n"))
	b.WriteString(FormatReceipt(Receipt{DecisionID: d.ID, ContentHash: e.ContentHash()}))
	b.WriteString("\n")
	_, err := io.WriteString(w, b.String())
	return err
}
