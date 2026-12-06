package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
)

const (
	questionID  = "Q-0000000000Q1"
	preferredID = "D-0000000000P1"
	precedentID = "D-0000000000C1"
)

var rec = decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}

func newDecision(id string, f decision.Force, include string) *decision.Decision {
	d := &decision.Decision{ID: id, Statement: "statement " + id, Rationale: "because", Force: f,
		Scope:          decision.Scope{Include: []string{include}},
		ReconsiderWhen: []decision.Reconsideration{{Text: "when it stops helping"}},
		Recorded:       rec}
	if f.MustExplain() {
		d.Question = questionID
	}
	return d
}

func mustCreate(t *testing.T, root, id string, r corpus.Record) {
	t.Helper()
	if _, err := corpus.Create(root, id, r); err != nil {
		t.Fatal(err)
	}
}

// fixture makes a repository with a preferred decision on src/ast/** and a
// precedent on src/**, and a private session state directory.
func fixture(t *testing.T) string {
	t.Helper()
	t.Setenv("CHRONICLR_STATE_DIR", t.TempDir())
	return repo(t)
}

func repo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	mustCreate(t, root, questionID, &decision.Question{ID: questionID, Text: "How are nodes typed?", Recorded: rec})
	mustCreate(t, root, preferredID, newDecision(preferredID, decision.ForcePreferred, "src/ast/**"))
	mustCreate(t, root, precedentID, newDecision(precedentID, decision.ForcePrecedent, "src/**"))
	return root
}

