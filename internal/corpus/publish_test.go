package corpus

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

func answer(c *Corpus, id string) (Record, error) {
	d := sampleDecision(id, "src/**")
	d.Question = "Q-0000000000Q1"
	return d, nil
}

// Review P2-6: concurrent writers cannot both answer the same question.
func TestConcurrentPublishGivesOneAnswerPerQuestion(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, question("Q-0000000000Q1"))
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, results[i] = Publish(root, decision.KindDecision, answer)
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range results {
		var rej *RejectedError
		switch {
		case err == nil:
			ok++
		case errors.As(err, &rej) && hasDiagnostic(rej.Problems, "competing-answers", "Q-0000000000Q1"):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	c := mustLoad(t, root)
	if ok != 1 || len(c.CurrentFor("Q-0000000000Q1")) != 1 || len(c.Diagnostics) != 0 {
		t.Fatalf("%d published, corpus %v %v", ok, c.CurrentFor("Q-0000000000Q1"), c.Diagnostics)
	}
}

func TestPublishRefusesNewInconsistencyButNotOldOnes(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	// An existing problem, e.g. from a merge, must not block unrelated work.
	mustCreate(t, root, successor("D-0000000000A1", "D-0000000000Z9"))
	if _, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
		return sampleDecision(id, "other/**"), nil
	}); err != nil {
		t.Fatalf("unrelated record refused: %v", err)
	}
	_, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
		d := sampleDecision(id, "src/**")
		d.Relations = []decision.Relation{{Type: "based_on", Target: "D-0000000000Z8"}}
		return d, nil
	})
	var rej *RejectedError
	if !errors.As(err, &rej) || !hasDiagnostic(rej.Problems, "missing-reference", "D-0000000000Z8") {
		t.Fatalf("dangling reference accepted: %v", err)
	}
	if n := len(mustLoad(t, root).Decisions); n != 2 {
		t.Fatalf("%d decisions on disk, want 2", n)
	}
}

func answerTo(id, q string) *decision.Decision {
	d := sampleDecision(id, "src/**")
	d.Question = q
	return d
}

// Review P2-1 (second round): a record that shrinks an inconsistency left by
// a merge is a repair and is accepted; one that enlarges it is not.
func TestPublishAcceptsRepairsThatShrinkAnInconsistency(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, question("Q-0000000000Q1"))
	for _, id := range []string{"D-0000000000D1", "D-0000000000D2", "D-0000000000D3"} {
		mustCreate(t, root, answerTo(id, "Q-0000000000Q1")) // three branches merged
	}
	if _, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
		return answerTo(id, "Q-0000000000Q1"), nil
	}); err == nil {
		t.Fatal("a fourth competing answer was accepted")
	}
	if _, _, err := Publish(root, decision.KindWithdrawal, func(c *Corpus, id string) (Record, error) {
		return &decision.Withdrawal{ID: id, Decision: "D-0000000000D3", Reason: "r", Recorded: rec}, nil
	}); err != nil {
		t.Fatalf("withdrawing one of three competing answers was refused: %v", err)
	}
	// Merging two of the remaining answers leaves the new one and D2 competing:
	// a different pair, but no more answers than before.
	if _, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
		d := answerTo(id, "Q-0000000000Q1")
		d.Supersedes = []string{"D-0000000000D1"}
		return d, nil
	}); err != nil {
		t.Fatalf("superseding one competing answer was refused: %v", err)
	}
	if _, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
		d := answerTo(id, "Q-0000000000Q1")
		d.Supersedes = slices.Collect(maps.Keys(c.Decisions))
		return d, nil
	}); err != nil {
		t.Fatalf("the final merge was refused: %v", err)
	}
	if c := mustLoad(t, root); len(c.Errors()) != 0 {
		t.Fatalf("not repaired: %v", c.Errors())
	}
}

