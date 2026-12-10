package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/sourcecache"
	"github.com/kawasima/chroniclr/internal/testenv"
)

// sourcesRepo makes a repository whose origin is example.com/me/<name>,
// with a corpus that uses the demo kind of source.
func sourcesRepo(t *testing.T, name string) (dir, scope string) {
	t.Helper()
	dir = t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://example.com/me/" + name + ".git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if r := run(t, dir, "", nil, "init"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if err := os.WriteFile(filepath.Join(dir, corpus.DirName, corpus.ConfigFile), []byte("schemaVersion: 1\nsources:\n  demo: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, "demo:example.com/me/" + name
}

// keep puts a snapshot in the cache, as a read would.
func keep(t *testing.T, id, scope, revision string) {
	t.Helper()
	s, err := sourcecache.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	snap := source.Snapshot{Observation: source.Observation{Source: id, Scope: scope, Locator: "#1"}, Revision: revision,
		Items: []source.Item{{ID: "body", Text: "We chose A."}}, References: []string{"demo:x#2"}}
	if err := s.PutSnapshot(snap); err != nil {
		t.Fatal(err)
	}
}

func examine(t *testing.T, dir, in string) result {
	t.Helper()
	return run(t, dir, in, nil, "examine", "--json")
}

func TestExamineTakesOnlyWhatWasReadAndTheHeads(t *testing.T) {
	t.Parallel()
	dir, scope := sourcesRepo(t, "examine")
	src := "demo:" + testenv.SessionID(t, "source")
	keep(t, src, scope, "r1")
	keep(t, src, scope, "r2")

	if r := examine(t, dir, `{"source":"`+src+`","revision":"r9","reason":"nothing"}`); r.code == 0 || !strings.Contains(r.stderr, "no snapshot") {
		t.Fatalf("an unread revision: %+v", r)
	}
	if r := examine(t, dir, `{"source":"`+src+`","revision":"r1","records":["D-0000000000ZZ"]}`); r.code == 0 || !strings.Contains(r.stderr, "does not hold") {
		t.Fatalf("a missing record: %+v", r)
	}
	r := examine(t, dir, `{"source":"`+src+`","revision":"r1","reason":"no decision in it"}`)
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var first struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &first)
	x := corpus.Load(dir).Examinations[first.ID]
	if x == nil || x.Locator != "#1" || len(x.References) != 1 {
		t.Fatalf("%+v", x)
	}
	if r := examine(t, dir, `{"source":"`+src+`","revision":"r2","reason":"still none"}`); r.code == 0 || !strings.Contains(r.stderr, "previous must name the heads") {
		t.Fatalf("heads left out: %+v", r)
	}
	if r := examine(t, dir, `{"source":"`+src+`","revision":"r2","previous":["`+first.ID+`"],"reason":"still none"}`); r.code != 0 {
		t.Fatal(r.stderr)
	}
}

func TestExamineRefusesASnapshotTheCorpusMayNotImport(t *testing.T) {
	t.Parallel()
	dir, _ := sourcesRepo(t, "refuse")
	src := "demo:" + testenv.SessionID(t, "source")
	keep(t, src, "demo:example.com/corp/secret", "r1")
	if r := examine(t, dir, `{"source":"`+src+`","revision":"r1","reason":"x"}`); r.code == 0 || !strings.Contains(r.stderr, "not authorized") {
		t.Fatalf("%+v", r)
	}
}

func TestPendingSaysWhenItCannotObserve(t *testing.T) {
	t.Parallel()
	dir, _ := sourcesRepo(t, "pending")
	r := run(t, dir, "", nil, "sources", "pending")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	for _, want := range []string{"This answer is incomplete", "demo cannot be observed: no adapter", "current work could not be read"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("no %q in\n%s", want, r.stdout)
		}
	}
}

func TestACorpusWithoutSourcesSaysSo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	if r := run(t, dir, "", nil, "sources", "pending"); r.code != 0 || !strings.Contains(r.stdout, "uses no outside source") {
		t.Fatalf("%+v", r)
	}
}