type hookOut struct {
	HookSpecificOutput struct {
		AdditionalContext        string `json:"additionalContext"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

func fire(t *testing.T, root string, fields map[string]any) (hookOut, string) {
	t.Helper()
	in := map[string]any{"session_id": "s1", "cwd": root}
	for k, v := range fields {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	if err := Handle(bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	var o hookOut
	if out.Len() > 0 {
		if err := json.Unmarshal(out.Bytes(), &o); err != nil {
			t.Fatalf("hook printed invalid JSON: %s", out.String())
		}
	}
	return o, out.String()
}

func read(t *testing.T, root, rel string) (hookOut, string) {
	return fire(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Read",
		"tool_input": map[string]any{"file_path": filepath.Join(root, rel)}})
}

func edit(t *testing.T, root, rel string) hookOut {
	o, _ := fire(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, rel)}})
	return o
}

func denied(o hookOut) bool { return o.HookSpecificOutput.PermissionDecision == "deny" }

// summary returns what `chroniclr explain id` prints.
func summary(t *testing.T, root, id string) string {
	t.Helper()
	c, _ := corpus.Load(root)
	e, err := query.Explain(c, id)
	if err != nil {
		t.Fatal(err)
	}
	return render.ExplainSummary(e, render.DefaultInvocation)
}

func bash(t *testing.T, root, stdout string) {
	fire(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "chroniclr explain x"}, "tool_response": map[string]any{"stdout": stdout, "stderr": ""}})
}

func explainAll(t *testing.T, root, id string) { bash(t, root, summary(t, root, id)) }

func TestReadNotifiesEachDecisionOnce(t *testing.T) {
	root := fixture(t)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, precedentID) {
		t.Fatalf("first read did not notify both decisions: %q", ctx)
	}
	for i := range 30 {
		if _, raw := read(t, root, fmt.Sprintf("src/ast/F%d.java", i)); raw != "" {
			t.Fatalf("read %d repeated a notice: %s", i, raw)
		}
	}
}

func TestEditRequiresExplainOfPreferredButNotPrecedent(t *testing.T) {
	root := fixture(t)
	o := edit(t, root, "src/ast/Node.java")
	if !denied(o) || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, preferredID) ||
		strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, precedentID) {
		t.Fatalf("unexpected PreToolUse output: %+v", o)
	}
	if denied(edit(t, root, "src/util/Strings.java")) {
		t.Fatal("edit covered only by a precedent was blocked")
	}
	page := summary(t, root, preferredID)
	bash(t, root, page[:len(page)-10]) // truncated: no receipt
	if !denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("truncated explain output counted as explained")
	}
	bash(t, root, page)
	if o := edit(t, root, "src/ast/Node.java"); denied(o) {
		t.Fatalf("edit still blocked after explain: %+v", o)
	}
}

// Review P2-1.
func TestFilteredExplainOutputDoesNotCount(t *testing.T) {
	root := fixture(t)
	page := summary(t, root, preferredID)
	lines := strings.Split(strings.TrimRight(page, "\n"), "\n")
	bash(t, root, lines[len(lines)-1]+"\n")                               // | tail -1
	bash(t, root, lines[0]+"\n"+lines[len(lines)-1]+"\n")                 // | sed -n '1p;$p'
	bash(t, root, strings.Join(lines[:3], "\n")+"\n"+lines[len(lines)-1]) // | grep -v ...
	bash(t, root, "ls\n"+page)                                            // after another command's output
	bash(t, root, page+"done\n")                                          // followed by more output
	if !denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("altered explain output counted as read")
	}
}

// Review P1-1 (second round): reading before an edit always ends. However
// many binding decisions cover a file, an edit requires at most
// render.MaxRequired summaries of bounded size, and after a context reset
// half-way the agent reads them again and goes on.
func TestRequiredReadingIsBoundedAndSurvivesCompaction(t *testing.T) {
	root := fixture(t)
	var ids []string
	for i := range 20 {
		id := fmt.Sprintf("D-00000000%04d", i)
		q := fmt.Sprintf("Q-00000000%04d", i)
		mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
		d := newDecision(id, decision.ForceRequired, "src/hot/**")
		d.Question = q
		d.Context = strings.Repeat("A long account of how the decision came about. ", 1500)
		mustCreate(t, root, id, d)
		ids = append(ids, id)
	}
	o := edit(t, root, "src/hot/A.java")
	reason := o.HookSpecificOutput.PermissionDecisionReason
	// The first MaxRequired must be read; the others are named, ten at a
	// time, and the rest counted.
	if !denied(o) || !strings.Contains(reason, "falls under decisions you have not read") || strings.Count(reason, "\n- D-") != render.MaxRequired+10 || !strings.Contains(reason, "and 2 more") {
		t.Fatalf("unexpected refusal: %s", reason)
	}
	read := func(n int) {
		total := 0
		for _, id := range ids[:n] {
			s := summary(t, root, id)
			total += len(s)
			bash(t, root, s)
		}
		if total > render.MaxRequired*render.SummaryBudget {
			t.Fatalf("required reading is %d bytes", total)
		}
	}
	read(4)
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "compact"})
	if !denied(edit(t, root, "src/hot/A.java")) {
		t.Fatal("compaction did not reset what was read")
	}
	read(render.MaxRequired)
	// What is left is news about the decisions beyond the required ones,
	// told once each: the edit goes ahead after a bounded number of tries.
	for try := 0; ; try++ {
		o := edit(t, root, "src/hot/A.java")
		if !denied(o) {
			break
		}
		if r := o.HookSpecificOutput.PermissionDecisionReason; try == 2 || strings.Contains(r, "have not read") {
			t.Fatalf("still blocked after reading every required summary (try %d): %s", try+1, r)
		}
	}
}

// Review 3, P2-3: a binding decision beyond the required ones is told
// before the edit even when every required one has been read.
func TestNewDecisionBeyondTheRequiredOnesIsTold(t *testing.T) {
	root := fixture(t)
	// Each answers its own question, so adding one changes no other.
	binding := func(id string) {
		q := "Q-" + id[2:]
		mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
		d := newDecision(id, decision.ForcePreferred, "src/**")
		d.Question = q
		mustCreate(t, root, id, d)
	}
	var ids []string
	for i := range render.MaxRequired {
		id := fmt.Sprintf("D-00000000%04d", i)
		binding(id)
		ids = append(ids, id)
	}
	edit(t, root, "src/A.java")
	for _, id := range ids {
		explainAll(t, root, id)
	}
	if o := edit(t, root, "src/A.java"); denied(o) {
		t.Fatalf("refused after reading all: %s", o.HookSpecificOutput.PermissionDecisionReason)
	}
	late := "D-00000000ZZZZ" // sorts after the others, beyond the required ones
	binding(late)
	o := edit(t, root, "src/A.java")
	if !denied(o) || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, late) {
		t.Fatalf("the new decision was not told: %+v", o)
	}
	if o := edit(t, root, "src/A.java"); denied(o) {
		t.Fatalf("refused again after being told: %s", o.HookSpecificOutput.PermissionDecisionReason)
	}
}

// Review 3, P2-3: a decision that a notice did not show is not marked as
// told; the next read shows it.
func TestReadMarksOnlyWhatItShowed(t *testing.T) {
	root := fixture(t)
	for i := range 15 {
		id := fmt.Sprintf("D-00000000%04d", i)
		mustCreate(t, root, id, newDecision(id, decision.ForcePrecedent, "src/**"))
	}
	shown := func() string {
		o, _ := read(t, root, "src/A.java")
		return o.HookSpecificOutput.AdditionalContext
	}
	first, second := shown(), shown() // 15 here and one in the fixture
	if strings.Count(first, "\n- D-") != 10 || strings.Count(second, "\n- D-") != 6 {
		t.Fatalf("first read:\n%s\nsecond read:\n%s", first, second)
	}
	if third := shown(); third != "" {
		t.Fatalf("third read: %s", third)
	}
}

// Review 3, P3-1: a hook's output is bounded in bytes, not only in lines.
func TestHookOutputIsBoundedWithLongStatements(t *testing.T) {
	root := fixture(t)
	for i := range 30 {
		id := fmt.Sprintf("D-00000000%04d", i)
		d := newDecision(id, decision.ForcePreferred, "src/**")
		d.Statement = strings.Repeat("Very long statement without a line break. ", 2000)
		mustCreate(t, root, id, d)
	}
	o := edit(t, root, "src/A.java")
	if r := o.HookSpecificOutput.PermissionDecisionReason; !denied(o) || len(r) > HookBudget {
		t.Fatalf("refusal of %d bytes", len(r))
	}
	if o, _ := read(t, root, "src/A.java"); len(o.HookSpecificOutput.AdditionalContext) > HookBudget || o.HookSpecificOutput.AdditionalContext == "" {
		t.Fatalf("read notice of %d bytes", len(o.HookSpecificOutput.AdditionalContext))
	}
}

func TestCompactionResetsDeliveriesInEveryRepository(t *testing.T) {
	root := fixture(t)
	other := repo(t)
	explainAll(t, root, preferredID)
	explainAll(t, other, preferredID) // same ID in another corpus: same content, one entry
	read(t, root, "src/ast/Node.java")
	// The session works in root; compaction must also forget what it read in other.
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "compact"})
	if o, _ := read(t, root, "src/ast/Node.java"); !strings.Contains(o.HookSpecificOutput.AdditionalContext, preferredID) {
		t.Fatal("notice not repeated after compaction")
	}
	for _, r := range []string{root, other} {
		if !denied(edit(t, r, "src/ast/Node.java")) {
			t.Fatalf("explained state survived compaction in %s", r)
		}
	}
}

func TestHooksStayQuietWhereTheyDoNotApply(t *testing.T) {
	root := fixture(t)
	outside := filepath.Join(t.TempDir(), "Other.java")
	cases := map[string]map[string]any{
		"outside repository": {"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": outside}},
		"subagent":           {"hook_event_name": "PreToolUse", "tool_name": "Edit", "agent_id": "a1", "tool_input": map[string]any{"file_path": filepath.Join(root, "src/ast/N.java")}},
		"corpus file":        {"hook_event_name": "PreToolUse", "tool_name": "Write", "tool_input": map[string]any{"file_path": filepath.Join(root, ".chroniclr/decisions/x.yaml")}},
	}
	for name, f := range cases {
		if _, raw := fire(t, root, f); raw != "" {
			t.Errorf("%s: hook produced output %s", name, raw)
		}
	}
	plain := t.TempDir()
	if _, raw := fire(t, plain, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(plain, "a.go")}}); raw != "" {
		t.Errorf("repository without .chroniclr: hook produced output %s", raw)
	}
}

func TestEnforcedWhenWorkingDirectoryIsElsewhere(t *testing.T) {
	root := fixture(t)
	o, _ := fire(t, root, map[string]any{"cwd": t.TempDir(), "hook_event_name": "PreToolUse", "tool_name": "Write",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src", "ast", "new", "Deep.java")}})
	if !denied(o) {
		t.Fatal("edit in scope not checked when cwd is outside the repository")
	}
}

func TestBrokenRecordDoesNotStopHooks(t *testing.T) {
	root := fixture(t)
	os.WriteFile(filepath.Join(root, corpus.DirName, "decisions", "D-0000000000X1.yaml"), []byte(": : :"), 0o644)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, "could not read 1 decision or withdrawal file(s)") {
		t.Fatalf("expected notice and warning, got %q", ctx)
	}
	if o, _ := read(t, root, "src/x.java"); strings.Contains(o.HookSpecificOutput.AdditionalContext, "could not") {
		t.Fatal("warning repeated")
	}
	if !denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("broken record disabled enforcement")
	}
}

// Review P1-2 (second round): an edit straight after a decision file broke,
// with no Read before it, is not let through as if nothing covered it.
func TestEditTellsWhenTheDecisionsCouldNotAllBeRead(t *testing.T) {
	root := fixture(t)
	explainAll(t, root, preferredID)
	broken := filepath.Join(root, corpus.DirName, "decisions", "D-0000000000R9.yaml")
	os.WriteFile(broken, []byte("id: D-0000000000R9\nforce: required\n"), 0o644) // e.g. after a checkout
	o := edit(t, root, "src/ast/Node.java")
	if !denied(o) || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, "D-0000000000R9.yaml could not be read") ||
		!strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, "retry the edit") {
		t.Fatalf("not told: %+v", o)
	}
	if denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("blocked again after being told")
	}
	os.WriteFile(broken, []byte("id: [\n"), 0o644) // broken in a new way
	if !denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("a new problem in the same corpus was not told")
	}
}

// Review P1-3: contradictions reach the agent through the hooks.
func TestContradictionsAreShownWithTheDecisions(t *testing.T) {
	root := fixture(t)
	rival := newDecision("D-0000000000P2", decision.ForcePreferred, "src/ast/**")
	rival.Relations = []decision.Relation{{Type: "conflicts_with", Target: preferredID}}
	mustCreate(t, root, rival.ID, rival)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID+" [preferred] statement "+preferredID+" (2 problem(s) reported") ||
		!strings.Contains(ctx, "both current but conflict with each other") {
		t.Fatalf("contradiction not shown: %q", ctx)
	}
	page := summary(t, root, preferredID)
	if !strings.Contains(page, "Problem: D-0000000000P1 and D-0000000000P2 are both current but conflict") {
		t.Fatalf("explain does not show the conflict:\n%s", page)
	}
}

func TestNewAnnotationRequiresExplainAgain(t *testing.T) {
	root := fixture(t)
	explainAll(t, root, preferredID)
	if denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("blocked after explain")
	}
	mustCreate(t, root, "A-0000000000A1", &decision.Annotation{ID: "A-0000000000A1", Target: decision.Target{Decision: preferredID}, Text: "Found later.",
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation", Source: "test:fixture"}, Recorded: rec})
	if !denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("explanation changed but the old receipt still counted")
	}
}

func TestSupersededDecisionNoLongerApplies(t *testing.T) {
	root := fixture(t)
	next := newDecision("D-0000000000P3", decision.ForcePrecedent, "src/ast/**")
	next.Supersedes = []string{preferredID}
	mustCreate(t, root, next.ID, next)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if strings.Contains(ctx, preferredID) || !strings.Contains(ctx, next.ID) {
		t.Fatalf("notice lists the wrong decisions: %q", ctx)
	}
	if denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("superseded decision still blocks edits")
	}
}

type stopOut struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func stop(t *testing.T, root string) stopOut {
	_, raw := fire(t, root, map[string]any{"hook_event_name": "Stop", "stop_hook_active": false})
	var o stopOut
	if raw != "" {
		json.Unmarshal([]byte(raw), &o)
	}
	return o
}

func prompt(t *testing.T, root string) {
	fire(t, root, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"})
}

func postEdit(t *testing.T, root, rel string) {
	fire(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, rel)}, "tool_response": map[string]any{}})
}

func TestStopAsksOncePerTurnAndOnlyAfterEdits(t *testing.T) {
	root := fixture(t)
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	prompt(t, root)
	if o := stop(t, root); o.Decision != "" {
		t.Fatal("asked to record after a turn without edits")
	}
	prompt(t, root)
	postEdit(t, root, ".chroniclr/decisions/x.yaml")
	if o := stop(t, root); o.Decision != "" {
		t.Fatal("editing the corpus itself counted as a code edit")
	}
	postEdit(t, root, "src/ast/Node.java")
	if o := stop(t, root); o.Decision != "block" || !strings.Contains(o.Reason, "Do not invent a decision") {
		t.Fatalf("first stop after edit: %+v", o)
	}
	for range 3 {
		if o := stop(t, root); o.Decision != "" {
			t.Fatal("asked more than once in a turn")
		}
	}
	// A turn in another directory still starts a new turn for the session.
	fire(t, t.TempDir(), map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"})
	postEdit(t, root, "src/ast/Node.java")
	if o := stop(t, t.TempDir()); o.Decision != "block" {
		t.Fatal("new turn did not ask again")
	}
}

func TestSessionStartListsRepositoryWideRequiredDecisions(t *testing.T) {
	root := fixture(t)
	mustCreate(t, root, "Q-0000000000Q9", &decision.Question{ID: "Q-0000000000Q9", Text: "Which Java?", Recorded: rec})
	r1 := newDecision("D-0000000000R1", decision.ForceRequired, "**")
	r1.Question = "Q-0000000000Q9"
	mustCreate(t, root, r1.ID, r1)
	o, _ := fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, "(3 in effect)") || !strings.Contains(ctx, "D-0000000000R1 statement D-0000000000R1") || strings.Contains(ctx, "- "+preferredID) {
		t.Fatalf("unexpected session context: %q", ctx)
	}
}
