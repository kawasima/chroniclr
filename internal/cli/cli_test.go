package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/claudecode"
	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/corpustest"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/render"
)

// TestMain keeps hook state in one directory for the package; each test
// names sessions of its own (sessionID), so tests run in parallel.
func TestMain(m *testing.M) {
	// Copied as chroniclr-source-demo, the test binary is the adapter the
	// acceptance test runs (fakeAdapter).
	if strings.HasPrefix(filepath.Base(os.Args[0]), "chroniclr-source-") {
		os.Exit(fakeAdapter(os.Args[1:]))
	}
	state, err := os.MkdirTemp("", "chroniclr-state-")
	if err != nil {
		panic(err)
	}
	os.Setenv("CHRONICLR_STATE_DIR", state)
	// The cache of sources and the user's imports.yaml are the test's own;
	// tests keep apart by the origins of their repositories.
	os.Setenv("CHRONICLR_CACHE_DIR", filepath.Join(state, "cache"))
	os.Setenv("CHRONICLR_CONFIG_DIR", filepath.Join(state, "config"))
	// The repositories of sourcesRepo may import their own demo sources.
	os.MkdirAll(filepath.Join(state, "config"), 0o755)
	var grants strings.Builder
	grants.WriteString("imports:\n")
	for _, name := range []string{"examine", "refuse", "pending", "accept"} {
		fmt.Fprintf(&grants, "  - into: example.com/me/%s\n    from: [demo:example.com/me/%s]\n", name, name)
	}
	os.WriteFile(filepath.Join(state, "config", "imports.yaml"), []byte(grants.String()), 0o644)
	code := m.Run()
	os.RemoveAll(state)
	os.Exit(code)
}

var (
	sessions   sync.Map // test and name to session ID
	sessionSeq atomic.Int64
)

// sessionID is the session of test t named name, its own even when the test
// runs again in the same process.
func sessionID(t *testing.T, name string) string {
	type key struct {
		t    *testing.T
		name string
	}
	id, _ := sessions.LoadOrStore(key{t, name}, fmt.Sprintf("%d-%s", sessionSeq.Add(1),
		regexp.MustCompile(`[^A-Za-z0-9_-]`).ReplaceAllString(t.Name()+"-"+name, "_")))
	return id.(string)
}

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, dir, stdin string, env map[string]string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	e := Env{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, Dir: dir,
		Getenv: func(k string) string { return env[k] },
		Now:    func() time.Time { return time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) },
		// No test directory is a Git repository: git would only fail.
		Git: func(string, ...string) string { return "" },
	}
	code := Run(e, args)
	return result{code, out.String(), errb.String()}
}

func TestRecordThenResolve(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if r := run(t, dir, "", nil, "init"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	q := recordJSON(t, dir, `{"text":"How are nodes typed?"}`, "question", "record")
	in := `{"question":"` + q + `","rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"Keep separate types","force":"preferred","scope":{"include":["src/ast/**"]}}`
	r := run(t, dir, in, map[string]string{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": "s1"}, "record", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var created struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &created)

	r = run(t, dir, "", nil, "resolve", "--path", "src/ast/Node.java", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var got struct {
		Decisions []struct{ ID, Force string }
	}
	json.Unmarshal([]byte(r.stdout), &got)
	if len(got.Decisions) != 1 || got.Decisions[0].ID != created.ID || got.Decisions[0].Force != "preferred" {
		t.Fatalf("unexpected resolve output: %s", r.stdout)
	}
	if r := run(t, dir, "", nil, "resolve", "--path", "docs/a.md", "--json"); !strings.Contains(r.stdout, `"decisions": []`) {
		t.Fatalf("unrelated path matched: %s", r.stdout)
	}
}

func TestRecordRejectsCallerSuppliedProvenance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	in := `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"x","scope":{"include":["**"]},"recorded":{"at":"2020-01-01T00:00:00Z","by":"human:maintainer"}}`
	if r := run(t, dir, in, map[string]string{"CLAUDECODE": "1"}, "record"); r.code == 0 {
		t.Fatal("record accepted caller-supplied recorded")
	}
}

func TestRecordDefaultsToPrecedent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"x","scope":{"include":["**"]}}`, nil, "record")
	r := run(t, dir, "", nil, "resolve", "--path", "a.go")
	if !strings.Contains(r.stdout, "[precedent]") {
		t.Fatalf("force did not default to precedent: %s", r.stdout)
	}
}

func TestExplainEndsWithReceiptAndFailsWithout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"x","scope":{"include":["**"]}}`, nil, "record", "--json")
	var created struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &created)

	r = run(t, dir, "", nil, "explain", created.ID[:6])
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	lines := strings.Split(strings.TrimRight(r.stdout, "\n"), "\n")
	if !strings.HasPrefix(lines[len(lines)-1], "Chroniclr-Explain-Receipt: "+created.ID+" sha256:") {
		t.Fatalf("last line is not the receipt:\n%s", r.stdout)
	}
	r = run(t, dir, "", nil, "explain", "D-ZZZZZZZZZZZZ")
	if r.code == 0 || strings.Contains(r.stdout+r.stderr, "Chroniclr-Explain-Receipt") {
		t.Fatalf("failed explain produced a receipt: %+v", r)
	}
}

