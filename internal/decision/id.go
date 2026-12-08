package decision

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// Kind is the one-letter prefix that tells which record type an ID names.
type Kind byte

const (
	KindQuestion   Kind = 'Q'
	KindDecision   Kind = 'D'
	KindReframing  Kind = 'R'
	KindWithdrawal Kind = 'W'
	KindAnnotation Kind = 'A'
	// KindExamination records that a source outside the corpus, such as an
	// issue, was examined at a revision, and what came of it.
	KindExamination Kind = 'X'
)

// IDAlphabet is Crockford Base32.
const IDAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// IDLength is the number of Base32 characters after the "<kind>-" prefix (60 bits).
const IDLength = 12

// NewID returns a random ID such as "D-7K3F9Q2M8X4C".
func NewID(kind Kind) (string, error) {
	buf := make([]byte, IDLength)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	var b strings.Builder
	b.WriteByte(byte(kind))
	b.WriteByte('-')
	for _, v := range buf {
		b.WriteByte(IDAlphabet[v&31])
	}
	return b.String(), nil
}

// ParseID reports the kind of a well-formed ID.
func ParseID(id string) (Kind, bool) {
	if len(id) != IDLength+2 || id[1] != '-' {
		return 0, false
	}
	k := Kind(id[0])
	switch k {
	case KindQuestion, KindDecision, KindReframing, KindWithdrawal, KindAnnotation, KindExamination:
	default:
		return 0, false
	}
	for i := 2; i < len(id); i++ {
		if !strings.ContainsRune(IDAlphabet, rune(id[i])) {
			return 0, false
		}
	}
	return k, true
}
