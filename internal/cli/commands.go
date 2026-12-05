package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kawasima/chroniclr/internal/claudecode"
	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
)

const defaultConfig = "schemaVersion: 1\n"
const defaultGitignore = ".local/\n"

func runInit(env Env, args []string) error {
	if len(args) != 0 {
		return errors.New("init takes no arguments")
	}
	dir := filepath.Join(env.Dir, corpus.DirName)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists", dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(defaultConfig), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(defaultGitignore), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Initialized %s\n", dir)
	return nil
}

func runRecord(env Env, args []string) error {
	fl := newFlags("record", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	var in decision.Decision
	if err := readInput(env, &in); err != nil {
		return err
	}
	if len(in.Supersedes) > 0 {
		return errors.New("use `chroniclr supersede <id>...` to replace decisions")
	}
	return recordDecision(env, c, &in, *asJSON)
}

// recordDecision completes, checks and publishes a decision read from input.
func recordDecision(env Env, c *corpus.Corpus, in *decision.Decision, asJSON bool) error {
	if in.ID != "" || in.Recorded != (decision.Recorded{}) {
		return errors.New("id and recorded are assigned by chroniclr; leave them out")
	}
	rec := recorded(env, c.Root)
	if in.Force == "" {
		in.Force = decision.ForcePrecedent
	}
	for i := range in.Claims {
		cl := &in.Claims[i]
		if cl.Provenance.RecordedBy != "" {
			return errors.New("claims[].provenance.recordedBy is assigned by chroniclr; leave it out")
		}
		cl.Provenance.RecordedBy = rec.By
		if cl.Status == "" {
			cl.Status = "unverified"
		}
	}
	in.AssignLocalIDs()
	in.Recorded = rec
	in.ID = placeholderID(decision.KindDecision)
	if err := in.Validate(); err != nil {
		return err
	}
	if in.Question != "" && c.Questions[in.Question] == nil {
		return fmt.Errorf("question %s does not exist; record it first with `chroniclr question record`", in.Question)
	}
	for _, r := range in.Relations {
		if c.Decisions[r.Target] == nil {
			return fmt.Errorf("%s target %s does not exist", r.Type, r.Target)
		}
	}
	if in.Question != "" {
		replaced := map[string]bool{}
		for _, s := range in.Supersedes {
			replaced[s] = true
		}
		for _, cur := range c.CurrentFor(in.Question) {
			if !replaced[cur] {
				return fmt.Errorf("%s already answers question %s; use `chroniclr supersede %s` to replace it", cur, in.Question, cur)
			}
		}
	}
	id, path, err := corpus.CreateNew(c.Root, decision.KindDecision, func(id string) any {
		d := *in
		d.ID = id
		return &d
	})
	if err != nil {
		return err
	}
	return reportCreated(env, asJSON, id, path)
}

func runQuestion(env Env, args []string) error {
	if len(args) == 0 || args[0] != "record" {
		return errors.New("usage: chroniclr question record < question.json")
	}
	fl := newFlags("question record", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	root, err := corpus.FindRoot(env.Dir)
	if err != nil {
		return err
	}
	var in decision.Question
	if err := readInput(env, &in); err != nil {
		return err
	}
	if in.ID != "" || in.Recorded != (decision.Recorded{}) {
		return errors.New("id and recorded are assigned by chroniclr; leave them out")
	}
	in.Recorded = recorded(env, root)
	in.ID = placeholderID(decision.KindQuestion)
	if err := in.Validate(); err != nil {
		return err
	}
	id, path, err := corpus.CreateNew(root, decision.KindQuestion, func(id string) any {
		q := in
		q.ID = id
		return &q
	})
	if err != nil {
		return err
	}
	return reportCreated(env, *asJSON, id, path)
}

func runValidate(env Env, args []string) error {
	fl := newFlags("validate", env.Stderr)
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	problems := c.Validate()
	for _, p := range problems {
		rel, err := filepath.Rel(env.Dir, p.Path)
		if err != nil {
			rel = p.Path
		}
		fmt.Fprintf(env.Stdout, "%s: %v\n", rel, p.Err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d problem(s) found", len(problems))
	}
	fmt.Fprintf(env.Stdout, "OK: %d questions, %d decisions\n", len(c.Questions), len(c.Decisions))
	return nil
}

// placeholderID is a syntactically valid ID used to validate a record before its real ID is allocated.
func placeholderID(k decision.Kind) string { return string(k) + "-000000000000" }

func reportCreated(env Env, asJSON bool, id, path string) error {
	rel, err := filepath.Rel(env.Dir, path)
	if err != nil {
		rel = path
	}
	if asJSON {
		return writeJSON(env.Stdout, map[string]string{"id": id, "path": rel})
	}
	fmt.Fprintf(env.Stdout, "Recorded %s (%s)\n", id, rel)
	return nil
}

func runResolve(env Env, args []string) error {
	fl := newFlags("resolve", env.Stderr)
	path := fl.String("path", "", "file path to resolve (required)")
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("--path is required")
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	p := *path
	if !filepath.IsAbs(p) {
		p = filepath.Join(env.Dir, p)
	}
	rel, ok := corpus.RelPath(c.Root, p)
	if !ok {
		return fmt.Errorf("%s is outside the repository", *path)
	}
	matches := query.Resolve(c, rel)
	if *asJSON {
		type item struct {
			ID        string         `json:"id"`
			Force     decision.Force `json:"force"`
			Statement string         `json:"statement"`
			MatchedBy string         `json:"matchedBy"`
		}
		items := []item{}
		for _, m := range matches {
			items = append(items, item{m.Decision.ID, m.Decision.Force, m.Decision.Statement, m.MatchedBy})
		}
		return writeJSON(env.Stdout, map[string]any{"path": rel, "decisions": items})
	}
	if len(matches) == 0 {
		fmt.Fprintf(env.Stdout, "No decisions cover %s.\n", rel)
		return nil
	}
	fmt.Fprintf(env.Stdout, "Decisions covering %s:\n", rel)
	for _, m := range matches {
		fmt.Fprintf(env.Stdout, "- %s [%s] %s (scope: %s)\n", m.Decision.ID, m.Decision.Force, render.FirstLine(m.Decision.Statement), m.MatchedBy)
	}
	return nil
}

func runExplain(env Env, args []string) error {
	fl := newFlags("explain", env.Stderr)
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: chroniclr explain <decision-id>")
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	e, err := query.Explain(c, fl.Arg(0))
	if err != nil {
		return err
	}
	return render.Explain(env.Stdout, e)
}

// runHook never fails: a broken hook must not stop the agent's work.
func runHook(env Env, args []string) error {
	if err := claudecode.Handle(env.Stdin, env.Stdout); err != nil {
		fmt.Fprintf(env.Stderr, "chroniclr hook: %v\n", err)
	}
	return nil
}

func runChallenge(env Env, args []string) error {
	fl := newFlags("challenge", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: chroniclr challenge <decision-id>")
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	ch, err := query.ChallengeDecision(c, fl.Arg(0))
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(env.Stdout, ch)
	}
	return render.Challenge(env.Stdout, ch)
}

// runRender writes decisions as Markdown documents for people: one file per
// decision under --out, or all of them to stdout, oldest first.
func runRender(env Env, args []string) error {
	fl := newFlags("render", env.Stderr)
	out := fl.String("out", "", "directory to write one Markdown file per decision (default: stdout)")
	currentOnly := fl.Bool("current", false, "only decisions in effect")
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(c.Decisions))
	for id := range c.Decisions {
		if *currentOnly && c.Status(id).Lifecycle != corpus.Current {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := c.Decisions[ids[i]].Recorded.At, c.Decisions[ids[j]].Recorded.At
		if a != b {
			return a < b
		}
		return ids[i] < ids[j]
	})
	if *out != "" {
		dir := *out
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(env.Dir, dir)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	for i, id := range ids {
		e, err := query.Explain(c, id)
		if err != nil {
			return err
		}
		if *out == "" {
			if i > 0 {
				fmt.Fprint(env.Stdout, "\n")
			}
			if err := render.Document(env.Stdout, e); err != nil {
				return err
			}
			continue
		}
		var b strings.Builder
		render.Document(&b, e)
		dir := *out
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(env.Dir, dir)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(b.String()), 0o644); err != nil {
			return err
		}
	}
	if *out != "" {
		fmt.Fprintf(env.Stdout, "Wrote %d decision(s) to %s\n", len(ids), *out)
	}
	return nil
}
