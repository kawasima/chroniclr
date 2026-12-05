package render

import (
	"strings"
	"testing"
)

const hash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var receipt = Receipt{DecisionID: "D-7K3F9Q2M8X4C", ContentHash: hash}

func full(body string) string {
	return "# D-7K3F9Q2M8X4C: statement\n\n" + body + "\n" + FormatReceipt(receipt) + "\n"
}

func TestReceiptFromCompleteOutput(t *testing.T) {
	got, ok := ParseReceipt(full("body"))
	if !ok || got != receipt {
		t.Fatalf("got %v %v", got, ok)
	}
}

func TestNoReceiptFromPartialOrForeignOutput(t *testing.T) {
	line := FormatReceipt(receipt)
	other := FormatReceipt(Receipt{DecisionID: "D-0000000000B2", ContentHash: hash})
	cases := map[string]string{
		"tail -1":                              line + "\n",
		"grep":                                 "Chroniclr-Explain-Receipt: x\n" + line + "\n",
		"cut inside line":                      full("body")[:len(full("body"))-6],
		"head only":                            "# D-7K3F9Q2M8X4C: statement\n\nbody\n",
		"followed by output":                   full("body") + "more output\n",
		"preceded by output":                   "ls output\n" + full("body"),
		"indented":                             "# D-7K3F9Q2M8X4C: s\n  " + line,
		"receipt for another decision in body": "# D-7K3F9Q2M8X4C: s\n" + other + "\n",
	}
	for name, text := range cases {
		if got, ok := ParseReceipt(text); ok {
			t.Errorf("%s: accepted %v", name, got)
		}
	}
	if !strings.HasPrefix(line, ReceiptPrefix) {
		t.Fatal("receipt does not start with prefix")
	}
}