func TestQuestionWithoutDecisionIsValid(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	r := run(t, dir, `{"text":"How should nodes represent resolution?"}`, nil, "question", "record", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var q struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &q)
	// A failed decision write leaves the question as an open question.
	if r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"`+q.ID+`","statement":"","scope":{"include":["**"]}}`, nil, "record"); r.code == 0 {
		t.Fatal("invalid decision accepted")
	}
	if r := run(t, dir, "", nil, "validate"); r.code != 0 || !strings.Contains(r.stdout, "1 questions, 0 decisions") {
		t.Fatalf("validate: %+v", r)
	}
	if r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"Q-ZZZZZZZZZZZZ","statement":"x","scope":{"include":["**"]}}`, nil, "record"); r.code == 0 {
		t.Fatal("decision referencing a missing question accepted")
	}
	if r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"`+q.ID+`","statement":"x","scope":{"include":["**"]}}`, nil, "record"); r.code != 0 {
		t.Fatal(r.stderr)
	}
}

func TestRecordFillsClaimRecorderFromEnvironment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	agent := map[string]string{"CLAUDECODE": "1"}
	in := `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"x","scope":{"include":["**"]},"claims":[{"text":"t","kind":"fact","provenance":{"assertedBy":"human:maintainer","source":"test:fixture","extraction":"summary"}}]}`
	r := run(t, dir, in, agent, "record", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var created struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &created)
	out := run(t, dir, "", nil, "explain", created.ID, "--section", "claims").stdout
	if !strings.Contains(out, "C1 [fact, unverified, asserted by human:maintainer, summary]") || !strings.Contains(out, "Asserted by human:maintainer, recorded by agent:claude-code (summary of test:fixture)") {
		t.Fatalf("unexpected explain output:\n%s", out)
	}
	forged := strings.Replace(in, `"extraction":"summary"`, `"extraction":"summary","recordedBy":"human:maintainer"`, 1)
	if r := run(t, dir, forged, agent, "record"); r.code == 0 {
		t.Fatal("caller-supplied recordedBy accepted")
	}
}

func recordJSON(t *testing.T, dir, in string, args ...string) string {
	t.Helper()
	r := run(t, dir, in, nil, append(args, "--json")...)
	if r.code != 0 {
		t.Fatalf("%v: %s", args, r.stderr)
	}
	var created struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &created)
	return created.ID
}

func TestSupersedeKeepsHistoryAndResolvesToSuccessor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q := recordJSON(t, dir, `{"text":"How to represent nodes?"}`, "question", "record")
	old := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"`+q+`","statement":"Two types","force":"preferred","scope":{"include":["src/**"]}}`, "record")
	if r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"`+q+`","statement":"Rival","scope":{"include":["src/**"]}}`, nil, "record"); r.code == 0 {
		t.Fatal("second current decision for the same question accepted")
	}
	next := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"One generic type with a phase parameter","force":"preferred","scope":{"include":["src/**"]}}`, "supersede", old)

	r := run(t, dir, "", nil, "resolve", "--path", "src/A.java", "--json")
	if !strings.Contains(r.stdout, next) || strings.Contains(r.stdout, old) {
		t.Fatalf("resolve after supersede: %s", r.stdout)
	}
	out := run(t, dir, "", nil, "explain", old).stdout
	if !strings.Contains(out, "Status: superseded") || !strings.Contains(out, "Superseded by: "+next) {
		t.Fatalf("explain of old decision:\n%s", out)
	}
	if out := run(t, dir, "", nil, "explain", next).stdout; !strings.Contains(out, "Question "+q) || !strings.Contains(out, "Supersedes: "+old) {
		t.Fatalf("successor did not inherit the question or record supersedes:\n%s", out)
	}
	if r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"x","scope":{"include":["**"]}}`, nil, "supersede", old); r.code == 0 {
		t.Fatal("superseding a superseded decision accepted")
	}
	if r := run(t, dir, "", nil, "withdraw", next, "--reason", "Reverted"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if out := run(t, dir, "", nil, "explain", old).stdout; !strings.Contains(out, "Status: superseded") {
		t.Fatal("withdrawing the successor revived the predecessor")
	}
	if r := run(t, dir, "", nil, "validate"); r.code != 0 {
		t.Fatalf("validate: %s %s", r.stdout, r.stderr)
	}
}

func TestReframeAndAnnotateShowInExplain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q1 := recordJSON(t, dir, `{"text":"How do we send updated data to system B?"}`, "question", "record")
	q2 := recordJSON(t, dir, `{"text":"How does system B learn about changes?"}`, "question", "record")
	d := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"`+q1+`","statement":"Send IDs over SQS and let B read the shared database","scope":{"include":["sync/**"]},
		"claims":[{"text":"Payloads exceed the SQS message size limit","kind":"fact","provenance":{"assertedBy":"human","source":"test:fixture","extraction":"summary"}}]}`, "record")
	recordJSON(t, dir, `{"from":"`+q1+`","to":"`+q2+`","relation":"broader","reason":"Sending updated data was one possible answer, not the goal."}`, "reframe")
	recordJSON(t, dir, `{"target":{"decision":"`+d+`","claim":"C1"},"status":"refuted","text":"Only 2% of payloads exceed the limit.","provenance":{"assertedBy":"agent","source":"metrics:sync-sizes","extraction":"observation"}}`, "annotate")
	out := run(t, dir, "", nil, "explain", d).stdout + run(t, dir, "", nil, "explain", d, "--section", "related").stdout
	for _, want := range []string{
		"## Reframed questions",
		q2 + " is broader than this question",
		"Sending updated data was one possible answer",
		"## Added after the decision",
		"on claim C1, marking it refuted",
		"Warning: claim C1 of " + d + " has been refuted",
		"Status: current",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if r := run(t, dir, `{"target":{"decision":"`+d+`","claim":"C1"},"status":"confirmed","text":"x","provenance":{"assertedBy":"agent","recordedBy":"human","source":"test:fixture","extraction":"observation"}}`, nil, "annotate"); r.code == 0 {
		t.Fatal("caller-supplied recordedBy accepted on annotate")
	}
}

