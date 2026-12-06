// Package digest hashes lists of strings.
package digest

import (
	"crypto/sha256"
	"strconv"
)

// Fields returns the SHA-256 of fields, each written after its length.
// Two different lists are never written alike, whatever their fields
// hold: a field cannot run into the next or stand for a boundary, as text
// that is only concatenated, or joined with a separator the text may
// hold, can. A list of lists is written with each list's length as a
// field before it.
func Fields(fields ...string) [sha256.Size]byte {
	h := sha256.New()
	for _, f := range fields {
		h.Write([]byte(strconv.Itoa(len(f)) + ":"))
		h.Write([]byte(f))
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}
