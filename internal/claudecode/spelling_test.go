package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	root := fixture(t)
	dir := filepath.Join(root, "src", "ast")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "Node.java"), nil, 0o644)
	os.Chmod(dir, 0o311)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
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
