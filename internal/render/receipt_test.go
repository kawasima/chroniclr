package render

import (
	"strings"
	"testing"
)

const hash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestReceiptRoundTrip(t *testing.T) {
	r := Receipt{DecisionID: "D-7K3F9Q2M8X4C", ContentHash: hash}
	got := ParseReceipts("body\n" + FormatReceipt(r) + "\n")
	if len(got) != 1 || got[0] != r {
		t.Fatalf("got %v", got)
	}
}

func TestReceiptNotFoundInTruncatedOrQuotedOutput(t *testing.T) {
	line := FormatReceipt(Receipt{DecisionID: "D-7K3F9Q2M8X4C", ContentHash: hash})
	for name, text := range map[string]string{
		"cut inside line": "body\n" + line[:len(line)-5],
		"head only":       "body\n",
		"echoed":          "echo '" + line + "'",
		"indented":        "  " + line,
	} {
		if got := ParseReceipts(text); len(got) != 0 {
			t.Errorf("%s: found %v", name, got)
		}
	}
	if !strings.HasPrefix(line, ReceiptPrefix) {
		t.Fatal("receipt does not start with prefix")
	}
}
