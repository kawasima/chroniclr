package corpus

import (
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

// A directory whose files changed but cannot be listed, such as a nested
// repository that is gone, is in a scope when some file under it could be.
func TestADirectoryIsInAScopeThatReachesIntoIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		include, exclude []string
		dir              string
		in               bool
	}{
		{[]string{"nested/src/**"}, nil, "nested/", true},
		{[]string{"nested/src/*.java"}, nil, "nested/", true},
		{[]string{"*/src/**"}, nil, "nested/", true},
		{[]string{"**/*.java"}, nil, "nested/", true},
		{[]string{"nested/**"}, nil, "nested/src/", true},
		{[]string{"{nested,other}/x"}, nil, "nested/", true},
		{[]string{"other/**"}, nil, "nested/", false},
		{[]string{"nested"}, nil, "nested/", false},
		{[]string{"nested/a/b"}, nil, "nested/c/", false},
		{[]string{"**"}, []string{"nested/**"}, "nested/", false},
		{[]string{"**"}, []string{"**"}, "nested/", false},
		{[]string{"**"}, []string{"n*/**"}, "nested/src/", false},
		{[]string{"**"}, []string{"nested/src/**"}, "nested/", true},
		{[]string{"**"}, []string{"nested/*.java"}, "nested/", true},
		// The whole tree, whose earlier commit is gone.
		{[]string{"a/b.go"}, nil, "./", true},
		{[]string{"**"}, []string{"a/**"}, "./", true},
		{[]string{"**"}, []string{"**"}, "./", false},
	} {
		_, in := MatchScope(decision.Scope{Include: c.include, Exclude: c.exclude}, c.dir)
		if in != c.in {
			t.Errorf("%v excluding %v, %s: in=%v, want %v", c.include, c.exclude, c.dir, in, c.in)
		}
	}
}
