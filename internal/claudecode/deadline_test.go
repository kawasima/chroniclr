package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/testenv"
)

// Design review of PR #27: a hook that cannot have the session's lock in
// its time for it tells so in its output, and leaves the state as it was,
// which it cannot write safely. Why it could not, held or too late to try,
// depends on how soon the hook comes to the lock, and is filelock's to say
// (TestWaitSaysWhetherItTried).
func TestAHookThatCannotHaveTheLockSaysSoAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		held  bool
		event string
		// since is how long before the hook was handled it began.
		since time.Duration
	}{
		// Its time for the lock is nearly over, and another holds it.
		{"held", true, "UserPromptSubmit", lockBy - 50*time.Millisecond},
		// Its time for the lock is over, as pruning may spend it: a lock
		// nobody holds is not taken either.
		{"late", false, "SessionStart", lockBy + time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := fixture(t)
			sid := testenv.SessionID(t, "")
			fire(t, root, map[string]any{"hook_event_name": "SessionStart"})
			dir, err := session.Dir()
			if err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(dir, sid+".json")
			kept, _ := os.ReadFile(state)
			if c.held {
				release, err := filelock.Lock(t.Context(), filepath.Join(dir, sid+".lock"))
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			raw, _ := json.Marshal(map[string]any{"session_id": sid, "cwd": root, "hook_event_name": c.event, "source": "startup"})
			var out bytes.Buffer
			began := time.Now()
			if err := handle(bytes.NewReader(raw), &out, began.Add(-c.since)); err == nil {
				t.Fatalf("the hook did not fail: %s", out.String())
			}
			if d := time.Since(began); d > 5*time.Second {
				t.Fatalf("took %s", d)
			}
			if !strings.Contains(out.String(), "could not finish its "+c.event+" hook: the session's lock") {
				t.Errorf("did not say why: %s", out.String())
			}
			if now, _ := os.ReadFile(state); !bytes.Equal(now, kept) {
				t.Errorf("the state changed:\n%s\n%s", kept, now)
			}
		})
	}
}

// Design review of PR #27: the bounds of a hook leave it time to save and
// answer before Claude Code stops it, at the timeout hooks.json gives.
func TestAHookEndsWithinItsTimeout(t *testing.T) {
	t.Parallel()
	if !(0 < lockBy && lockBy < workBy && workBy+10*time.Second <= hookTimeout) {
		t.Fatalf("lock by %s, work by %s, timeout %s", lockBy, workBy, hookTimeout)
	}
}

// blocked fires a hook while another holds the session's lock, near the
// end of the hook's time for it, so that it saves nothing and fails.
func blocked(t *testing.T, root string, fields map[string]any) {
	t.Helper()
	dir, err := session.Dir()
	if err != nil {
		t.Fatal(err)
	}
	sid := testenv.SessionID(t, "")
	release, err := filelock.Lock(t.Context(), filepath.Join(dir, sid+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	in := map[string]any{"session_id": sid, "cwd": root}
	for k, v := range fields {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	if err := handle(bytes.NewReader(raw), &out, time.Now().Add(50*time.Millisecond-lockBy)); err == nil {
		t.Fatalf("the hook did not fail: %s", out.String())
	}
}

// Reviews of dc76458 and d20281b on PR #27: what a hook witnessed of the
// conversation, which no later hook can learn, is not lost with a hook
// that cannot save. Each case loses one such hook, and what comes after
// must tell as if it had saved: a reset and a prompt, which undo what the
// state held, an edit and a receipt, and a working tree the hook was to
// record before a command changed it.
func TestWhatAHookWitnessedOutlivesItsFailure(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		git  bool
		run  func(t *testing.T, root string) string // "" when it told as it should
	}{
		{"a context reset", false, func(t *testing.T, root string) string {
			id := binding(t, root, 1)[0]
			bash(t, root, summary(t, root, id))
			blocked(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "compact"})
			if !denied(edit(t, root, "src/hot/A.java")) {
				return "what the context read before it was reset still counts"
			}
			return ""
		}},
		{"a prompt", false, func(t *testing.T, root string) string {
			start(t, root)
			postEdit(t, root, "src/ast/Node.java")
			if stop(t, root).Decision != "block" {
				return "the first turn did not ask"
			}
			blocked(t, root, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"})
			postEdit(t, root, "src/ast/Node.java")
			if stop(t, root).Decision != "block" {
				return "a turn whose prompt was lost was taken for the turn before, which had asked"
			}
			return ""
		}},
		{"an edit", false, func(t *testing.T, root string) string {
			start(t, root)
			blocked(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Edit",
				"tool_input": map[string]any{"file_path": filepath.Join(root, "src/ast/Node.java")}, "tool_response": map[string]any{}})
			if stop(t, root).Decision != "block" {
				return "an edit whose hook was lost did not count"
			}
			return ""
		}},
		{"a receipt", false, func(t *testing.T, root string) string {
			id := binding(t, root, 1)[0]
			blocked(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
				"tool_input": map[string]any{"command": "chroniclr explain x"}, "tool_response": map[string]any{"stdout": summary(t, root, id), "stderr": ""}})
			if denied(edit(t, root, "src/hot/A.java")) {
				return "a summary received by a hook that was lost does not count"
			}
			return ""
		}},
		{"a tree before a command", true, func(t *testing.T, root string) string {
			fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
			blocked(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash",
				"tool_input": map[string]any{"command": "rewrite"}})
			write(t, root, "src/ast/Node.java", "class Changed {}\n")
			if ctx := shell(t, root, nil, "rewrite", ""); !strings.Contains(ctx, UnobservedHeading) {
				return "a change made before the tree could be recorded went untold:\n" + ctx
			}
			return ""
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := fixture(t)
			if c.git {
				root = gitFixture(t)
			}
			if why := c.run(t, root); why != "" {
				t.Fatal(why)
			}
		})
	}
}
