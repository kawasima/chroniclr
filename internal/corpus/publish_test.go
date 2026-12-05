package corpus

import (
	"errors"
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