func TestRenderHasNoReceipt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	id := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"x","scope":{"include":["**"]}}`, "record")
	r := run(t, dir, "", nil, "render")
	if r.code != 0 || !strings.Contains(r.stdout, "# "+id) || strings.Contains(r.stdout, "Chroniclr-Explain-Receipt") {
		t.Fatalf("render output: %+v", r)
	}
}

func TestCommandsRefuseEmptyDecisionReferences(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"only one","scope":{"include":["**"]}}`, "record")
	if r := run(t, dir, "", nil, "withdraw", "", "--reason", "x"); r.code == 0 {
		t.Fatal("withdraw with an empty id succeeded")
	}
	if r := run(t, dir, `{"text":"later","provenance":{"assertedBy":"agent","source":"test:fixture","extraction":"observation"}}`, nil, "annotate"); r.code == 0 {
		t.Fatal("annotate without a target succeeded")
	}
	if r := run(t, dir, "", nil, "explain", ""); r.code == 0 {
		t.Fatal("explain with an empty id succeeded")
	}
}

const grounds = `"rationale":"r","reconsiderWhen":[{"text":"x"}],`

// Review P1-2: every decision says why and when to revisit it, and a
// binding decision names its question.
func TestRecordRequiresGrounds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	cases := map[string]string{
		"no rationale":           `{"reconsiderWhen":[{"text":"x"}],"statement":"Use Redis","scope":{"include":["src/**"]}}`,
		"no reconsider":          `{"rationale":"r","statement":"Use Redis","scope":{"include":["src/**"]}}`,
		"required, no question":  `{` + grounds + `"statement":"Use Redis","force":"required","scope":{"include":["src/**"]}}`,
		"preferred, no question": `{` + grounds + `"statement":"Use Redis","force":"preferred","scope":{"include":["src/**"]}}`,
		"option without chosen":  `{` + grounds + `"statement":"Use Redis","scope":{"include":["src/**"]},"options":[{"text":"Redis","chosen":true},{"text":"Caffeine"}]}`,
	}
	for name, in := range cases {
		if r := run(t, dir, in, nil, "record"); r.code == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	if r := run(t, dir, "", nil, "validate"); !strings.Contains(r.stdout, "0 decisions") {
		t.Fatalf("a rejected record was written: %s", r.stdout)
	}
}

