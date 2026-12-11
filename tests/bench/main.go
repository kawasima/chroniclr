// Command bench measures how long the chroniclr binary takes to handle hook
// events and a resolve call, including process start, and its peak memory,
// for corpora of different sizes and shapes.
//
//	go build -o /tmp/chroniclr ./cmd/chroniclr
//	go run ./tests/bench -bin /tmp/chroniclr
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// A shape is a kind of corpus: its performance depends on more than the
// number of decisions.
type shape struct {
	name string
	gen  func(root string, n int)
	ns   []int
}

var shapes = []shape{
	// Independent decisions spread over 50 modules: loading and scope matching.
	{"independent", independent, []int{0, 100, 500, 1000, 10000}},
	// One decision replaced again and again: the depth of history.
	{"supersession chain", chain, []int{1000, 10000}},
	// Branches that fork and merge: fork and competing-answer checks.
	{"fork and merge", forks, []int{1000}},
	// Twenty annotations per decision: verdicts and explanations.
	{"annotated", annotated, []int{500}},
	// Binding decisions that all cover every file: what hooks must list.
	{"broad scope", broad, []int{200}},
}

func main() {
	bin := flag.String("bin", "chroniclr", "path to the chroniclr binary")
	runs := flag.Int("runs", 100, "measured runs per case")
	keep := flag.Int("generate", 0, "only generate an independent corpus of this many decisions, print its path and exit")
	flag.Parse()
	if *keep > 0 {
		root := newRoot()
		independent(root, *keep)
		fmt.Println(root)
		return
	}
	fmt.Println("| shape | decisions | case | p50 | p95 | max | peak RSS | output |")
	fmt.Println("| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |")
	for _, s := range shapes {
		for _, n := range s.ns {
			root := newRoot()
			s.gen(root, n)
			target := filepath.Join(root, "src", "module7", "File.java")
			hook := func(event, tool string) func(int) *exec.Cmd {
				return func(i int) *exec.Cmd {
					in, _ := json.Marshal(map[string]any{
						"session_id": fmt.Sprintf("bench-%d", i), "cwd": root, "hook_event_name": event,
						"tool_name": tool, "tool_input": map[string]any{"file_path": target},
					})
					cmd := exec.Command(*bin, "hook")
					cmd.Stdin = bytes.NewReader(in)
					return cmd
				}
			}
			resolve := func(int) *exec.Cmd {
				cmd := exec.Command(*bin, "resolve", "--path", target)
				cmd.Dir = root
				return cmd
			}
			report(s.name, n, "hook PostToolUse(Read)", measure(*runs, hook("PostToolUse", "Read"), false))
			report(s.name, n, "hook PreToolUse(Edit)", measure(*runs, hook("PreToolUse", "Edit"), false))
			// The first hook for a corpus, with no record cache; a build
			// that cannot be identified never has one.
			report(s.name, n, "hook PreToolUse(Edit), no record cache", measure(*runs, hook("PreToolUse", "Edit"), true))
			report(s.name, n, "resolve", measure(*runs, resolve, false))
			os.RemoveAll(root)
		}
	}
}

type result struct {
	times  []time.Duration
	maxRSS int64 // bytes
	output int   // bytes of stdout of the last run
}

// measure runs mk runs times, each with a user cache directory of the
// case's own, which an empty one replaces before each run when cold, and
// a session state of its own.
func measure(runs int, mk func(int) *exec.Cmd, cold bool) result {
	stateDir, _ := os.MkdirTemp("", "chroniclr-bench-state-")
	defer os.RemoveAll(stateDir)
	cacheDir, _ := os.MkdirTemp("", "chroniclr-bench-cache-")
	defer os.RemoveAll(cacheDir)
	env := append(os.Environ(), "CHRONICLR_STATE_DIR="+stateDir, userCacheDir(cacheDir))
	prepare := func(cmd *exec.Cmd) {
		if cold {
			os.RemoveAll(cacheDir)
			os.Mkdir(cacheDir, 0o755)
		}
		cmd.Env = env
	}
	for i := range 5 { // warm the file system cache
		cmd := mk(-i - 1)
		prepare(cmd)
		cmd.Run()
	}
	var r result
	for i := range runs {
		cmd := mk(i)
		prepare(cmd)
		var out bytes.Buffer
		cmd.Stdout = &out
		start := time.Now()
		if err := cmd.Run(); err != nil {
			log.Fatal(err)
		}
		r.times = append(r.times, time.Since(start))
		r.output = out.Len()
		r.maxRSS = max(r.maxRSS, peakRSS(cmd.ProcessState))
	}
	sort.Slice(r.times, func(i, j int) bool { return r.times[i] < r.times[j] })
	return r
}

// userCacheDir is the variable by which os.UserCacheDir finds dir, or
// under it, on this system.
func userCacheDir(dir string) string {
	switch runtime.GOOS {
	case "windows":
		return "LocalAppData=" + dir
	case "darwin", "ios":
		return "HOME=" + dir
	case "plan9":
		return "home=" + dir
	}
	return "XDG_CACHE_HOME=" + dir
}

