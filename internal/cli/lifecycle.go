package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

func runRecord(env Env, args []string) error {
	fl := newFlags("record", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	root, err := corpusRoot(env)
	if err != nil {
		return err
	}
	m, err := readObject(env)
	if err != nil {
		return err
	}
	if _, ok := m["supersedes"]; ok {
		return fmt.Errorf("use `%s`, with every ID it replaces, to replace decisions", invocationAt(env, root).Cmd("supersede")+" <ID>")
	}
	if _, ok := m["force"]; !ok {
		m["force"] = string(decision.ForcePrecedent)
	}
	if err := completeDecision(m, recorded(env, root)); err != nil {
		return err
	}
	return publish(env, root, decision.KindDecision, *asJSON, func(c *corpus.Corpus, id string) (corpus.Record, error) {
		var d decision.Decision
		return &d, decodeInput(decision.KindDecision, m, id, &d)
	})
}

// runSupersede records a new decision (JSON on stdin) that replaces the
// decisions named as arguments. Several arguments merge parallel successors.
// Without a force in the input the successor takes the strongest force of
// the decisions it replaces: they already bound its scope, so the default
// of record, precedent, would weaken it silently. Without a question it
// answers the question they share. An input that gives a weaker force or
// another question is recorded, and the command says what changed, since
// an agent may have copied the value from an example rather than chosen it.
func runSupersede(env Env, args []string) error {
	fl := newFlags("supersede", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() == 0 {
		return errors.New("usage: chroniclr supersede <decision-id>... < decision.json")
	}
	root, err := corpusRoot(env)
	if err != nil {
		return err
	}
	m, err := readObject(env)
	if err != nil {
		return err
	}
	if _, ok := m["supersedes"]; ok {
		return errors.New("give the superseded decisions as arguments, not in the input")
	}
	// Whether the input gave these, before the build below fills them in;
	// Publish may call the build more than once.
	_, forceGiven := m["force"]
	_, questionGiven := m["question"]
	if err := completeDecision(m, recorded(env, root)); err != nil {
		return err
	}
	var notes []string // what the successor changes about the decisions it replaces
	err = publish(env, root, decision.KindDecision, *asJSON, func(c *corpus.Corpus, id string) (corpus.Record, error) {
		var olds []any
		question, same := "", true
		strongest := decision.ForcePrecedent
		var preds []*decision.Decision
		for i, ref := range fl.Args() {
			d, err := c.Lookup(ref)
			if err != nil {
				return nil, err
			}
			if err := inEffect(c, d, "supersede"); err != nil {
				return nil, err
			}
			olds = append(olds, d.ID)
			preds = append(preds, d)
			if f := c.Force(d.ID); f.Stronger(strongest) {
				strongest = f // as it applies, raises included
			}
			if i == 0 {
				question = d.Question
			} else if d.Question != question {
				same = false
			}
		}
		m["supersedes"] = olds
		if !questionGiven && same && question != "" {
			m["question"] = question // the successor answers the same question
		}
		if !forceGiven {
			m["force"] = string(strongest)
		}
		var d decision.Decision
		if err := decodeInput(decision.KindDecision, m, id, &d); err != nil {
			return nil, err
		}
		notes = supersedeNotes(c, preds, &d)
		return &d, nil
	})
	if err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintf(env.Stderr, "Note: %s\n", n)
	}
	return nil
}

// inEffect refuses a record that changes what applies, a supersession, a
// withdrawal or a raise, for a decision that no longer applies.
func inEffect(c *corpus.Corpus, d *decision.Decision, verb string) error {
	if st := c.Status(d.ID); st.Lifecycle != corpus.Current {
		return fmt.Errorf("%s is %s, not current; %s the decision that is in effect", d.ID, st.Lifecycle, verb)
	}
	return nil
}

// supersedeNotes says what a successor gives up of the decisions it
// replaces: a force they had, raises included, or a question they answered.
func supersedeNotes(c *corpus.Corpus, preds []*decision.Decision, d *decision.Decision) []string {
	var notes, weaker, left []string
	for _, p := range preds {
		if f := c.Force(p.ID); f.Stronger(d.RecordedForce) {
			weaker = append(weaker, fmt.Sprintf("%s (%s)", p.ID, f))
		}
		if p.Question != "" && p.Question != d.Question && !slices.Contains(left, p.Question) {
			left = append(left, p.Question)
		}
	}
	if len(weaker) > 0 {
		notes = append(notes, fmt.Sprintf("the successor is %s, weaker than %s.", d.RecordedForce, strings.Join(weaker, ", ")))
	}
	if len(left) > 0 {
		answers := d.Question
		if answers == "" {
			answers = "no question"
		}
		notes = append(notes, fmt.Sprintf("the successor answers %s, not %s.", answers, strings.Join(left, ", ")))
	}
	return notes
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
	root, err := corpusRoot(env)
	if err != nil {
		return err
	}
	rec := recorded(env, root)
	return publish(env, root, decision.KindWithdrawal, *asJSON, func(c *corpus.Corpus, id string) (corpus.Record, error) {
		d, err := c.Lookup(fl.Arg(0))
		if err != nil {
			return nil, err
		}
		if err := inEffect(c, d, "withdraw"); err != nil {
			return nil, err
		}
		m := map[string]any{"decision": d.ID, "reason": *reason}
		if err := setRecorded(m, rec); err != nil {
			return nil, err
		}
		var w decision.Withdrawal
		return &w, decodeInput(decision.KindWithdrawal, m, id, &w)
	})
}

func runAnnotate(env Env, args []string) error {
	fl := newFlags("annotate", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	root, err := corpusRoot(env)
	if err != nil {
		return err
	}
	m, err := readObject(env)
	if err != nil {
		return err
	}
	if err := forbid(m, "id", "recorded"); err != nil {
		return err
	}
	rec := recorded(env, root)
	if p, ok := m["provenance"].(map[string]any); ok {
		if _, has := p["recordedBy"]; has {
			return errors.New("provenance.recordedBy is assigned by chroniclr; leave it out")
		}
		p["recordedBy"] = rec.By
	}
	if err := setRecorded(m, rec); err != nil {
		return err
	}
	return publish(env, root, decision.KindAnnotation, *asJSON, func(c *corpus.Corpus, id string) (corpus.Record, error) {
		if t, ok := m["target"].(map[string]any); ok {
			if ref, ok := t["decision"].(string); ok {
				d, err := c.Lookup(ref)
				if err != nil {
					return nil, err
				}
				t["decision"] = d.ID // records keep full IDs
				if _, raises := m["force"]; raises {
					if err := inEffect(c, d, "raise"); err != nil {
						return nil, err
					}
				}
			}
		}
		var a decision.Annotation
		return &a, decodeInput(decision.KindAnnotation, m, id, &a)
	})
}

func runReframe(env Env, args []string) error {
	return recordSimple(env, args, "reframe", decision.KindReframing, func() corpus.Record { return &decision.Reframing{} })
}

func runQuestion(env Env, args []string) error {
	if len(args) == 0 || args[0] != "record" {
		return errors.New("usage: chroniclr question record < question.json")
	}
	return recordSimple(env, args[1:], "question record", decision.KindQuestion, func() corpus.Record { return &decision.Question{} })
}

// recordSimple records a question or reframing read from stdin as is.
func recordSimple(env Env, args []string, name string, k decision.Kind, newRec func() corpus.Record) error {
	fl := newFlags(name, env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	root, err := corpusRoot(env)
	if err != nil {
		return err
	}
	m, err := readObject(env)
	if err != nil {
		return err
	}
	if err := forbid(m, "id", "recorded"); err != nil {
		return err
	}
	if err := setRecorded(m, recorded(env, root)); err != nil {
		return err
	}
	return publish(env, root, k, *asJSON, func(c *corpus.Corpus, id string) (corpus.Record, error) {
		r := newRec()
		return r, decodeInput(k, m, id, r)
	})
}

func publish(env Env, root string, k decision.Kind, asJSON bool, build func(*corpus.Corpus, string) (corpus.Record, error)) error {
	id, path, err := corpus.Publish(root, k, build)
	var incomplete *corpus.IncompleteError
	if errors.As(err, &incomplete) {
		return fmt.Errorf("%w\n`%s` lists every problem.", err, invocationAt(env, root).Cmd("validate", "--page", "1"))
	}
	if err != nil {
		return err
	}
	return reportCreated(env, asJSON, id, path)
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