// Review P2-5.
func TestRecordInputFollowsRecordRules(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	for name, in := range map[string]string{
		"duplicate key":   `{` + grounds + `"statement":"Use Redis","statement":"Use Caffeine","scope":{"include":["src/**"]}}`,
		"null":            `{` + grounds + `"statement":"Use Redis","question":null,"scope":{"include":["src/**"]}}`,
		"capitalized key": `{` + grounds + `"Statement":"Use Redis","scope":{"include":["src/**"]}}`,
		"unknown field":   `{` + grounds + `"statement":"Use Redis","severity":"high","scope":{"include":["src/**"]}}`,
	} {
		if r := run(t, dir, in, nil, "record"); r.code == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRecordNumbersLocalIDsAfterGivenOnes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	id := recordJSON(t, dir, `{`+grounds+`"statement":"s","scope":{"include":["**"]},
		"options":[{"text":"a","chosen":true},{"id":"O1","text":"b","chosen":false}]}`, "record")
	out := run(t, dir, "", nil, "explain", id).stdout
	if !strings.Contains(out, "- O1 (rejected) b") || !strings.Contains(out, "- O2 (chosen) a") {
		t.Fatalf("local ids:\n%s", out)
	}
}

func TestExplainPrintsABoundedSummaryAndPagedSections(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	long := strings.Repeat("A long context sentence. ", render.PageBudget/20) // longer than a page
	id := recordJSON(t, dir, `{`+grounds+`"statement":"s","context":"`+long+`","scope":{"include":["**"]}}`, "record")
	summary := run(t, dir, "", nil, "explain", id)
	if summary.code != 0 || len(summary.stdout) > render.SummaryBudget || !strings.Contains(summary.stdout, "Context: left out for space; it is in section context.") {
		t.Fatalf("summary (%d bytes):\n%.400s", len(summary.stdout), summary.stdout)
	}
	if r := run(t, dir, "", nil, "explain", id, "--page", "2"); r.code == 0 {
		t.Fatal("--page without --section accepted")
	}
	first := run(t, dir, "", nil, "explain", id, "--section", "context")
	if first.code != 0 || !strings.Contains(first.stdout, "Continued: run `chroniclr explain "+id+" --section context --page 2 --of ") || strings.Contains(first.stdout, "Chroniclr-Explain-Receipt") {
		t.Fatalf("section page 1:\n%.400s", first.stdout)
	}
	if r := run(t, dir, "", nil, "explain", id, "--section", "context", "--page", "99"); r.code == 0 {
		t.Fatal("page past the end accepted")
	}
}

// A section is cut from what its summary was cut from: the summary's
// command for the sections carries the digest of what explain shows, the
// section names it, and its pages carry it on (#3). A section or page asked
// for with it is refused, pointing to the summary, after anything that
// changes what explain shows of the decision, and shown after anything
// that does not.
func TestASectionIsOfWhatItsSummaryWasCutFrom(t *testing.T) {
	t.Parallel()
	of := regexp.MustCompile("--of ([0-9a-f]+) --section <[a-z|]+>`")
	next := regexp.MustCompile("Continued: run `chroniclr ([^`]+)`")
	note := `"text":"later","provenance":{"assertedBy":"agent","source":"test:fixture","extraction":"observation"}}`
	type change = func(t *testing.T, dir, id, q string)
	record := func(stdin string, args ...string) change {
		return func(t *testing.T, dir, id, q string) {
			fill := strings.NewReplacer("<D>", id, "<Q>", q)
			filled := make([]string, len(args))
			for i, a := range args {
				filled[i] = fill.Replace(a)
			}
			if r := run(t, dir, fill.Replace(stdin), nil, filled...); r.code != 0 {
				t.Fatalf("%v: %s", args, r.stderr)
			}
		}
	}
	broken := filepath.Join(".chroniclr", "annotations", "A-000000000000.yaml")
	breakFile := func(t *testing.T, dir, _, _ string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, broken)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, broken), []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name           string
		before, during change
		refused        bool
		question       bool // the decision answers a question
	}{
		{name: "nothing changed"},
		{name: "a record about another decision", during: record(`{`+grounds+`"statement":"other","scope":{"include":["x/**"]}}`, "record")},
		{name: "an annotation", during: record(`{"target":{"decision":"<D>"},`+note, "annotate"), refused: true},
		{name: "a withdrawal", during: func(t *testing.T, dir, id, _ string) { run(t, dir, "", nil, "withdraw", id, "--reason", "r") }, refused: true},
		{name: "a successor", during: record(`{`+grounds+`"statement":"next","scope":{"include":["**"]}}`, "supersede", "<D>"), refused: true},
		{name: "a reframing", during: func(t *testing.T, dir, id, q string) {
			other := recordJSON(t, dir, `{"text":"A broader question?"}`, "question", "record")
			record(`{"from":"<Q>","to":"`+other+`","relation":"broader","reason":"r"}`, "reframe")(t, dir, id, q)
		}, refused: true, question: true},
		{name: "a record file became unreadable", during: breakFile, refused: true},
		{name: "a record file became readable", before: breakFile, during: func(t *testing.T, dir, _, _ string) { os.Remove(filepath.Join(dir, broken)) }, refused: true},
	}
	long := strings.Repeat("A long context sentence. ", render.PageBudget/20) // two pages
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			run(t, dir, "", nil, "init")
			q, answers := "", ""
			if tc.question {
				q = recordJSON(t, dir, `{"text":"How?"}`, "question", "record")
				answers = `"question":"` + q + `",`
			}
			id := recordJSON(t, dir, `{`+grounds+answers+`"statement":"s","context":"`+long+`","scope":{"include":["**"]}}`, "record")
			if tc.before != nil {
				tc.before(t, dir, id, q)
			}
			m := of.FindStringSubmatch(run(t, dir, "", nil, "explain", id).stdout)
			if m == nil {
				t.Fatal("the summary does not give the command for the sections with --of")
			}
			first := run(t, dir, "", nil, "explain", id, "--section", "context", "--of", m[1])
			cont := next.FindStringSubmatch(first.stdout)
			if first.code != 0 || !strings.Contains(first.stdout, "(section context of "+m[1]+")") || cont == nil || !strings.Contains(cont[1], "--of "+m[1]) {
				t.Fatalf("page 1:\n%.400s\n%s", first.stdout, first.stderr)
			}
			if tc.during != nil {
				tc.during(t, dir, id, q)
			}
			for _, args := range [][]string{shellWords(t, cont[1]), {"explain", id, "--section", "related", "--of", m[1]}} {
				got := run(t, dir, "", nil, args...)
				if refused := got.code != 0; refused != tc.refused {
					t.Fatalf("%v: refused %v, want %v\n%s", args, refused, tc.refused, got.stderr)
				}
				if tc.refused && !strings.Contains(got.stderr, "Read the summary again: `chroniclr explain "+id+"`") {
					t.Fatalf("%v: %s", args, got.stderr)
				}
			}
		})
	}
}

