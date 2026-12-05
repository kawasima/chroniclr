// Command bench measures how long the chroniclr binary takes to handle a
// PostToolUse(Read) hook and a resolve call, including process start, for
// corpora of different sizes.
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
	"sort"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

func main() {
	bin := flag.String("bin", "chroniclr", "path to the chroniclr binary")
	runs := flag.Int("runs", 200, "measured runs per case")
	keep := flag.Int("generate", 0, "only generate a corpus of this many decisions, print its path and exit")
	flag.Parse()
	if *keep > 0 {
		fmt.Println(generate(*keep))
		return
	}
	fmt.Println("| decisions | case | p50 | p95 | max |")
	fmt.Println("| ---: | --- | ---: | ---: | ---: |")
	for _, n := range []int{0, 100, 500, 1000, 10000} {
		root := generate(n)
		target := filepath.Join(root, "src", "module7", "File.java")
		hook := func(i int) *exec.Cmd {
			in, _ := json.Marshal(map[string]any{
				"session_id": fmt.Sprintf("bench-%d", i), "cwd": root, "hook_event_name": "PostToolUse",
				"tool_name": "Read", "tool_input": map[string]any{"file_path": target},
			})
			cmd := exec.Command(*bin, "hook")
			cmd.Stdin = bytes.NewReader(in)
			return cmd
		}
		resolve := func(int) *exec.Cmd {
			cmd := exec.Command(*bin, "resolve", "--path", target)
			cmd.Dir = root
			return cmd
		}
		report(n, "hook PostToolUse(Read)", measure(*runs, hook))
		report(n, "resolve", measure(*runs, resolve))
		os.RemoveAll(root)
	}
}

func measure(runs int, mk func(int) *exec.Cmd) []time.Duration {
	for i := range 5 { // warm the file system cache
		mk(-i).Run()
	}
	out := make([]time.Duration, 0, runs)
	for i := range runs {
		cmd := mk(i)
		start := time.Now()
		if err := cmd.Run(); err != nil {
			log.Fatal(err)
		}
		out = append(out, time.Since(start))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func report(n int, name string, d []time.Duration) {
	pct := func(p float64) time.Duration { return d[int(float64(len(d)-1)*p)] }
	fmt.Printf("| %d | %s | %.1f ms | %.1f ms | %.1f ms |\n", n, name, ms(pct(0.5)), ms(pct(0.95)), ms(d[len(d)-1]))
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// generate writes n decisions of realistic size spread over 50 modules.
func generate(n int) string {
	root, err := os.MkdirTemp("", "chroniclr-bench-")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, corpus.DirName), 0o755); err != nil {
		log.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 2))
	rec := decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent:claude-code", Session: "bench"}
	prov := decision.Provenance{Source: "code:src/x.java", AssertedBy: "human:maintainer", RecordedBy: "agent:claude-code", Extraction: "summary"}
	text := "A sentence of the length a recorded rationale usually has, long enough to be realistic in size."
	for i := range n {
		id, _ := decision.NewID(decision.KindDecision)
		forces := []decision.Force{decision.ForcePrecedent, decision.ForcePrecedent, decision.ForcePreferred, decision.ForceRequired}
		d := &decision.Decision{
			ID: id, Statement: fmt.Sprintf("Decision %d. %s", i, text), Rationale: text, Force: forces[r.IntN(len(forces))],
			Scope:    decision.Scope{Include: []string{fmt.Sprintf("src/module%d/**", r.IntN(50))}},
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
		if d.Force.MustExplain() {
			// A binding decision answers a question of its own.
			qid, _ := decision.NewID(decision.KindQuestion)
			if _, err := corpus.Create(root, qid, &decision.Question{ID: qid, Text: text, Recorded: rec}); err != nil {
				log.Fatal(err)
			}
			d.Question = qid
		}
		if _, err := corpus.Create(root, id, d); err != nil {
			log.Fatal(err)
		}
	}
	return root
}
