package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/session"
)

// An edit of a file spelled in another case than it is stored in is the
// edit of that file, on a file system that ignores case.
func TestAnEditInAnotherCaseIsAnEditOfTheStoredFile(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	os.MkdirAll(filepath.Join(root, "src", "ast"), 0o755)
	os.WriteFile(filepath.Join(root, "src", "ast", "Node.java"), nil, 0o644)
	if _, err := os.Lstat(filepath.Join(root, "SRC", "AST", "Node.java")); err != nil {
		// CI sets CHRONICLR_CASEFOLD where the temporary directory folds case.
		if os.Getenv("CHRONICLR_CASEFOLD") != "" {
			t.Fatal(err)
		}
		t.Skip("case-sensitive file system")
	}
	if !denied(edit(t, root, "SRC/AST/Node.java")) {
		t.Error("an edit under src/ast/** spelled SRC/AST was let through unread")
	}
}

// When the stored spelling of a file cannot be found, the hook does not
// guess: it neither refuses nor stays silent, but says it could not check.
func TestAnEditWhoseSpellingCannotBeFoundIsToldUnchecked(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	unspellable(t, root)
	dir := filepath.Join(root, "src", "ast")
	raw, _ := json.Marshal(map[string]any{"session_id": sessionID(t), "cwd": root, "hook_event_name": "PreToolUse",
		"tool_name": "Edit", "tool_input": map[string]any{"file_path": filepath.Join(dir, "Node.java")}})
	var out bytes.Buffer
	if err := Handle(bytes.NewReader(raw), &out); err == nil {
		t.Error("Handle reported no error")
	}
	var o hookOut
	json.Unmarshal(out.Bytes(), &o)
	if hs := o.HookSpecificOutput; denied(o) || !strings.Contains(hs.AdditionalContext, "could not finish its PreToolUse hook") {
		t.Errorf("got %s", out.String())
	}
}

// fireFailing fires a hook expected to fail, and returns what it printed and
// its error.
func fireFailing(t *testing.T, root string, fields map[string]any) (hookOut, string, error) {
	t.Helper()
	in := map[string]any{"session_id": sessionID(t), "cwd": root}
	for k, v := range fields {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	err := Handle(bytes.NewReader(raw), &out)
	var o hookOut
	json.Unmarshal(out.Bytes(), &o)
	return o, out.String(), err
}

// unspellable makes src/ast of root a directory that can be searched but
// not listed, so the stored name of Node.java in it cannot be found.
func unspellable(t *testing.T, root string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	dir := filepath.Join(root, "src", "ast")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "Node.java"), nil, 0o644)
	os.Chmod(dir, 0o311)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
}

// A context reset is a fact of the session, not of a corpus: compaction
// and clear forget what was read even when the working directory's corpus
// cannot be resolved.
func TestAResetForgetsReadingWhenTheRootCannotBeResolved(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"compact", "clear"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			root := fixture(t)
			loop := filepath.Join(root, "loop")
			if err := os.Symlink("loop", loop); err != nil {
				t.Skip(err)
			}
			if r, err := corpus.FindRoot(filepath.Join(loop, "x")); err == nil {
				if _, err := corpus.Canonical(r); err == nil {
					t.Skip("a loop of links does not keep the root from being spelled here")
				}
			}
			explainAll(t, root, preferredID)
			if denied(edit(t, root, "src/ast/Node.java")) {
				t.Fatal("refused after reading")
			}
			// The corpus found from inside the loop cannot be spelled.
			_, raw, err := fireFailing(t, filepath.Join(loop, "x"), map[string]any{"hook_event_name": "SessionStart", "source": source})
			if err == nil || !strings.Contains(raw, "could not finish its SessionStart hook") {
				t.Fatalf("not told: %v %s", err, raw)
			}
			if !denied(edit(t, root, "src/ast/Node.java")) {
				t.Errorf("what was read survived %s", source)
			}
		})
	}
}

// An edit whose spellings cannot all be found is still an edit: the turn
// asks whether to record what it decided.
func TestAnEditWhoseSpellingCannotBeFoundIsStillAnEdit(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	unspellable(t, root)
	prompt(t, root)
	if _, _, err := fireFailing(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src", "ast", "Node.java")}, "tool_response": map[string]any{}}); err == nil {
		t.Error("no error")
	}
	if o := stop(t, root); o.Decision != "block" {
		t.Errorf("the edit was not counted: %+v", o)
	}
}

// A state started over is told, and a check that could not be made is told
// as a failure besides: the one does not hide the other.
func TestALostStateDoesNotHideAFailure(t *testing.T) {
	t.Setenv("CHRONICLR_STATE_DIR", t.TempDir())
	root := fixture(t)
	unspellable(t, root)
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	dir, _ := session.Dir()
	os.WriteFile(filepath.Join(dir, sessionID(t)+".json"), []byte("{"), 0o644)
	o, raw, err := fireFailing(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src", "ast", "Node.java")}})
	if err == nil {
		t.Error("Handle reported no error")
	}
	for _, want := range []string{"started over", "could not finish its PreToolUse hook"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing %q: %s", want, raw)
		}
	}
	if denied(o) {
		t.Error("a hook that failed refused")
	}
}

// A command whose input cannot be read names no file, and the trees are
// observed all the same.
func TestACommandThatCannotBeReadIsStillObserved(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	o, _, err := fireFailing(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": 5}, "tool_response": map[string]any{"stdout": ""}})
	if err == nil {
		t.Error("no error")
	}
	if ctx := o.HookSpecificOutput.AdditionalContext; !strings.Contains(ctx, preferredID) {
		t.Errorf("the change was not checked: %s", ctx)
	}
}
