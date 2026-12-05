// Package render turns query results into text for agents and people.
package render

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// ReceiptPrefix starts the last line of the summary explain prints.
//
// A receipt names the decision, the content hash of the explanation and the
// hash of the text before it. A hook that sees a receipt as the last line of
// a successful command's output, after exactly the text whose hash it
// carries, knows the summary reached the agent whole. Output
// that was cut, filtered or followed by other output carries no receipt.
// This guards against mistakes, not against an agent forging receipts.
const ReceiptPrefix = "Chroniclr-Explain-Receipt:"

var receiptRE = regexp.MustCompile(`^Chroniclr-Explain-Receipt: (D-[0-9A-HJKMNP-TV-Z]{12}) (sha256:[0-9a-f]{64}) payload=(sha256:[0-9a-f]{64})$`)

// Receipt identifies a delivered summary of an explanation.
type Receipt struct {
	DecisionID  string
	ContentHash string
	PayloadHash string
}

// FormatReceipt returns the receipt line without a trailing newline.
func FormatReceipt(r Receipt) string {
	return fmt.Sprintf("%s %s %s payload=%s", ReceiptPrefix, r.DecisionID, r.ContentHash, r.PayloadHash)
}

// payloadHash hashes page text as it is compared on both sides: trailing
// white space is not significant, since tools may trim it.
func payloadHash(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(text, " \t\r\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseReceipt finds the receipt on the last line of a command's output and
// checks that everything before it is exactly the page it was issued for.
func ParseReceipt(stdout string) (Receipt, bool) {
	text := strings.TrimRight(stdout, " \t\r\n")
	i := strings.LastIndexByte(text, '\n')
	if i < 0 {
		return Receipt{}, false
	}
	m := receiptRE.FindStringSubmatch(strings.TrimRight(text[i+1:], "\r"))
	if m == nil {
		return Receipt{}, false
	}
	r := Receipt{DecisionID: m[1], ContentHash: m[2], PayloadHash: m[3]}
	if payloadHash(text[:i]) != r.PayloadHash {
		return Receipt{}, false
	}
	return r, true
}
