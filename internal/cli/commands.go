package cli

import (
	"errors"
	"flag"
	"fmt"
	"github.com/kawasima/chroniclr"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kawasima/chroniclr/internal/claudecode"
	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
)

const defaultConfig = "schemaVersion: 1\n"
const defaultGitignore = ".local/\n"

func runInit(env Env, args []string) error {
	if len(args) != 0 {
		return errors.New("init takes no arguments")
	}
	base := env.Dir
	if env.Root != "" {
		var err error
		if base, err = corpus.Path(env.Dir, env.Root); err != nil {
			return err
		}
	}
	dir := filepath.Join(base, corpus.DirName)
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("%s already exists", render.PathWord(dir))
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
	page := pageFlags(fl, 0, "show only this page of the problems; by default all are printed")
	if err := fl.Parse(args); err != nil {
		return err
	}
	// Others rely on what validate finds, so it reads the files alone.
	root, err := corpusRoot(env)
	if err != nil {
		return err
	}
	c := corpus.Load(root)
	errs := 0
	var b strings.Builder
	for _, d := range c.Diagnostics {
		rel, err := filepath.Rel(env.Dir, d.Path)
		if err != nil {
			rel = d.Path
		}
		fmt.Fprintf(&b, "%s: %s: %s\n", render.PathWord(rel), d.Severity, plain.OneLine(d.Message))
		if d.Severity == corpus.SeverityError {
			errs++
		}
	}
	if errs == 0 {
		fmt.Fprintf(&b, "OK: %d questions, %d decisions\n", len(c.Questions), len(c.Decisions))
	}
	text := b.String()
	if at := page(); at.N > 0 {
		if text, _, err = render.Page(fmt.Sprintf("# Validate (%d problem(s))", len(c.Diagnostics)), text, at, invocation(env, c), "validate"); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(env.Stdout, text); err != nil {
		return err
	}
	if errs > 0 {
		return fmt.Errorf("%d error(s) found", errs)
	}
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
	page := pageFlags(fl, 1, "page of the output to show")
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("--path is required")
	}
	c, err := loadCorpus(env, corpus.LoadCached)
	if err != nil {
		return err
	}
	p := corpus.Abs(env.Dir, *path)
	// A spelling that cannot be found leaves the result incomplete, like
	// a record that cannot be read: what covers the spellings found is
	// shown all the same.
	rels, spellErr := new(corpus.Names).RelPaths(c.Root, p)
	if len(rels) == 0 {
		if spellErr != nil {
			return fmt.Errorf("could not tell how %s is spelled in the repository: %w", render.Word(*path), spellErr)
		}
		return fmt.Errorf("%s is outside the repository", render.Word(*path))
	}
	unspelled := ""
	if spellErr != nil {
		unspelled = plain.OneLine(spellErr.Error())
	}
	rel := rels[0]
	res := query.Resolve(c, rels...)
	if *asJSON {
		type item struct {
			ID          string              `json:"id"`
			Force       decision.Force      `json:"force"`
			Statement   string              `json:"statement"`
			MatchedBy   string              `json:"matchedBy"`
			Diagnostics []corpus.Diagnostic `json:"diagnostics,omitempty"`
		}
		items := []item{}
		for _, m := range res.Matches {
			items = append(items, item{m.Decision.ID, m.Force, m.Decision.Statement, m.MatchedBy, m.Diagnostics})
		}
		unreadable := []corpus.Diagnostic{}
		unreadable = append(unreadable, res.Unreadable...)
		out := map[string]any{"path": rel, "complete": res.Complete && unspelled == "", "unreadable": unreadable, "decisions": items}
		if unspelled != "" {
			out["unspelled"] = unspelled
		}
		return writeJSON(env.Stdout, out)
	}
	inv := invocation(env, c)
	shown := render.Word(rel)
	var b strings.Builder
	if unspelled != "" {
		fmt.Fprintf(&b, "Incomplete: not every spelling of %s could be found (%s). Listed are the decisions whose scopes hold %s; a spelling not found could put it in the scope of another, or in an exclusion of one listed.\n\n", shown, unspelled, words(rels))
	}
	if !res.Complete {
		fmt.Fprintf(&b, "Incomplete: %d record file(s) could not be read, so decisions covering %s, or their force, may be missing or out of date:\n", len(res.Unreadable), shown)
		for _, d := range res.Unreadable {
			fmt.Fprintf(&b, "- %s\n", plain.OneLine(d.Message))
		}
		b.WriteString("\n")
	}
	switch {
	case len(res.Matches) == 0 && res.Complete && unspelled == "":
		fmt.Fprintf(&b, "No decisions cover %s.\n", shown)
	case len(res.Matches) == 0:
		fmt.Fprintf(&b, "No readable decision covers %s.\n", shown)
	default:
		fmt.Fprintf(&b, "Decisions covering %s:\n", shown)
	}
	for _, m := range res.Matches {
		fmt.Fprintf(&b, "- %s [%s] %s (scope: %s)\n", m.Decision.ID, m.Force, plain.OneLine(m.Decision.Statement), plain.Line(m.MatchedBy))
		for _, d := range m.Diagnostics {
			fmt.Fprintf(&b, "  %s: %s\n", d.Severity, plain.OneLine(d.Message))
		}
	}
	text, _, err := render.Page("# Resolve "+shown, b.String(), page(), inv, "resolve", "--path", inv.Path(rel))
	if err != nil {
		return err
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
}

func runExplain(env Env, args []string) error {
	fl := newFlags("explain", env.Stderr)
	page := pageFlags(fl, 1, "page of a section to show")
	section := fl.String("section", "", "show one part in full: "+strings.Join(render.Sections, ", "))
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: chroniclr explain <decision-id> [--section <name> [--of <digest>] [--page <n>]]")
	}
	c, err := loadCorpus(env, corpus.LoadCached)
	if err != nil {
		return err
	}
	e, err := query.Explain(c, fl.Arg(0))
	if err != nil {
		return err
	}
	inv := invocation(env, c)
	var text string
	switch {
	case *section != "":
		text, _, err = render.ExplainSection(e, *section, page(), inv)
	case page() != render.PageRef{N: 1}:
		err = errors.New("the summary has one page; --page and --of apply to --section")
	default:
		text = render.ExplainSummary(e, inv)
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
}

// runVersion prints the release the command was built from.
func runVersion(env Env, args []string) error {
	if err := newFlags("version", env.Stderr).Parse(args); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "chroniclr %s\n", chroniclr.Version())
	return nil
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
	page := pageFlags(fl, 1, "page of the output to show")
	if err := fl.Parse(reorder(args)); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: chroniclr challenge <decision-id> [--page <n>]")
	}
	c, err := loadCorpus(env, corpus.LoadCached)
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
	text, _, err := render.ChallengePage(ch, page(), invocation(env, c))
	if err != nil {
		return err
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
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
	c, err := loadCorpus(env, corpus.LoadCached)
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
	var dir string
	if *out != "" {
		if dir, err = corpus.Path(env.Dir, *out); err != nil {
			return err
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
		if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(b.String()), 0o644); err != nil {
			return err
		}
	}
	if *out != "" {
		fmt.Fprintf(env.Stdout, "Wrote %d decision(s) to %s\n", len(ids), *out)
	}
	return nil
}

// pageFlags defines --page, and --of, the digest of the output an earlier
// page came from, which continuation commands pass on (render.Page).
func pageFlags(fl *flag.FlagSet, def int, usage string) func() render.PageRef {
	n := fl.Int("page", def, usage)
	of := fl.String("of", "", "digest of the output an earlier page came from; given by the command that printed it")
	return func() render.PageRef { return render.PageRef{N: *n, Of: *of} }
}

// words writes each name as render.Word does, separated by commas.
func words(names []string) string {
	ws := make([]string, len(names))
	for i, n := range names {
		ws[i] = render.Word(n)
	}
	return strings.Join(ws, ", ")
}
