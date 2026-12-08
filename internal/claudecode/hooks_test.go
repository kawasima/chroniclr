package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/corpustest"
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
	d := &decision.Decision{ID: id, Statement: "statement " + id, Rationale: "because", RecordedForce: f,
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
	corpustest.Write(t, root, id, r)
}

// fixture makes a repository with a preferred decision on src/ast/** and a
// precedent on src/**, and a private session state directory.
func fixture(t *testing.T) string {
	t.Helper()
	return repo(t)
}

// canonicalTemp returns a new temporary directory with its symbolic links
// resolved, so that paths the hooks show, and Git's, are spelled as the
// tests spell them.
func canonicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func repo(t *testing.T) string {
	t.Helper()
	// The hooks speak of a repository by its canonical path (findRoot).
	root := canonicalTemp(t)
	writeFixture(t, root)
	return root
}

// writeFixture writes the decisions of fixture into root.
func writeFixture(t *testing.T, root string) {
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	mustCreate(t, root, questionID, &decision.Question{ID: questionID, Text: "How are nodes typed?", Recorded: rec})
	mustCreate(t, root, preferredID, newDecision(preferredID, decision.ForcePreferred, "src/ast/**"))
	mustCreate(t, root, precedentID, newDecision(precedentID, decision.ForcePrecedent, "src/**"))
}

