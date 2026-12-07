package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/render"
)

// A request for explain written by hand can leave out the condition on
// which its receipt counts, as the notice that decisions cover a file did
// (#14). Every request goes through explainCommand.
func TestExplainIsAskedForOnlyThroughExplainCommand(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if strings.Contains(string(b), "func explainCommand(") {
			want = 1
		}
		if got := strings.Count(string(b), `Cmd("explain")+" <ID>"`); got != want {
			t.Errorf("%s builds the explain command %d time(s), want %d: ask for explain with explainCommand", f, got, want)
		}
	}
}

func TestExplainCommandSaysHowToRunIt(t *testing.T) {
	var inv render.Invocation
	for _, which := range []string{"", "for each one"} {
		got := explainCommand(inv, which)
		if !strings.Contains(got, "as a command of its own, with nothing piped or chained") || !strings.Contains(got, which) {
			t.Errorf("explainCommand(%q) = %q", which, got)
		}
	}
}
