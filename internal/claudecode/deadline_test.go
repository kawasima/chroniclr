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
// its time for it tells why in its output, and leaves the state as it was,
// which it cannot write safely.
func TestAHookThatCannotHaveTheLockSaysSoAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		held  bool
		event string
		// since is how long before the hook was handled it began.
		since time.Duration
		says  string
	}{
		// Its time for the lock is nearly over, and another holds it.
		{"held", true, "UserPromptSubmit", lockBy - 50*time.Millisecond, "held by another process"},
		// Its time for the lock is over, as pruning may spend it: a lock
		// nobody holds is not taken either.
		{"late", false, "SessionStart", lockBy + time.Second, "the time to take it was over"},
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
			if !strings.Contains(out.String(), c.says) {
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

// Review of dc76458 on PR #27: a context reset is not lost with the hook
// that tells it. A hook that cannot have the session's lock leaves the
// reset recorded apart, and the next hook forgets what the context read
// before it, so an edit asks for the reading again.
func TestAResetAHookCouldNotSaveIsAppliedByTheNext(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	id := binding(t, root, 1)[0]
	bash(t, root, summary(t, root, id))
	if denied(edit(t, root, "src/hot/A.java")) {
		t.Fatal("refused after reading")
	}
	dir, err := session.Dir()
	if err != nil {
		t.Fatal(err)
	}
	sid := testenv.SessionID(t, "")
	release, err := filelock.Lock(t.Context(), filepath.Join(dir, sid+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"session_id": sid, "cwd": root, "hook_event_name": "SessionStart", "source": "compact"})
	var out bytes.Buffer
	if err := handle(bytes.NewReader(raw), &out, time.Now().Add(50*time.Millisecond-lockBy)); err == nil {
		t.Fatalf("the hook did not fail: %s", out.String())
	}
	release()
	if !denied(edit(t, root, "src/hot/A.java")) {
		t.Fatal("what the context read before it was reset still counts")
	}
}
