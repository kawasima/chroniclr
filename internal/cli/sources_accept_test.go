package cli

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/intake"
	"github.com/kawasima/chroniclr/internal/source"
)

// adapterState is what the fake adapter holds, in the file named by
// CHRONICLR_TEST_SOURCES.
type adapterState struct {
	Sources  map[string]source.Snapshot `json:"sources"`
	Locators map[string]string          `json:"locators"`
}

// fakeAdapter answers one call of the external adapter contract from the
// state file.
func fakeAdapter(args []string) int {
	data, err := os.ReadFile(os.Getenv("CHRONICLR_TEST_SOURCES"))
	if err != nil || len(args) != 1 {
		return 2
	}
	var st adapterState
	json.Unmarshal(data, &st)
	var req struct {
		Source string   `json:"source"`
		Refs   []string `json:"refs"`
	}
	in, _ := io.ReadAll(os.Stdin)
	json.Unmarshal(in, &req)
	var out any
	switch args[0] {
	case "describe":
		out = source.Description{Protocol: source.Protocol, Account: "me", Patterns: []source.Pattern{
			{Regexp: `(?:^|[^\w/])#([0-9]+)`, Locator: "demo:${origin}#$1", Scope: "demo:${origin}"}}}
	case "list":
		var l source.Listing
		for _, s := range st.Sources {
			l.Observations = append(l.Observations, s.Observation)
		}
		l.Next, l.Complete = "all", true
		out = l
	case "revision":
		var rs []source.Resolution
		for _, ref := range req.Refs {
			id := ref
			if l, ok := st.Locators[id]; ok {
				id = l
			}
			r := source.Resolution{Ref: ref, Missing: true}
			if s, ok := st.Sources[id]; ok {
				o := s.Observation
				r.Observation, r.Missing = &o, false
			}
			rs = append(rs, r)
		}
		out = map[string]any{"results": rs}
	case "read":
		s, ok := st.Sources[req.Source]
		if !ok {
			os.Stderr.WriteString("no source " + req.Source)
			return 1
		}
		out = s
	}
	json.NewEncoder(os.Stdout).Encode(out)
	return 0
}

// TestASourceIsFoundReadExaminedAndFoundChanged runs the CLI against an
// external adapter, the test binary under the adapter's name.
func TestASourceIsFoundReadExaminedAndFoundChanged(t *testing.T) {
	dir, scope := sourcesRepo(t, "accept")
	gitIn := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	gitIn("commit", "-q", "--allow-empty", "-m", "start")
	gitIn("update-ref", "refs/remotes/origin/HEAD", "HEAD")
	gitIn("commit", "-q", "--allow-empty", "-m", "Settle the format, see #1")

	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := "chroniclr-source-demo"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, name), data, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stateFile := filepath.Join(t.TempDir(), "sources.json")
	t.Setenv("CHRONICLR_TEST_SOURCES", stateFile)
	put := func(text string, changed time.Time) {
		st := adapterState{Sources: map[string]source.Snapshot{
			"demo:S1": {Observation: source.Observation{Source: "demo:S1", Scope: scope, Locator: "#1", UpdatedAt: changed, CreatedAt: changed},
				Items: []source.Item{{ID: "body", Author: "alice", Text: text, ChangedAt: changed}}},
			"demo:S2": {Observation: source.Observation{Source: "demo:S2", Scope: scope, Locator: "#2", UpdatedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), CreatedAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)},
				Items: []source.Item{{ID: "body", Text: "still going"}}},
		}, Locators: map[string]string{"demo:example.com/me/accept#1": "demo:S1"}}
		b, _ := json.Marshal(st)
		os.WriteFile(stateFile, b, 0o644)
	}
	put("We chose JSON.", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))

	pending := func() map[string]intake.Entry {
		t.Helper()
		r := run(t, dir, "", nil, "sources", "pending", "--json")
		if r.code != 0 {
			t.Fatal(r.stderr)
		}
		var rep intake.Report
		json.Unmarshal([]byte(r.stdout), &rep)
		for _, p := range rep.Problems {
			t.Errorf("problem: %s", p)
		}
		out := map[string]intake.Entry{}
		for _, e := range rep.Entries {
			out[e.Source] = e
		}
		return out
	}
	es := pending()
	if e := es["demo:S1"]; e.Status != intake.Due || !e.Current {
		t.Fatalf("S1: %+v", e)
	}
	if e := es["demo:S2"]; e.Status != intake.Deferred {
		t.Fatalf("S2: %+v", e)
	}

	r := run(t, dir, "", nil, "sources", "read", "demo:S1")
	if r.code != 0 || !strings.Contains(r.stdout, "We chose JSON.") || !strings.Contains(r.stdout, "Heads: none") {
		t.Fatalf("%+v", r)
	}
	rev := source.Revise([]source.Item{{ID: "body", Author: "alice", Text: "We chose JSON."}})
	r = run(t, dir, `{"source":"demo:S1","revision":"`+rev+`","reason":"the format was settled before this corpus existed"}`, nil, "examine", "--json")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	var x struct{ ID string }
	json.Unmarshal([]byte(r.stdout), &x)
	// That the examination counts shows below: the source is found changed
	// from the revision it names, not unexamined.

	put("We chose YAML after all.", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	if e := pending()["demo:S1"]; e.Status != intake.Due || e.Need != source.Changed {
		t.Fatalf("changed: %+v", e)
	}
	r = run(t, dir, "", nil, "sources", "read", "demo:S1")
	if !strings.Contains(r.stdout, "Heads: "+x.ID) || !strings.Contains(r.stdout, "Since "+x.ID+": changed body.") {
		t.Fatalf("%s", r.stdout)
	}
}
