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
	root := fixture(t)
	sid := testenv.SessionID(t, "")
	fire(t, root, map[string]any{"hook_event_name": "SessionStart"})
	dir, err := session.Dir()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, sid+".json")
	kept, _ := os.ReadFile(state)
	release, err := filelock.Lock(t.Context(), filepath.Join(dir, sid+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	raw, _ := json.Marshal(map[string]any{"session_id": sid, "cwd": root, "hook_event_name": "UserPromptSubmit"})
	var out bytes.Buffer
	began := time.Now()
	// The hook began so long ago that its time for the lock is nearly over.
	if err := handle(bytes.NewReader(raw), &out, began.Add(50*time.Millisecond-lockBy)); err == nil {
		t.Fatalf("the hook did not fail: %s", out.String())
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	if !strings.Contains(out.String(), "held by another process") {
		t.Errorf("did not say why: %s", out.String())
	}
	if now, _ := os.ReadFile(state); !bytes.Equal(now, kept) {
		t.Errorf("the state changed:\n%s\n%s", kept, now)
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
