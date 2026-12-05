package cli

import (
	"errors"
	"fmt"
	"io"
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

func runValidate(env Env, args []string) error {
	fl := newFlags("validate", env.Stderr)
	if err := fl.Parse(args); err != nil {
		return err
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	errs := 0
	for _, d := range c.Diagnostics {
		rel, err := filepath.Rel(env.Dir, d.Path)
		if err != nil {
			rel = d.Path
		}
		fmt.Fprintf(env.Stdout, "%s: %s: %s\n", rel, d.Severity, d.Message)
		if d.Severity == corpus.SeverityError {
			errs++
		}
	}
	if errs > 0 {
		return fmt.Errorf("%d error(s) found", errs)
	}
	fmt.Fprintf(env.Stdout, "OK: %d questions, %d decisions\n", len(c.Questions), len(c.Decisions))
	return nil
}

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
	rels := corpus.RelPaths(c.Root, p)
	if len(rels) == 0 {
		return fmt.Errorf("%s is outside the repository", *path)
	}
	rel := rels[0]
	matches := query.Resolve(c, rels...)
	if *asJSON {
		type item struct {
			ID          string              `json:"id"`
			Force       decision.Force      `json:"force"`
			Statement   string              `json:"statement"`
			MatchedBy   string              `json:"matchedBy"`
			Diagnostics []corpus.Diagnostic `json:"diagnostics,omitempty"`
		}
		items := []item{}
		for _, m := range matches {
			items = append(items, item{m.Decision.ID, m.Decision.Force, m.Decision.Statement, m.MatchedBy, m.Diagnostics})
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
		for _, d := range m.Diagnostics {
			fmt.Fprintf(env.Stdout, "  %s: %s\n", d.Severity, d.Message)
		}
	}
	return nil
}

func runExplain(env Env, args []string) error {
	fl := newFlags("explain", env.Stderr)
	page := fl.Int("page", 1, "page of the output to show")
	section := fl.String("section", "", "show one part in full: "+strings.Join(render.Sections, ", "))
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: chroniclr explain <decision-id> [--section <name>] [--page <n>]")
	}
	c, err := loadCorpus(env)
	if err != nil {
		return err
	}
	e, err := query.Explain(c, fl.Arg(0))
	if err != nil {
		return err
	}
	var text string
	if *section == "" {
		text, _, err = render.ExplainPage(e, *page)
	} else {
		text, _, err = render.ExplainSection(e, *section, *page)
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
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