// The command that continues a section works as printed with --root, for
// a path that needs quoting.
func TestASectionContinuesWithRoot(t *testing.T) {
	t.Parallel()
	dir, elsewhere := filepath.Join(t.TempDir(), "my corpus"), t.TempDir()
	os.MkdirAll(dir, 0o755)
	run(t, dir, "", nil, "init")
	long := strings.Repeat("A long context sentence. ", render.PageBudget/20)
	id := recordJSON(t, dir, `{`+grounds+`"statement":"s","context":"`+long+`","scope":{"include":["**"]}}`, "record")
	summary := run(t, elsewhere, "", nil, "--root", dir, "explain", id).stdout
	m := regexp.MustCompile("--of ([0-9a-f]+) --section <[a-z|]+>`").FindStringSubmatch(summary)
	if m == nil {
		t.Fatalf("summary:\n%s", summary)
	}
	first := run(t, elsewhere, "", nil, "--root", dir, "explain", id, "--section", "context", "--of", m[1])
	cont := regexp.MustCompile("Continued: run `chroniclr ([^`]+)`").FindStringSubmatch(first.stdout)
	if cont == nil {
		t.Fatalf("page 1:\n%.400s\n%s", first.stdout, first.stderr)
	}
	if r := run(t, elsewhere, "", nil, shellWords(t, cont[1])...); r.code != 0 || !strings.Contains(r.stdout, "(page 2 of ") {
		t.Fatalf("%s: %d %s\n%.300s", cont[1], r.code, r.stderr, r.stdout)
	}
}

// Review P1-2 (second round): resolve tells "nothing covers this" apart from
// "could not check".
func TestResolveSaysWhenItCouldNotCheckEverything(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	if r := run(t, dir, "", nil, "resolve", "--path", "src/A.java"); !strings.Contains(r.stdout, "No decisions cover src/A.java.") {
		t.Fatalf("empty corpus: %s", r.stdout)
	}
	os.MkdirAll(filepath.Join(dir, ".chroniclr", "decisions"), 0o755)
	os.WriteFile(filepath.Join(dir, ".chroniclr", "decisions", "D-0000000000B9.yaml"), []byte("id: [\n"), 0o644)
	r := run(t, dir, "", nil, "resolve", "--path", "src/A.java")
	if strings.Contains(r.stdout, "No decisions cover") || !strings.Contains(r.stdout, "Incomplete: 1 record file(s) could not be read") {
		t.Fatalf("incomplete resolve:\n%s", r.stdout)
	}
	if r := run(t, dir, "", nil, "resolve", "--path", "src/A.java", "--json"); !strings.Contains(r.stdout, `"complete": false`) {
		t.Fatalf("json: %s", r.stdout)
	}
	if r := run(t, dir, "", nil, "explain", "D-0000000000B9"); !strings.Contains(r.stderr, "exists but") {
		t.Fatalf("explain of an unreadable decision: %s", r.stderr)
	}
}

// Review P2-2 (second round): an edit refused from another working
// directory can be resumed by running exactly what the refusal says.
func TestRefusedEditCanBeResumedFromAnotherDirectory(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	repo := filepath.Join(workspace, "project-a")
	os.MkdirAll(repo, 0o755)
	run(t, repo, "", nil, "init")
	q := recordJSON(t, repo, `{"text":"How?"}`, "question", "record")
	id := recordJSON(t, repo, `{`+grounds+`"question":"`+q+`","statement":"Keep it","force":"required","scope":{"include":["src/**"]}}`, "record")
	hook := func(event map[string]any) string {
		event["session_id"], event["cwd"] = sessionID(t, "resume"), workspace
		raw, _ := json.Marshal(event)
		var out bytes.Buffer
		claudecode.Handle(bytes.NewReader(raw), &out)
		return out.String()
	}
	editEvent := map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(repo, "src", "A.java")}}
	var refusal struct {
		Out struct {
			Reason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	json.Unmarshal([]byte(hook(editEvent)), &refusal)
	m := regexp.MustCompile("`chroniclr (--root [^`]*) explain <ID>`").FindStringSubmatch(refusal.Out.Reason)
	if m == nil {
		t.Fatalf("refusal does not name the corpus: %s", refusal)
	}
	// The agent runs the command it was given, from the workspace.
	r := run(t, workspace, "", nil, append(shellWords(t, m[1]), "explain", id)...)
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	hook(map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input":    map[string]any{"command": "chroniclr --root " + repo + " explain " + id},
		"tool_response": map[string]any{"stdout": r.stdout}})
	if out := hook(editEvent); strings.Contains(out, "deny") {
		t.Fatalf("still refused: %s", out)
	}
	if r := run(t, workspace, "", nil, "--root", workspace, "resolve", "--path", "x"); r.code == 0 {
		t.Fatal("--root without a corpus accepted")
	}
}

// Review P1-3: validate and resolve report the same inconsistencies.
func TestConflictsAreReportedByValidateAndResolve(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	a := recordJSON(t, dir, `{`+grounds+`"statement":"Use Redis","scope":{"include":["src/**"]}}`, "record")
	if r := run(t, dir, `{`+grounds+`"statement":"Do not use Redis","scope":{"include":["src/**"]},"relations":[{"type":"conflicts_with","target":"`+a+`"}]}`, nil, "record"); r.code == 0 {
		t.Fatal("a decision in conflict with a current one was recorded")
	}
	// Records from another branch arrive by merge, not through chroniclr.
	b := "D-0000000000B2"
	os.WriteFile(filepath.Join(dir, ".chroniclr", "decisions", b+".yaml"), []byte(`id: `+b+`
statement: Do not use Redis
rationale: r
force: precedent
scope:
  include:
  - src/**
reconsiderWhen:
- text: x
relations:
- type: conflicts_with
  target: `+a+`
recorded:
  at: '2026-12-05T00:00:00Z'
  by: human
`), 0o644)
	if r := run(t, dir, "", nil, "validate"); r.code == 0 || !strings.Contains(r.stdout, "error: "+a+" and "+b+" are both current but conflict") && !strings.Contains(r.stdout, "error: "+b+" and "+a) {
		t.Fatalf("validate: %+v", r)
	}
	r := run(t, dir, "", nil, "resolve", "--path", "src/x.go")
	if !strings.Contains(r.stdout, "error:") || !strings.Contains(r.stdout, "conflict") {
		t.Fatalf("resolve does not show the conflict:\n%s", r.stdout)
	}
}

