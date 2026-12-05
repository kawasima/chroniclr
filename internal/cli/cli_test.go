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
