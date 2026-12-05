// Package render turns query results into text for agents and people.
package render

import (
	"fmt"
	"regexp"
)

// ReceiptPrefix starts the last line of every explain output. A hook that
// sees this line in a successful tool result knows the agent received the
// explanation with that content hash. The line is last so that output cut
// short anywhere carries no receipt.
const ReceiptPrefix = "Chroniclr-Explain-Receipt:"

var receiptRE = regexp.MustCompile(`(?m)^Chroniclr-Explain-Receipt: (D-[0-9A-HJKMNP-TV-Z]{12}) (sha256:[0-9a-f]{64})\r?$`)

// Receipt identifies one delivered explanation.
type Receipt struct {
	DecisionID  string
	ContentHash string
}

// FormatReceipt returns the receipt line without a trailing newline.
func FormatReceipt(r Receipt) string {
	return fmt.Sprintf("%s %s %s", ReceiptPrefix, r.DecisionID, r.ContentHash)
}

// ParseReceipts finds every receipt line in text.
func ParseReceipts(text string) []Receipt {
	var out []Receipt
	for _, m := range receiptRE.FindAllStringSubmatch(text, -1) {
		out = append(out, Receipt{DecisionID: m[1], ContentHash: m[2]})
	}
	return out
}