type hookOut struct {
	HookSpecificOutput struct {
		AdditionalContext        string `json:"additionalContext"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

var (
	unsafeInID = regexp.MustCompile(`[^A-Za-z0-9_-]`)
	sessions   sync.Map // *testing.T to its session ID
	sessionSeq atomic.Int64
)

// sessionID is the session of test t, its own even when the test runs
// again in the same process.
func sessionID(t *testing.T) string {
	if id, ok := sessions.Load(t); ok {
		return id.(string)
	}
	id := fmt.Sprintf("%d-%s", sessionSeq.Add(1), unsafeInID.ReplaceAllString(t.Name(), "_"))
	if len(id) > 128 {
		id = id[:128]
	}
	sessions.Store(t, id)
	return id
}

// expected holds, per test, which failures of a hook it expects.
var expected sync.Map // *testing.T → func(error) bool

func fire(t *testing.T, root string, fields map[string]any) (hookOut, string) {
	t.Helper()
	in := map[string]any{"session_id": sessionID(t), "cwd": root}
	for k, v := range fields {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	if err := Handle(bytes.NewReader(raw), &out); err != nil {
		if expects, ok := expected.Load(t); !ok || !expects.(func(error) bool)(err) {
			t.Fatal(err)
		}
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
	c := corpus.Load(root)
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
	t.Parallel()
	root := fixture(t)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, precedentID) {
		t.Fatalf("first read did not notify both decisions: %q", ctx)
	}
	for i := range 3 {
		if _, raw := read(t, root, fmt.Sprintf("src/ast/F%d.java", i)); raw != "" {
			t.Fatalf("read %d repeated a notice: %s", i, raw)
		}
	}
}

func TestEditRequiresExplainOfPreferredButNotPrecedent(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	root := fixture(t)
	var ids []string
	for i := range 20 {
		id := fmt.Sprintf("D-00000000%04d", i)
		q := fmt.Sprintf("Q-00000000%04d", i)
		mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
		d := newDecision(id, decision.ForceRequired, "src/hot/**")
		d.Question = q
		// Longer than a summary may be, so that summaries are cut.
		d.Context = strings.Repeat("A long account of how the decision came about. ", render.SummaryBudget/40)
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
	if o := edit(t, root, "src/hot/A.java"); denied(o) {
		t.Fatalf("still blocked after reading every required summary: %s", o.HookSpecificOutput.PermissionDecisionReason)
	}
}

// binding creates n binding decisions on src/hot/**, each answering its own
// question, and returns their IDs in the order the hooks list them.
func binding(t *testing.T, root string, n int) []string {
	var ids []string
	for i := range n {
		id := fmt.Sprintf("D-00000000%04d", i)
		q := fmt.Sprintf("Q-00000000%04d", i)
		mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
		d := newDecision(id, decision.ForceRequired, "src/hot/**")
		d.Question = q
		mustCreate(t, root, id, d)
		ids = append(ids, id)
	}
	return ids
}

// Review 4, P2-1: once the required decisions are read, the others are told
// with the edit and never refuse it, however many there are; and those
// only counted are still listed one by one where they are next shown.
func TestDecisionsBeyondTheRequiredOnesNeverRefuseAnEdit(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	// The required ones, a list of others and some only counted.
	ids := binding(t, root, render.MaxRequired+maxListed+2)
	// The first refusal is for the required ones and names the others too.
	first := edit(t, root, "src/hot/A.java").HookSpecificOutput.PermissionDecisionReason
	if !strings.Contains(first, "12 binding decision(s) beyond the 8") || !strings.Contains(first, "and 2 more") {
		t.Fatalf("the others were not told: %s", first)
	}
	for _, id := range ids[:render.MaxRequired] {
		explainAll(t, root, id)
	}
	for range 3 {
		if o := edit(t, root, "src/hot/A.java"); denied(o) || o.HookSpecificOutput.AdditionalContext != "" {
			t.Fatalf("stopped or told again: %+v", o)
		}
	}
	// Being counted is not being shown: reading the file lists the next ones.
	r, _ := read(t, root, "src/hot/A.java")
	if ctx := r.HookSpecificOutput.AdditionalContext; !strings.Contains(ctx, ids[18]) {
		t.Fatalf("counted decisions were treated as shown:\n%s", ctx)
	}
}

// Review 4, P2-1: unreadable record files stop at most one edit, however
// many there are.
func TestManyUnreadableFilesStopOneEdit(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	explainAll(t, root, preferredID)
	for i := range maxListed + 2 { // more than one list shows
		os.WriteFile(filepath.Join(root, corpus.DirName, "decisions", fmt.Sprintf("D-0000000B%04d.yaml", i)), []byte("id: [\n"), 0o644)
	}
	stops := 0
	for range 5 {
		if denied(edit(t, root, "src/ast/Node.java")) {
			stops++
		}
	}
	if stops != 1 {
		t.Fatalf("%d edits stopped", stops)
	}
	// One more breaks: it is told with the edit, which goes ahead.
	os.WriteFile(filepath.Join(root, corpus.DirName, "decisions", "D-0000000CZZZZ.yaml"), []byte("id: [\n"), 0o644)
	if o := edit(t, root, "src/ast/Node.java"); denied(o) || !strings.Contains(o.HookSpecificOutput.AdditionalContext, "D-0000000CZZZZ") {
		t.Fatalf("a further unreadable file: %+v", o)
	}
}

// Review 4, P3-2: an explanation read earlier is remembered when a newer
// one-line summary is shown, so the edit says the decision changed.
func TestChangeSinceReadingSurvivesANewNotice(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	explainAll(t, root, preferredID)
	mustCreate(t, root, "A-0000000000A1", &decision.Annotation{ID: "A-0000000000A1", Target: decision.Target{Decision: preferredID}, Text: "Found later.",
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation", Source: "test:fixture"}, Recorded: rec})
	read(t, root, "src/ast/Node.java") // shows the new summary
	if o := edit(t, root, "src/ast/Node.java"); !denied(o) || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, "(changed since you read it)") {
		t.Fatalf("%+v", o)
	}
}

// Review 3, P2-3: a binding decision beyond the required ones is told
// before the edit even when every required one has been read.
func TestNewDecisionBeyondTheRequiredOnesIsTold(t *testing.T) {
	t.Parallel()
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
	// It is told with the edit, which goes ahead: it is not required reading.
	o := edit(t, root, "src/A.java")
	if denied(o) || !strings.Contains(o.HookSpecificOutput.AdditionalContext, late) {
		t.Fatalf("the new decision was not told, or stopped the edit: %+v", o)
	}
	if o := edit(t, root, "src/A.java"); o.HookSpecificOutput.AdditionalContext != "" || denied(o) {
		t.Fatalf("told again: %+v", o)
	}
}

// Review 3, P2-3: a decision that a notice did not show is not marked as
// told; the next read shows it.
func TestReadMarksOnlyWhatItShowed(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	root := fixture(t)
	for i := range 30 {
		id := fmt.Sprintf("D-00000000%04d", i)
		d := newDecision(id, decision.ForcePreferred, "src/**")
		// As long as a statement may be as shown: a few fill a notice.
		d.Statement = strings.Repeat("Very long statement without a line break. ", HookBudget/40)[:decision.MaxStatement]
		if i%2 == 1 {
			d.Statement = strings.Repeat("\x01", decision.MaxStatement/4) // four bytes each as shown
		}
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

// An edit is let through only once the agent has received the summary
// that holds the decision's whole statement and force, however long the
// rest of the decision is: the receipt stands for the text that carries
// what the edit requires.
func TestTheSummaryThatLiftsARefusalHoldsTheWholeStatement(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	mustCreate(t, root, "Q-0000000000Q7", &decision.Question{ID: "Q-0000000000Q7", Text: "q", Recorded: rec})
	d := newDecision("D-0000000000N1", decision.ForceRequired, "src/long/**")
	d.Question = "Q-0000000000Q7"
	d.Statement = "STATEMENT " + strings.Repeat("with a condition at the end ", 80)[:decision.MaxStatement-len("STATEMENT ")]
	// Every other part asks for more than the summary has.
	long := strings.Repeat("A part far longer than a summary. ", render.SummaryBudget/10)
	d.Rationale, d.Context = long, long
	d.ReconsiderWhen = []decision.Reconsideration{{Text: long}}
	d.Options = []decision.Option{{ID: "O1", Text: long, Chosen: true}, {ID: "O2", Text: long, RejectedBecause: long}}
	mustCreate(t, root, d.ID, d)
	if !denied(edit(t, root, "src/long/A.java")) {
		t.Fatal("edit not refused before reading")
	}
	s := summary(t, root, d.ID)
	if !strings.Contains(s, d.Statement) || !strings.Contains(s, decision.ForceRequired.Meaning()) {
		t.Fatalf("the summary lacks the statement or the force:\n%s", s)
	}
	bash(t, root, s)
	if denied(edit(t, root, "src/long/A.java")) {
		t.Fatal("edit refused after the summary was received")
	}
}

func TestCompactionResetsDeliveriesInEveryRepository(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	root := fixture(t)
	outside := filepath.Join(t.TempDir(), "Other.java")
	cases := map[string]map[string]any{
		"outside repository": {"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": outside}},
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
	t.Parallel()
	root := fixture(t)
	o, _ := fire(t, root, map[string]any{"cwd": t.TempDir(), "hook_event_name": "PreToolUse", "tool_name": "Write",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src", "ast", "new", "Deep.java")}})
	if !denied(o) {
		t.Fatal("edit in scope not checked when cwd is outside the repository")
	}
}

func TestBrokenRecordDoesNotStopHooks(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	os.WriteFile(filepath.Join(root, corpus.DirName, "decisions", "D-0000000000X1.yaml"), []byte(": : :"), 0o644)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, "could not read 1 record file(s)") {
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
// A broken withdrawal could hide that a decision no longer applies, and a
// broken annotation that one binds; a broken question or reframing changes
// neither, so it does not stop an edit.
func TestEditTellsWhenTheDecisionsCouldNotAllBeRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		dir, id string
		stops   bool
	}{
		{"decisions", "D-0000000000R9", true},
		{"withdrawals", "W-0000000000R9", true},
		{"annotations", "A-0000000000R9", true},
		{"questions", "Q-0000000000R9", false},
		{"reframings", "R-0000000000R9", false},
		{"examinations", "X-0000000000R9", false},
	} {
		t.Run(c.dir, func(t *testing.T) {
			t.Parallel()
			root := fixture(t)
			explainAll(t, root, preferredID)
			broken := filepath.Join(root, corpus.DirName, c.dir, c.id+".yaml")
			os.MkdirAll(filepath.Dir(broken), 0o755)
			os.WriteFile(broken, []byte("id: "+c.id+"\nforce: required\n"), 0o644) // e.g. after a checkout
			o := edit(t, root, "src/ast/Node.java")
			if !c.stops {
				if denied(o) {
					t.Fatalf("stopped: %+v", o)
				}
				return
			}
			if !denied(o) || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, c.id+".yaml could not be read") ||
				!strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, "retry it to go ahead") {
				t.Fatalf("not told: %+v", o)
			}
			if denied(edit(t, root, "src/ast/Node.java")) {
				t.Fatal("blocked again after being told")
			}
			os.WriteFile(broken, []byte("id: [\n"), 0o644) // broken in a new way
			if !denied(edit(t, root, "src/ast/Node.java")) {
				t.Fatal("a new problem in the same corpus was not told")
			}
		})
	}
}

// Review P1-3: contradictions reach the agent through the hooks.
func TestContradictionsAreShownWithTheDecisions(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	Decision      string `json:"decision"`
	Reason        string `json:"reason"`
	SystemMessage string `json:"systemMessage"`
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
	t.Parallel()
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
	t.Parallel()
	root := fixture(t)
	mustCreate(t, root, "Q-0000000000Q9", &decision.Question{ID: "Q-0000000000Q9", Text: "Which Java?", Recorded: rec})
	r1 := newDecision("D-0000000000R1", decision.ForceRequired, "**")
	r1.Question = "Q-0000000000Q9"
	mustCreate(t, root, r1.ID, r1)
	// A scope that leaves files out does not cover the whole repository.
	mustCreate(t, root, "Q-0000000000Q8", &decision.Question{ID: "Q-0000000000Q8", Text: "Which build?", Recorded: rec})
	r2 := newDecision("D-0000000000R2", decision.ForceRequired, "**")
	r2.Question, r2.Scope.Exclude = "Q-0000000000Q8", []string{"docs/**"}
	mustCreate(t, root, r2.ID, r2)
	o, _ := fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, "(4 in effect)") || !strings.Contains(ctx, "D-0000000000R1 [required] statement D-0000000000R1") || strings.Contains(ctx, "D-0000000000R2") || strings.Contains(ctx, "- "+preferredID) {
		t.Fatalf("unexpected session context: %q", ctx)
	}
}

// tests/acceptance/summarize.sh counts refused edits and Stop checks by
// phrases of the hook's output; a reworded message would make it count
// zero without failing.
func TestAcceptanceSummaryPhrasesMatchHookOutput(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile("../../tests/acceptance/summarize.sh")
	if err != nil {
		t.Fatal(err)
	}
	phrases := regexp.MustCompile(`grep -c '([^']+)'`).FindAllStringSubmatch(string(script), -1)
	if len(phrases) == 0 {
		t.Fatal("no counted phrases found in summarize.sh")
	}
	root := fixture(t)
	outputs := edit(t, root, "src/ast/Node.java").HookSpecificOutput.PermissionDecisionReason + "\n" + StopChecklist + "\n" + ShellChangeHeading
	for _, p := range phrases {
		if !strings.Contains(outputs, p[1]) {
			t.Errorf("summarize.sh counts %q, which no hook output contains", p[1])
		}
	}
}
