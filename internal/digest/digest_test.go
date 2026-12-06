package digest

import "testing"

// Lists that write the same text when concatenated, or joined with a
// separator one of them holds, are different lists.
func TestDifferentListsHaveDifferentDigests(t *testing.T) {
	t.Parallel()
	lists := [][]string{
		{"ab", "c"}, {"a", "bc"}, {"abc"}, {"abc", ""}, {"", "abc"},
		{"a\x00", "b"}, {"a", "\x00b"}, {"1:a"}, {"1:a", ""},
	}
	seen := map[[32]byte][]string{}
	for _, l := range lists {
		d := Fields(l...)
		if other, ok := seen[d]; ok {
			t.Fatalf("%q and %q have one digest", l, other)
		}
		seen[d] = l
	}
}