func report(shape string, n int, name string, r result) {
	d := r.times
	pct := func(p float64) time.Duration { return d[int(float64(len(d)-1)*p)] }
	fmt.Printf("| %s | %d | %s | %.1f ms | %.1f ms | %.1f ms | %.0f MB | %d B |\n",
		shape, n, name, ms(pct(0.5)), ms(pct(0.95)), ms(d[len(d)-1]), float64(r.maxRSS)/(1<<20), r.output)
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func newRoot() string {
	root, err := os.MkdirTemp("", "chroniclr-bench-")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, corpus.DirName), 0o755); err != nil {
		log.Fatal(err)
	}
	return root
}

// put writes a record the way the CLI would, without the fsync, which only
// slows generation down.
func put(root, id string, rec any) {
	k, _ := decision.ParseID(id)
	data, err := corpus.EncodeYAML(rec)
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join(root, corpus.DirName, corpus.KindDir(k))
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, id+".yaml"), data, 0o644); err != nil {
		log.Fatal(err)
	}
}

var (
	rng  = rand.New(rand.NewPCG(1, 2))
	rec  = decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent:claude-code", Session: "bench"}
	prov = decision.Provenance{Source: "code:src/x.java", AssertedBy: "human:maintainer", RecordedBy: "agent:claude-code", Extraction: "summary"}
	text = "A sentence of the length a recorded rationale usually has, long enough to be realistic in size."
)

func newID(k decision.Kind) string {
	id, err := decision.NewID(k)
	if err != nil {
		log.Fatal(err)
	}
	return id
}

// realistic returns a decision of realistic size. A binding decision gets a
// question of its own, written to root.
func realistic(root string, i int, force decision.Force, include string) *decision.Decision {
	d := &decision.Decision{
		ID: newID(decision.KindDecision), Statement: fmt.Sprintf("Decision %d. %s", i, text), Rationale: text, RecordedForce: force,
		Scope:    decision.Scope{Include: []string{include}},
		Context:  text + "\n" + text,
		Criteria: []decision.Criterion{{ID: "K1", Text: text, Priority: "must"}, {ID: "K2", Text: text, Priority: "low"}},
		Options:  []decision.Option{{ID: "O1", Text: text, Chosen: true}, {ID: "O2", Text: text, RejectedBecause: text}},
		Arguments: []decision.Argument{{Option: "O1", Criterion: "K1", Stance: "pro", Text: text, Claims: []string{"C1"}},
			{Option: "O2", Criterion: "K2", Stance: "con", Text: text, Claims: []string{"C2"}}},
		Claims: []decision.Claim{
			{ID: "C1", Text: text, Kind: "fact", Status: "confirmed", Provenance: prov},
			{ID: "C2", Text: text, Kind: "assumption", Status: "unverified", Assumed: true, Provenance: prov, VerifyBy: text},
			{ID: "C3", Text: text, Kind: "requirement", Status: "confirmed", Provenance: prov},
		},
		ReconsiderWhen: []decision.Reconsideration{{Text: text, Claims: []string{"C2"}}},
		Recorded:       rec,
	}
	if force.MustExplain() {
		q := newID(decision.KindQuestion)
		put(root, q, &decision.Question{ID: q, Text: text, Recorded: rec})
		d.Question = q
	}
	return d
}

var forces = []decision.Force{decision.ForcePrecedent, decision.ForcePrecedent, decision.ForcePreferred, decision.ForceRequired}

func module() string { return fmt.Sprintf("src/module%d/**", rng.IntN(50)) }

func independent(root string, n int) {
	for i := range n {
		d := realistic(root, i, forces[rng.IntN(len(forces))], module())
		put(root, d.ID, d)
	}
}

func chain(root string, n int) {
	prev := ""
	for i := range n {
		d := realistic(root, i, decision.ForcePrecedent, "src/module7/**")
		if prev != "" {
			d.Supersedes = []string{prev}
		}
		put(root, d.ID, d)
		prev = d.ID
	}
}

// forks builds lineages of eight decisions in which every other step forks
// into two branches that the next step merges.
func forks(root string, n int) {
	var heads []string
	for i := 0; i < n; {
		d := realistic(root, i, decision.ForcePrecedent, module())
		d.Supersedes = heads
		put(root, d.ID, d)
		i++
		heads = []string{d.ID}
		if i%8 == 0 {
			heads = nil
			continue
		}
		if i%2 == 1 && i < n {
			b := realistic(root, i, decision.ForcePrecedent, module())
			b.Supersedes = []string{d.ID}
			put(root, b.ID, b)
			c := realistic(root, i+1, decision.ForcePrecedent, module())
			c.Supersedes = []string{d.ID}
			put(root, c.ID, c)
			heads = []string{b.ID, c.ID}
			i += 2
		}
	}
}

func annotated(root string, n int) {
	for i := range n {
		d := realistic(root, i, forces[rng.IntN(len(forces))], module())
		put(root, d.ID, d)
		for j := range 20 {
			a := &decision.Annotation{ID: newID(decision.KindAnnotation), Target: decision.Target{Decision: d.ID, Claim: "C1"},
				Status: []string{"confirmed", "refuted"}[j%2], Text: text, Provenance: prov, Recorded: rec}
			put(root, a.ID, a)
		}
	}
}

func broad(root string, n int) {
	for i := range n {
		d := realistic(root, i, decision.ForceRequired, "**")
		put(root, d.ID, d)
	}
}