func TestAnnotateStoresTheFullDecisionID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	d := recordJSON(t, dir, `{`+grounds+`"statement":"s","scope":{"include":["**"]}}`, "record")
	a := recordJSON(t, dir, `{"target":{"decision":"`+d[:6]+`"},"text":"later","provenance":{"assertedBy":"agent","source":"test:fixture","extraction":"observation"}}`, "annotate")
	raw, _ := os.ReadFile(filepath.Join(dir, ".chroniclr", "annotations", a+".yaml"))
	if !strings.Contains(string(raw), "decision: "+d) {
		t.Fatalf("annotation stored:\n%s", raw)
	}
}

// Every command a notice suggests must work as printed from the directory
// the agent is in. Review of the second review: a repository-relative path
// was read relative to the working directory.
func TestSuggestedResolveWorksFromWhereTheAgentIs(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	repo := filepath.Join(workspace, "project-a")
	os.MkdirAll(filepath.Join(repo, "src", "deep"), 0o755)
	run(t, repo, "", nil, "init")
	for i := range 12 { // more than one notice lists
		id := fmt.Sprintf("D-00000000%04d", i)
		corpustest.Write(t, repo, id, &decision.Decision{ID: id, Statement: fmt.Sprintf("Decision %d", i), Rationale: "r",
			RecordedForce: decision.ForcePrecedent, Scope: decision.Scope{Include: []string{"src/**"}},
			ReconsiderWhen: []decision.Reconsideration{{Text: "x"}}, Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}})
	}
	target := filepath.Join(repo, "src", "A.java")
	suggested := regexp.MustCompile("`(chroniclr [^`]*resolve --path [^`]*)`")
	for _, cwd := range []string{workspace, filepath.Join(repo, "src", "deep"), repo} {
		raw, _ := json.Marshal(map[string]any{"session_id": sessionID(t, filepath.Base(cwd)), "cwd": cwd, "hook_event_name": "PostToolUse",
			"tool_name": "Read", "tool_input": map[string]any{"file_path": target}})
		var out bytes.Buffer
		claudecode.Handle(bytes.NewReader(raw), &out)
		m := suggested.FindStringSubmatch(out.String())
		if m == nil {
			t.Fatalf("from %s: no resolve command in %s", cwd, out.String())
		}
		r := run(t, cwd, "", nil, shellWords(t, m[1])[1:]...)
		if r.code != 0 || !strings.Contains(r.stdout, "Decisions covering src/A.java") {
			t.Errorf("from %s, `%s` gave: %s%s", cwd, m[1], r.stdout, r.stderr)
		}
	}
}

func TestInitHonoursRoot(t *testing.T) {
	t.Parallel()
	cwd, target := t.TempDir(), t.TempDir()
	if r := run(t, cwd, "", nil, "--root", target, "init"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if _, err := os.Stat(filepath.Join(target, ".chroniclr")); err != nil {
		t.Fatal("not created under --root")
	}
	if _, err := os.Stat(filepath.Join(cwd, ".chroniclr")); err == nil {
		t.Fatal("created in the working directory")
	}
}

// A refutation that cannot be read must not look like no refutation.
func TestChallengeSaysWhenARecordAboutItCouldNotBeRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	d := recordJSON(t, dir, `{`+grounds+`"statement":"Keep it","scope":{"include":["src/**"]},
		"claims":[{"text":"It is fast","kind":"fact","provenance":{"assertedBy":"agent","extraction":"inference"}}]}`, "record")
	a := recordJSON(t, dir, `{"target":{"decision":"`+d+`","claim":"C1"},"status":"refuted","text":"It is slow.","provenance":{"assertedBy":"agent","source":"bench:x","extraction":"observation"}}`, "annotate")
	path := filepath.Join(dir, ".chroniclr", "annotations", a+".yaml")
	data, _ := os.ReadFile(path)
	os.WriteFile(path, append(data, "unexpected: 1\n"...), 0o644)
	out := run(t, dir, "", nil, "challenge", d).stdout
	if !strings.Contains(out, "Incomplete: 1 record file(s) could not be read, so this list may lack") {
		t.Fatalf("challenge does not say it may be incomplete:\n%s", out)
	}
}

