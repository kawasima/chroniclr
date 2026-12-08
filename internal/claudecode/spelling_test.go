package claudecode

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/testenv"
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
	raw, _ := json.Marshal(map[string]any{"session_id": testenv.SessionID(t, ""), "cwd": root, "hook_event_name": "PreToolUse",
		"tool_name": "Edit", "tool_input": map[string]any{"file_path": filepath.Join(dir, "Node.java")}})
	var out bytes.Buffer
	if err := Handle(bytes.NewReader(raw), &out); err == nil {
		t.Error("Handle reported no error")
	}
	var o hookOut
	json.Unmarshal(out.Bytes(), &o)
	// The decisions told are what the spellings found suggest, which a
	// spelling not found could add to or exclude the file from.
	if hs := o.HookSpecificOutput; denied(o) || !strings.Contains(hs.AdditionalContext, "could not finish its PreToolUse hook") || !strings.Contains(hs.AdditionalContext, "add to or exclude") {
		t.Errorf("got %s", out.String())
	}
}

// fireFailing fires a hook expected to fail, and returns what it printed and
// its error.
func fireFailing(t *testing.T, root string, fields map[string]any) (hookOut, string, error) {
	t.Helper()
	in := map[string]any{"session_id": testenv.SessionID(t, ""), "cwd": root}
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
// and clear forget what was read even when the working directory has no
// corpus.
func TestAResetForgetsReadingWithoutACorpus(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"compact", "clear"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			root := fixture(t)
			explainAll(t, root, preferredID)
			if denied(edit(t, root, "src/ast/Node.java")) {
				t.Fatal("refused after reading")
			}
			fire(t, t.TempDir(), map[string]any{"hook_event_name": "SessionStart", "source": source})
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
	os.WriteFile(filepath.Join(dir, testenv.SessionID(t, "")+".json"), []byte("{"), 0o644)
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

// A file reached through a link from one repository into another is in
// both, whether the link leads to a directory of the other or to its root:
// an edit requires the reading each asks for, and at most
// render.MaxRequired summaries in all, so that it can always go ahead.
func TestAnEditThroughALinkIntoAnotherRepositoryIsCheckedInBoth(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"src", ""} {
		t.Run("to "+cmp.Or(target, "the root"), func(t *testing.T) {
			t.Parallel()
			a, b := repo(t), repo(t)
			if err := os.Symlink(filepath.Join(b, target), filepath.Join(a, "vendor")); err != nil {
				t.Skip(err)
			}
			path := filepath.ToSlash(filepath.Join("vendor", strings.TrimPrefix("src/ast/Node.java", target+"/")))
			var ids []string
			for i := range render.MaxRequired {
				id := fmt.Sprintf("D-00000000000%c", 'A'+i)
				mustCreate(t, a, id, newDecision(id, decision.ForcePreferred, "vendor/**"))
				ids = append(ids, id)
			}
			ids = append(ids, preferredID) // b's, beyond the first eight
			o := edit(t, a, path)
			reason := o.HookSpecificOutput.PermissionDecisionReason
			if !denied(o) || !strings.Contains(reason, preferredID) || !strings.Contains(reason, ids[0]) {
				t.Fatalf("not both repositories' decisions were told: %s", reason)
			}
			for _, id := range ids[:render.MaxRequired] {
				explainAll(t, a, id)
			}
			if o := edit(t, a, path); denied(o) {
				t.Errorf("refused after the first %d were read: %s", render.MaxRequired, o.HookSpecificOutput.PermissionDecisionReason)
			}
			explainAll(t, b, preferredID)
			if denied(edit(t, b, "src/ast/Node.java")) {
				t.Error("b's decision, read, is still required in b")
			}
		})
	}
}

// Git names a file as its index does, which after a rename that changed
// only case is not as the directory stores it: a change found in the
// working tree is in the scopes that hold the name stored.
func TestAChangeGitNamesInAnotherCaseIsInTheScopesOfTheStoredName(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	if _, err := os.Lstat(filepath.Join(root, "SRC")); err != nil {
		if os.Getenv("CHRONICLR_CASEFOLD") != "" {
			t.Fatal(err)
		}
		t.Skip("case-sensitive file system")
	}
	// The index holds src/AST, the directory src/ast.
	git(t, root, "mv", "src/ast/Node.java", "src/AST/Node.java")
	git(t, root, "commit", "-qm", "rename")
	if _, err := os.Lstat(filepath.Join(root, "src", "ast")); err != nil {
		t.Fatal(err)
	}
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	if ctx := shell(t, root, nil, "true", ""); !strings.Contains(ctx, preferredID) {
		t.Errorf("src/ast/** was not told: %s", ctx)
	}
}

// A repository is told apart from others by the file system, not by the
// names above it: one under a directory that can be searched but not
// listed is checked and watched as any other.
func TestARepositoryUnderADirectoryThatCannotBeListedIsChecked(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	parent := canonicalTemp(t)
	root := filepath.Join(parent, "repo")
	os.Mkdir(root, 0o755)
	writeFixture(t, root)
	os.Chmod(parent, 0o311)
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	o, raw, err := fireFailing(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src", "ast", "Node.java")}})
	if err != nil || !denied(o) {
		t.Errorf("not checked: %v %s", err, raw)
	}
}

// Each file a command names is checked on its own, under its own
// spellings: two files of one repository are each told their decisions,
// and an exclusion that holds one of them does not take the other out.
func TestEveryFileACommandNamesIsChecked(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	const parserID, notParserID = "D-0000000000PA", "D-0000000000PB"
	mustCreate(t, root, parserID, newDecision(parserID, decision.ForcePrecedent, "src/parser/**"))
	d := newDecision(notParserID, decision.ForcePrecedent, "src/**")
	d.Scope.Exclude = []string{"src/parser/**"}
	mustCreate(t, root, notParserID, d)
	write(t, root, "src/ast/Node.java", "class Node {}\n")
	write(t, root, "src/parser/Parser.java", "class Parser {}\n")
	ctx := shell(t, root, nil, "cat src/ast/Node.java src/parser/Parser.java", "")
	node, parser, _ := strings.Cut(ctx, "cover src/parser/Parser.java")
	if !strings.Contains(node, preferredID) || !strings.Contains(node, notParserID) {
		t.Errorf("Node.java was not told its decisions: %s", ctx)
	}
	if !strings.Contains(parser, parserID) || strings.Contains(parser, notParserID) {
		t.Errorf("Parser.java was not told its decisions: %s", ctx)
	}
}

// A corpus below the top of its working tree is watched whatever case it
// is reached in and whatever case Git's index names its directory in,
// where the file system ignores case: a change found by a command is told,
// and so is one in a later turn.
func TestChangesUnderACorpusBelowTheTopAreSeenInAnyCase(t *testing.T) {
	t.Parallel()
	for _, indexed := range []string{"module", "MODULE"} {
		t.Run(indexed, func(t *testing.T) {
			t.Parallel()
			top := canonicalTemp(t)
			writeFixture(t, filepath.Join(top, indexed))
			write(t, top, indexed+"/src/ast/Node.java", "class X {}\n")
			git(t, top, "init", "-q", "--template=")
			git(t, top, "add", ".")
			git(t, top, "commit", "-qm", "init")
			// The directory is module, whatever case the index names it in.
			os.Rename(filepath.Join(top, indexed), filepath.Join(top, "tmp"))
			os.Rename(filepath.Join(top, "tmp"), filepath.Join(top, "module"))
			cwd := filepath.Join(top, "MoDuLe")
			if _, err := os.Lstat(cwd); err != nil {
				if os.Getenv("CHRONICLR_CASEFOLD") != "" {
					t.Fatal(err)
				}
				t.Skip("case-sensitive file system")
			}
			const laterID, laterQ = "D-0000000000PC", "Q-0000000000Q2"
			mustCreate(t, cwd, laterQ, &decision.Question{ID: laterQ, Text: "Where do later classes go?", Recorded: rec})
			later := newDecision(laterID, decision.ForcePreferred, "src/later/**")
			later.Question = laterQ
			mustCreate(t, cwd, laterID, later)
			start(t, cwd)
			write(t, top, "module/src/ast/Node.java", "class Changed {}\n")
			if ctx := shell(t, cwd, nil, "true", ""); !strings.Contains(ctx, preferredID) {
				t.Errorf("the change was not told: %s", ctx)
			}
			prompt(t, cwd)
			write(t, top, "module/src/later/Later.java", "class Later {}\n")
			if ctx := shell(t, cwd, nil, "true", ""); !strings.Contains(ctx, laterID) {
				t.Errorf("the change in the next turn was not told: %s", ctx)
			}
		})
	}
}

// The working directory is where it leads: a session started in a link to
// another repository's directory watches that repository, the one the
// system and Git find there, not the one holding the link.
func TestTheWorkingDirectoryIsWhereItLeads(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		// Windows takes .. by the name before it, so going up from a
		// working directory follows its names, as
		// TestTheCorpusOfADirectoryIsFoundWhereItIs holds with the system.
		t.Skip("Windows goes up a working directory by its names")
	}
	a, b := repo(t), repo(t)
	write(t, b, "src/ast/Node.java", "class Node {}\n")
	git(t, b, "init", "-q", "--template=")
	git(t, b, "add", ".")
	git(t, b, "commit", "-qm", "init")
	cwd := filepath.Join(a, "vendor")
	if err := os.Symlink(filepath.Join(b, "src"), cwd); err != nil {
		t.Skip(err)
	}
	start(t, cwd)
	write(t, b, "src/ast/Node.java", "class Changed {}\n")
	if ctx := shell(t, cwd, nil, "true", ""); !strings.Contains(ctx, preferredID) {
		t.Errorf("the change where the working directory is was not told: %s", ctx)
	}
}

// A path a command names that cannot be examined may be a file the command
// changes, so the check is told as not made.
func TestAPathACommandNamesThatCannotBeExaminedIsTold(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being searched")
	}
	root := repo(t)
	write(t, root, "src/ast/Node.java", "class Node {}\n")
	dir := filepath.Join(root, "src", "ast")
	os.Chmod(dir, 0o600)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	_, raw, _ := fireFailing(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "cat src/ast/Node.java"}})
	if !strings.Contains(raw, "could not tell") {
		t.Errorf("not told: %s", raw)
	}
}

// A word of a command that cannot name a file, such as one longer than a
// name may be, is not a check that failed.
func TestAWordThatCannotBeAPathIsNotAFailure(t *testing.T) {
	t.Parallel()
	root := repo(t)
	_, raw, err := fireFailing(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "echo " + strings.Repeat("x", 300)}})
	if err != nil || strings.Contains(raw, "could not") {
		t.Errorf("told as a failure: %v %s", err, raw)
	}
}
