// Package render turns query results into text for agents and people.
package render

import (
	"fmt"
	"regexp"
	"strings"
)

// ReceiptPrefix starts the last line of every explain output. A hook that
// sees this line in a successful tool result knows the agent received the
// explanation with that content hash. The line is last so that output cut
// short anywhere carries no receipt.
const ReceiptPrefix = "Chroniclr-Explain-Receipt:"

var receiptRE = regexp.MustCompile(`^Chroniclr-Explain-Receipt: (D-[0-9A-HJKMNP-TV-Z]{12}) (sha256:[0-9a-f]{64})$`)

// Receipt identifies one delivered explanation.
type Receipt struct {
	DecisionID  string
	ContentHash string
}

// FormatReceipt returns the receipt line without a trailing newline.
func FormatReceipt(r Receipt) string {
	return fmt.Sprintf("%s %s %s", ReceiptPrefix, r.DecisionID, r.ContentHash)
}

// ParseReceipt accepts only a complete explain output: the first line is the
// heading of the decision and the last line is its receipt. Output that was
// cut, filtered (| tail, | grep) or wrapped in other output carries none, and
// a receipt line written inside a record's text is not at the end.
func ParseReceipt(stdout string) (Receipt, bool) {
	text := strings.TrimRight(stdout, "\r\n")
	first, rest, ok := strings.Cut(text, "\n")
	if !ok {
		return Receipt{}, false
	}
	last := rest
	if i := strings.LastIndexByte(rest, '\n'); i >= 0 {
		last = rest[i+1:]
	}
	m := receiptRE.FindStringSubmatch(strings.TrimRight(last, "\r"))
	if m == nil || !strings.HasPrefix(first, "# "+m[1]+": ") {
		return Receipt{}, false
	}
	return Receipt{DecisionID: m[1], ContentHash: m[2]}, true
}