func TestValidateCanBePaged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	os.MkdirAll(filepath.Join(dir, ".chroniclr", "decisions"), 0o755)
	for i := range 150 { // 150 lines of about 160 bytes exceed one 16 KiB page
		os.WriteFile(filepath.Join(dir, ".chroniclr", "decisions", fmt.Sprintf("D-00000000%04d.yaml", i)), []byte("id: [\n"), 0o644)
	}
	all := run(t, dir, "", nil, "validate")
	first := run(t, dir, "", nil, "validate", "--page", "1")
	if all.code == 0 || first.code == 0 {
		t.Fatal("errors not reported in the exit code")
	}
	if len(first.stdout) > 17*1024 || len(all.stdout) <= len(first.stdout) {
		t.Fatalf("page 1 is %d bytes of %d:\n%.300s", len(first.stdout), len(all.stdout), first.stdout)
	}
	next := continuation(t, first.stdout)
	if r := run(t, dir, "", nil, next...); !strings.Contains(r.stdout, "(page 2 of ") {
		t.Fatalf("continuation %q: %+v", next, r)
	}
	// Review 4, P3-3: a record added between pages moves the boundaries;
	// the continuation says so instead of skipping or repeating records.
	os.WriteFile(filepath.Join(dir, ".chroniclr", "decisions", "D-0000000000ZZ.yaml"), []byte("id: [\n"), 0o644)
	if r := run(t, dir, "", nil, next...); r.code == 0 || !strings.Contains(r.stderr, "the output changed since the earlier page") || !strings.Contains(r.stderr, "chroniclr validate --page 1") {
		t.Fatalf("continuation over a changed corpus: %+v", r)
	}
}

// continuation returns the arguments of the command a page names for the
// next one.
func continuation(t *testing.T, page string) []string {
	t.Helper()
	m := regexp.MustCompile("Continued: run `chroniclr ([^`]+)`").FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no continuation in:\n%s", page)
	}
	return shellWords(t, m[1])
}

// shellWords splits a command line the way a POSIX shell would.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	out, err := exec.Command("sh", "-c", "set -- "+line+"; printf '%s\\0' \"$@\"").Output()
	if err != nil {
		t.Fatalf("sh: %v (%s)", err, line)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// Review 3, P2-2: the continuation a paged resolve prints works from a
// subdirectory, for a path that needs quoting.
func TestResolveContinuesFromASubdirectoryWithAnAwkwardPath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "my repo")
	sub := filepath.Join(dir, "it's here", "deep")
	os.MkdirAll(sub, 0o755)
	run(t, dir, "", nil, "init")
	// The corpus is only the setting here, so its files are written
	// directly: recording each through the CLI would load the corpus once
	// per record.
	os.MkdirAll(filepath.Join(dir, ".chroniclr", "decisions"), 0o755)
	long := strings.Repeat("A statement long enough to fill pages. ", 8) // clipped to 300 bytes per line
	for i := range 60 {                                                  // 60 lines of about 330 bytes exceed one 16 KiB page
		id := fmt.Sprintf("D-00000000%04d", i)
		data, err := corpus.EncodeYAML(&decision.Decision{ID: id, Statement: fmt.Sprintf("%d %s", i, long), Rationale: "r", RecordedForce: decision.ForcePrecedent,
			Scope: decision.Scope{Include: []string{"**"}}, ReconsiderWhen: []decision.Reconsideration{{Text: "x"}},
			Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent"}})
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, ".chroniclr", "decisions", id+".yaml"), data, 0o644)
	}
	target := filepath.Join(dir, "it's here", "A $x.java")
	first := run(t, sub, "", nil, "resolve", "--path", target)
	m := regexp.MustCompile("Continued: run `([^`]*)`").FindStringSubmatch(first.stdout)
	if first.code != 0 || m == nil {
		t.Fatalf("no continuation:\n%.500s", first.stdout)
	}
	args := shellWords(t, m[1])
	second := run(t, sub, "", nil, args[1:]...)
	if second.code != 0 || !strings.Contains(second.stdout, "# Resolve 'it'\\''s here/A $x.java' (page 2 of") {
		t.Fatalf("`%s` gave:\n%.500s%s", m[1], second.stdout, second.stderr)
	}
}

// Review 3, P2-4: challenge says when a reframing, which may reshape the
// question it answers, could not be read.
func TestChallengeSaysWhenAReframingCouldNotBeRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	d := recordJSON(t, dir, `{`+grounds+`"statement":"Keep it","scope":{"include":["src/**"]}}`, "record")
	os.MkdirAll(filepath.Join(dir, ".chroniclr", "reframings"), 0o755)
	os.WriteFile(filepath.Join(dir, ".chroniclr", "reframings", "R-000000000001.yaml"), []byte("from: [\n"), 0o644)
	if out := run(t, dir, "", nil, "challenge", d).stdout; !strings.Contains(out, "Incomplete: 1 record file(s) could not be read") {
		t.Fatalf("challenge:\n%s", out)
	}
}

