package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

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
	root, err := corpus.FindRoot(env.Dir)
	if err != nil {
		return err
	}
	var in decision.Decision
	if err := readInput(env, &in); err != nil {
		return err
	}
	if in.ID != "" || in.Recorded != (decision.Recorded{}) {
		return errors.New("id and recorded are assigned by chroniclr; leave them out")
	}
	if in.Force == "" {
		in.Force = decision.ForcePrecedent
	}
	in.Recorded = recorded(env, root)
	in.ID = "D-000000000000" // placeholder so validation can run before an id is allocated
	if err := in.Validate(); err != nil {
		return err
	}
	id, path, err := corpus.CreateNew(root, decision.KindDecision, func(id string) any {
		d := in
		d.ID = id
		return &d
	})
	if err != nil {
		return err
	}
	rel, _ := filepath.Rel(env.Dir, path)
	if *asJSON {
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
		fmt.Fprintf(env.Stdout, "- %s [%s] %s (scope: %s)\n", m.Decision.ID, m.Decision.Force, firstLine(m.Decision.Statement), m.MatchedBy)
	}
	return nil
}

func runExplain(env Env, args []string) error {
	fl := newFlags("explain", env.Stderr)
	if err := fl.Parse(args); err != nil {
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