func TestPublishAcceptsPartialMergeOfAFork(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000D0", "src/**"))
	for _, id := range []string{"D-0000000000F1", "D-0000000000F2", "D-0000000000F3"} {
		mustCreate(t, root, successor(id, "D-0000000000D0"))
	}
	supersede := func(olds ...string) error {
		_, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
			return successor(id, olds...), nil
		})
		return err
	}
	if err := supersede("D-0000000000D0"); err == nil {
		t.Fatal("a fourth branch was accepted")
	}
	if err := supersede("D-0000000000F1", "D-0000000000F2"); err != nil {
		t.Fatalf("merging two of three branches was refused: %v", err)
	}
}

func TestCurrentSuccessorsOfALongHistory(t *testing.T) {
	t.Parallel()
	c := &Corpus{Decisions: map[string]*decision.Decision{}, Questions: map[string]*decision.Question{},
		Withdrawals: map[string]*decision.Withdrawal{}, Annotations: map[string]*decision.Annotation{}, Reframings: map[string]*decision.Reframing{}}
	prev := ""
	var last string
	for i := range 5000 {
		id := fmt.Sprintf("D-%012d", i)
		d := sampleDecision(id, "src/**")
		if prev != "" {
			d.Supersedes = []string{prev}
		}
		c.Decisions[id] = d
		prev, last = id, id
	}
	c.project()
	if got := c.CurrentSuccessors("D-000000000000"); len(got) != 1 || got[0] != last {
		t.Fatalf("successors %v", got)
	}
	if len(c.Errors()) != 0 {
		t.Fatalf("errors %v", c.Errors())
	}
}

// A record is checked against the whole corpus. While an existing answer
// cannot be read (here: an unfinished merge), a second answer would pass
// the check and leave two answers once the file is fixed.
func TestPublishRefusesWhileTheCorpusCannotBeReadWhole(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, question("Q-0000000000Q1"))
	first := sampleDecision("D-0000000000D1", "src/**")
	first.Question = "Q-0000000000Q1"
	first.Force = decision.ForceRequired
	mustCreate(t, root, first)
	path := filepath.Join(root, DirName, "decisions", "D-0000000000D1.yaml")
	data, _ := os.ReadFile(path)
	os.WriteFile(path, append([]byte("<<<<<<< HEAD\n"), data...), 0o644)
	_, _, err := Publish(root, decision.KindDecision, func(c *Corpus, id string) (Record, error) {
		d := sampleDecision(id, "src/**")
		d.Question, d.Force = "Q-0000000000Q1", decision.ForceRequired
		return d, nil
	})
	var inc *IncompleteError
	if !errors.As(err, &inc) || !strings.Contains(err.Error(), "D-0000000000D1.yaml") {
		t.Fatalf("got %v", err)
	}
}

func TestLookupCountsDecisionsThatCouldNotBeRead(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	os.WriteFile(filepath.Join(root, DirName, "decisions", "D-0000000000A2.yaml"), []byte("id: [\n"), 0o644)
	c, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Lookup("D-0000000000A"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("prefix of a readable and an unreadable decision: %v", err)
	}
	if _, err := c.Lookup("D-0000000000A2"); err == nil || !strings.Contains(err.Error(), "exists but") {
		t.Fatalf("unreadable decision: %v", err)
	}
	if d, err := c.Lookup("D-0000000000A1"); err != nil || d.ID != "D-0000000000A1" {
		t.Fatalf("full ID: %v", err)
	}
}

// A message is one readable line however many records a problem binds;
// Subjects, and so the violation's size, keep them all.
func TestDiagnosticMessagesNameABoundedNumberOfRecords(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, question("Q-0000000000Q1"))
	for i := range 40 { // as left by merging many branches
		mustCreate(t, root, answerTo(fmt.Sprintf("D-00000000%04d", i), "Q-0000000000Q1"))
	}
	c := mustLoad(t, root)
	for _, d := range c.Errors() {
		if d.Code != "competing-answers" {
			continue
		}
		if len(d.Subjects) != 40 || len(d.Message) > 400 || !strings.Contains(d.Message, "and 30 more") {
			t.Fatalf("%d subjects, message (%d bytes): %s", len(d.Subjects), len(d.Message), d.Message)
		}
		return
	}
	t.Fatal("no competing-answers diagnostic")
}