func TestSupersedeKeepsForceUnlessInputWeakensIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q1 := recordJSON(t, dir, `{"text":"How to represent nodes?"}`, "question", "record")
	q2 := recordJSON(t, dir, `{"text":"How to store symbols?"}`, "question", "record")
	body := func(extra string) string {
		return `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"s","scope":{"include":["src/**"]}` + extra + `}`
	}
	force := func(id string) string {
		t.Helper()
		for _, line := range strings.Split(run(t, dir, "", nil, "explain", id).stdout, "\n") {
			if f, ok := strings.CutPrefix(line, "Force: "); ok {
				f, _, _ = strings.Cut(f, ".") // its meaning follows
				return f
			}
		}
		return ""
	}

	if f := force(recordJSON(t, dir, body(""), "record")); f != "precedent" {
		t.Fatalf("record without force: %s, want precedent", f)
	}

	pref := recordJSON(t, dir, body(`,"question":"`+q1+`","force":"preferred"`), "record")
	next := recordJSON(t, dir, body(""), "supersede", pref)
	if f := force(next); f != "preferred" {
		t.Fatalf("successor without force: %s, want preferred", f)
	}

	req := recordJSON(t, dir, body(`,"question":"`+q2+`","force":"required"`), "record")
	r := run(t, dir, body(`,"question":"`+q1+`"`), nil, "supersede", next, req, "--json")
	var created struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &created)
	merged := created.ID
	if f := force(merged); f != "required" {
		t.Fatalf("merge without force: %s, want the strongest, required", f)
	}
	if !strings.Contains(r.stderr, "answers "+q1+", not "+q2) {
		t.Fatalf("leaving a question unanswered not reported: %q", r.stderr)
	}

	r = run(t, dir, body(`,"force":"precedent"`), nil, "supersede", merged, "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	if !strings.Contains(r.stderr, "precedent, weaker than "+merged+" (required)") {
		t.Fatalf("weakening not reported: %q", r.stderr)
	}
	var weak struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &weak)
	if f := force(weak.ID); f != "precedent" {
		t.Fatalf("explicitly weakened successor stored as %s", f)
	}
	if r := run(t, dir, body(`,"force":7`), nil, "supersede", weak.ID); r.code == 0 || !strings.Contains(r.stderr, "force") {
		t.Fatalf("a force that is not a string: code %d, %s", r.code, r.stderr)
	}
	if r := run(t, dir, "", nil, "validate"); r.code != 0 {
		t.Fatalf("validate: %s %s", r.stdout, r.stderr)
	}
}

// The harm in issue #2 was that later edits no longer had to read the
// replaced decision. This checks that through the hook, not only the force.
func TestSupersededPreferredDecisionStillBlocksUnreadEdits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q := recordJSON(t, dir, `{"text":"How to represent nodes?"}`, "question", "record")
	old := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"question":"`+q+`","statement":"Two types","force":"preferred","scope":{"include":["src/**"]}}`, "record")
	next := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"One generic type","scope":{"include":["src/**"]}}`, "supersede", old)

	ev, _ := json.Marshal(map[string]any{"session_id": sessionID(t, "edit"), "cwd": dir, "hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(dir, "src", "A.java")}})
	r := run(t, dir, string(ev), nil, "hook")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	if !strings.Contains(r.stdout, `"permissionDecision":"deny"`) || !strings.Contains(r.stdout, next) {
		t.Fatalf("edit under the successor of a preferred decision was not refused: %s", r.stdout)
	}
}

// The README's table of commands lists every command, and only those.
func TestTheReadmeListsEveryCommand(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z]+)").FindAllStringSubmatch(string(readme), -1) {
		listed[m[1]] = true
	}
	for name := range commands {
		if !listed[name] {
			t.Errorf("README does not list %s", name)
		}
		delete(listed, name)
	}
	for name := range listed {
		t.Errorf("README lists %s, which is no command", name)
	}
}

// A raise applies to the decision in effect, is refused where it would
// leave a binding decision without a question, and is what a successor
// inherits and is said to give up.
func TestARaiseIsWhatSupersedeKeeps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q := recordJSON(t, dir, `{"text":"How to represent nodes?"}`, "question", "record")
	body := `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"s","scope":{"include":["src/**"]},"question":"` + q + `"}`
	raise := func(id string) result {
		return run(t, dir, `{"target":{"decision":"`+id+`"},"force":"preferred","text":"built on since","provenance":{"assertedBy":"agent","source":"code:x","extraction":"observation"}}`, nil, "annotate")
	}
	loose := recordJSON(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"t","scope":{"include":["lib/**"]}}`, "record")
	if r := raise(loose); r.code == 0 || !strings.Contains(r.stderr, "question") {
		t.Fatalf("raise of a decision without a question: code %d, %s", r.code, r.stderr)
	}
	d := recordJSON(t, dir, body, "record")
	if r := raise(d); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if out := run(t, dir, "", nil, "explain", d).stdout; !strings.Contains(out, "Force: preferred.") || !strings.Contains(out, "on the decision, raising its force to preferred") {
		t.Fatalf("explain does not say the force was raised:\n%s", out)
	}
	ev, _ := json.Marshal(map[string]any{"session_id": sessionID(t, "raise"), "cwd": dir, "hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(dir, "src", "A.java")}})
	if r := run(t, dir, string(ev), nil, "hook"); !strings.Contains(r.stdout, `"permissionDecision":"deny"`) || !strings.Contains(r.stdout, d+" [preferred]") {
		t.Fatalf("an edit under a raised precedent was not refused: %s", r.stdout)
	}
	next := recordJSON(t, dir, body, "supersede", d)
	if r := raise(d); r.code == 0 || !strings.Contains(r.stderr, "not current") {
		t.Fatalf("raise of a replaced decision: code %d, %s", r.code, r.stderr)
	}
	if out := run(t, dir, "", nil, "explain", next).stdout; !strings.Contains(out, "Force: preferred.") {
		t.Fatalf("successor without force did not inherit the raise:\n%s", out)
	}
	r := run(t, dir, `{"rationale":"r","reconsiderWhen":[{"text":"x"}],"statement":"s","scope":{"include":["src/**"]},"force":"precedent"}`, nil, "supersede", next)
	if r.code != 0 || !strings.Contains(r.stderr, "weaker than "+next+" (preferred)") {
		t.Fatalf("weakening a raised decision: code %d, %s", r.code, r.stderr)
	}
}
