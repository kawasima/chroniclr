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
