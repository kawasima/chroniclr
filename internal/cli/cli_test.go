package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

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
	}
	code := Run(e, args)
	return result{code, out.String(), errb.String()}
}

func TestRecordThenResolve(t *testing.T) {
	dir := t.TempDir()
	if r := run(t, dir, "", nil, "init"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	in := `{"statement":"Keep separate types","force":"preferred","scope":{"include":["src/ast/**"]}}`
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
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	in := `{"statement":"x","scope":{"include":["**"]},"recorded":{"at":"2020-01-01T00:00:00Z","by":"human:maintainer"}}`
	if r := run(t, dir, in, map[string]string{"CLAUDECODE": "1"}, "record"); r.code == 0 {
		t.Fatal("record accepted caller-supplied recorded")
	}
}

func TestRecordDefaultsToPrecedent(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	run(t, dir, `{"statement":"x","scope":{"include":["**"]}}`, nil, "record")
	r := run(t, dir, "", nil, "resolve", "--path", "a.go")
	if !strings.Contains(r.stdout, "[precedent]") {
		t.Fatalf("force did not default to precedent: %s", r.stdout)
	}
}

func TestExplainEndsWithReceiptAndFailsWithout(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	r := run(t, dir, `{"statement":"x","scope":{"include":["**"]}}`, nil, "record", "--json")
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
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	r := run(t, dir, `{"text":"How should nodes represent resolution?"}`, nil, "question", "record", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var q struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &q)
	// A failed decision write leaves the question as an open question.
	if r := run(t, dir, `{"question":"`+q.ID+`","statement":"","scope":{"include":["**"]}}`, nil, "record"); r.code == 0 {
		t.Fatal("invalid decision accepted")
	}
	if r := run(t, dir, "", nil, "validate"); r.code != 0 || !strings.Contains(r.stdout, "1 questions, 0 decisions") {
		t.Fatalf("validate: %+v", r)
	}
	if r := run(t, dir, `{"question":"Q-ZZZZZZZZZZZZ","statement":"x","scope":{"include":["**"]}}`, nil, "record"); r.code == 0 {
		t.Fatal("decision referencing a missing question accepted")
	}
	if r := run(t, dir, `{"question":"`+q.ID+`","statement":"x","scope":{"include":["**"]}}`, nil, "record"); r.code != 0 {
		t.Fatal(r.stderr)
	}
}

func TestRecordFillsClaimRecorderFromEnvironment(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	agent := map[string]string{"CLAUDECODE": "1"}
	in := `{"statement":"x","scope":{"include":["**"]},"claims":[{"text":"t","kind":"fact","provenance":{"assertedBy":"human:maintainer","extraction":"summary"}}]}`
	r := run(t, dir, in, agent, "record", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var created struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &created)
	out := run(t, dir, "", nil, "explain", created.ID).stdout
	if !strings.Contains(out, "C1 [fact, unverified]") || !strings.Contains(out, "Asserted by human:maintainer, recorded by agent:claude-code (summary)") {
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
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q := recordJSON(t, dir, `{"text":"How to represent nodes?"}`, "question", "record")
	old := recordJSON(t, dir, `{"question":"`+q+`","statement":"Two types","force":"preferred","scope":{"include":["src/**"]}}`, "record")
	if r := run(t, dir, `{"question":"`+q+`","statement":"Rival","scope":{"include":["src/**"]}}`, nil, "record"); r.code == 0 {
		t.Fatal("second current decision for the same question accepted")
	}
	next := recordJSON(t, dir, `{"statement":"One generic type with a phase parameter","force":"preferred","scope":{"include":["src/**"]}}`, "supersede", old)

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
	if r := run(t, dir, `{"statement":"x","scope":{"include":["**"]}}`, nil, "supersede", old); r.code == 0 {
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
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	q1 := recordJSON(t, dir, `{"text":"How do we send updated data to system B?"}`, "question", "record")
	q2 := recordJSON(t, dir, `{"text":"How does system B learn about changes?"}`, "question", "record")
	d := recordJSON(t, dir, `{"question":"`+q1+`","statement":"Send IDs over SQS and let B read the shared database","scope":{"include":["sync/**"]},
		"claims":[{"text":"Payloads exceed the SQS message size limit","kind":"fact","provenance":{"assertedBy":"human","extraction":"summary"}}]}`, "record")
	recordJSON(t, dir, `{"from":"`+q1+`","to":"`+q2+`","relation":"broader","reason":"Sending updated data was one possible answer, not the goal."}`, "reframe")
	recordJSON(t, dir, `{"target":{"decision":"`+d+`","claim":"C1"},"status":"refuted","text":"Only 2% of payloads exceed the limit.","provenance":{"assertedBy":"agent","source":"metrics:sync-sizes","extraction":"observation"}}`, "annotate")
	out := run(t, dir, "", nil, "explain", d).stdout
	for _, want := range []string{
		q2 + " is broader than this question",
		"Sending updated data was one possible answer",
		"## Added after the decision",
		"on claim C1 marks it refuted",
		"Warning: claim C1 has been refuted",
		"Status: current",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if r := run(t, dir, `{"target":{"decision":"`+d+`","claim":"C1"},"status":"confirmed","text":"x","provenance":{"assertedBy":"agent","recordedBy":"human","extraction":"observation"}}`, nil, "annotate"); r.code == 0 {
		t.Fatal("caller-supplied recordedBy accepted on annotate")
	}
}

func TestRenderHasNoReceipt(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	id := recordJSON(t, dir, `{"statement":"x","scope":{"include":["**"]}}`, "record")
	r := run(t, dir, "", nil, "render")
	if r.code != 0 || !strings.Contains(r.stdout, "# "+id) || strings.Contains(r.stdout, "Chroniclr-Explain-Receipt") {
		t.Fatalf("render output: %+v", r)
	}
}

func TestCommandsRefuseEmptyDecisionReferences(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	recordJSON(t, dir, `{"statement":"only one","scope":{"include":["**"]}}`, "record")
	if r := run(t, dir, "", nil, "withdraw", "", "--reason", "x"); r.code == 0 {
		t.Fatal("withdraw with an empty id succeeded")
	}
	if r := run(t, dir, `{"text":"later","provenance":{"assertedBy":"agent","extraction":"observation"}}`, nil, "annotate"); r.code == 0 {
		t.Fatal("annotate without a target succeeded")
	}
	if r := run(t, dir, "", nil, "explain", ""); r.code == 0 {
		t.Fatal("explain with an empty id succeeded")
	}
}
