package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// runSupersede records a new decision (JSON on stdin) that replaces the
// decisions named as arguments. Several arguments merge parallel successors.
func runSupersede(env Env, args []string) error {
	fl := newFlags("supersede", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() == 0 {
		return errors.New("usage: chroniclr supersede <decision-id>... < decision.json")
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	var olds []*decision.Decision
	for _, ref := range fl.Args() {
		d, err := c.Lookup(ref)
		if err != nil {
			return err
		}
		if st := c.Status(d.ID); st.Lifecycle != corpus.Current {
			return fmt.Errorf("%s is %s, not current; supersede the decision that is in effect", d.ID, st.Lifecycle)
		}
		olds = append(olds, d)
	}
	var in decision.Decision
	if err := readInput(env, &in); err != nil {
		return err
	}
	if len(in.Supersedes) > 0 {
		return errors.New("give the superseded decisions as arguments, not in the input")
	}
	for _, d := range olds {
		in.Supersedes = append(in.Supersedes, d.ID)
	}
	if in.Question == "" {
		in.Question = commonQuestion(olds)
	}
	return recordDecision(env, c, &in, *asJSON)
}

func commonQuestion(ds []*decision.Decision) string {
	q := ds[0].Question
	for _, d := range ds[1:] {
		if d.Question != q {
			return ""
		}
	}
	return q
}

func runWithdraw(env Env, args []string) error {
	fl := newFlags("withdraw", env.Stderr)
	reason := fl.String("reason", "", "why the decision no longer applies (required)")
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() != 1 || strings.TrimSpace(*reason) == "" {
		return errors.New(`usage: chroniclr withdraw <decision-id> --reason "..."`)
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	d, err := c.Lookup(fl.Arg(0))
	if err != nil {
		return err
	}
	if st := c.Status(d.ID); st.Lifecycle != corpus.Current {
		return fmt.Errorf("%s is already %s", d.ID, st.Lifecycle)
	}
	w := decision.Withdrawal{Decision: d.ID, Reason: *reason, Recorded: recorded(env, c.Root)}
	return create(env, c.Root, decision.KindWithdrawal, &w, &w.ID, *asJSON)
}

func runAnnotate(env Env, args []string) error {
	fl := newFlags("annotate", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	var a decision.Annotation
	if err := readInput(env, &a); err != nil {
		return err
	}
	if a.ID != "" || a.Recorded != (decision.Recorded{}) || a.Provenance.RecordedBy != "" {
		return errors.New("id, recorded and provenance.recordedBy are assigned by chroniclr; leave them out")
	}
	d, err := c.Lookup(a.Target.Decision)
	if err != nil {
		return err
	}
	a.Target.Decision = d.ID
	if a.Target.Claim != "" && d.Claim(a.Target.Claim) == nil {
		return fmt.Errorf("%s has no claim %s", d.ID, a.Target.Claim)
	}
	a.Recorded = recorded(env, c.Root)
	a.Provenance.RecordedBy = a.Recorded.By
	return create(env, c.Root, decision.KindAnnotation, &a, &a.ID, *asJSON)
}

func runReframe(env Env, args []string) error {
	fl := newFlags("reframe", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	var r decision.Reframing
	if err := readInput(env, &r); err != nil {
		return err
	}
	if r.ID != "" || r.Recorded != (decision.Recorded{}) {
		return errors.New("id and recorded are assigned by chroniclr; leave them out")
	}
	for _, q := range []string{r.From, r.To} {
		if c.Questions[q] == nil {
			return fmt.Errorf("question %s does not exist", q)
		}
	}
	r.Recorded = recorded(env, c.Root)
	return create(env, c.Root, decision.KindReframing, &r, &r.ID, *asJSON)
}

// create validates rec with a placeholder ID, then publishes it under a fresh ID.
func create(env Env, root string, k decision.Kind, rec interface{ Validate() error }, id *string, asJSON bool) error {
	*id = placeholderID(k)
	if err := rec.Validate(); err != nil {
		return err
	}
	newID, path, err := corpus.CreateNew(root, k, func(nid string) any {
		*id = nid
		return rec
	})
	if err != nil {
		return err
	}
	return reportCreated(env, asJSON, newID, path)
}

// reorder moves flags before positional arguments so "withdraw D-1 --reason x" works.
func reorder(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && a != "--json" && a != "-json" && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}
