// Package cli implements the chroniclr command line.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/gitcmd"
	"github.com/kawasima/chroniclr/internal/render"
)

// Env carries the process environment so commands can be tested.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Dir    string
	// Root is the repository given with --root. When empty, commands find
	// the corpus by walking up from Dir.
	Root   string
	Getenv func(string) string
	Now    func() time.Time
	// Git runs git in a directory and returns its trimmed output, or ""
	// when it fails. Nil runs git.
	Git func(dir string, args ...string) string
}

// OSEnv returns an Env bound to the real process.
func OSEnv() Env {
	wd, _ := os.Getwd()
	if wd != "" {
		// Getwd may return $PWD, which can be spelled through links.
		// One that cannot be resolved fails what needs it (FindRoot).
		wd, _ = corpus.Workdir(wd)
	}
	return Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Dir: wd, Getenv: os.Getenv, Now: time.Now, Git: gitOutput}
}

type command struct {
	summary string
	run     func(env Env, args []string) error
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"init":      {"create .chroniclr/ in the current directory", runInit},
		"record":    {"record a decision read as JSON from stdin", runRecord},
		"resolve":   {"list decisions whose scope covers a path", runResolve},
		"explain":   {"show a decision with its context", runExplain},
		"challenge": {"list what a decision rests on that could be questioned", runChallenge},
		"hook":      {"handle a Claude Code hook event read from stdin", runHook},
		"question":  {"record a question read as JSON from stdin (question record)", runQuestion},
		"validate":  {"check every record and the links between them", runValidate},
		"render":    {"write decisions as Markdown documents for people", runRender},
		"supersede": {"record a decision (JSON on stdin) that replaces the given decisions", runSupersede},
		"withdraw":  {"take a decision out of effect without replacing it", runWithdraw},
		"annotate":  {"add later-found context or a verdict on a claim (JSON on stdin)", runAnnotate},
		"reframe":   {"relate two questions, e.g. a broader question found later (JSON on stdin)", runReframe},
		"version":   {"print the release this command was built from", runVersion},
		"sources":   {"list outside sources that need examining (pending), or read one (read)", runSources},
		"examine":   {"record that an outside source was examined (JSON on stdin)", runExamine},
	}
}

// Run executes the command line and returns the process exit code.
func Run(env Env, args []string) int {
	for len(args) > 0 && (args[0] == "--root" || strings.HasPrefix(args[0], "--root=")) {
		_, rest, ok := strings.Cut(args[0], "=")
		if !ok {
			if len(args) < 2 {
				fmt.Fprintln(env.Stderr, "chroniclr: --root needs a directory")
				return 2
			}
			rest, args = args[1], args[1:]
		}
		env.Root = rest
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage(env.Stdout)
		return 0
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(env.Stderr, "chroniclr: unknown command %q\n", args[0])
		usage(env.Stderr)
		return 2
	}
	if err := cmd.run(env, args[1:]); err != nil {
		fmt.Fprintf(env.Stderr, "chroniclr %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: chroniclr [--root <repository>] <command> [options]")
	fmt.Fprintln(w)
	for _, name := range sortedKeys(commands) {
		fmt.Fprintf(w, "  %-10s %s\n", name, commands[name].summary)
	}
}

// corpusRoot returns the repository the command works on: the one given
// with --root, which must contain .chroniclr, or else the nearest one above
// the working directory.
func corpusRoot(env Env) (string, error) {
	if env.Root == "" {
		return corpus.FindRoot(env.Dir)
	}
	root, err := corpus.Path(env.Dir, env.Root)
	if err != nil || !corpus.IsRoot(root) {
		return "", fmt.Errorf("--root %s: no %s there", render.Word(env.Root), corpus.DirName)
	}
	return root, nil
}

// loadCorpus loads the corpus the command works on with load, which the
// command names: corpus.LoadCached for one whose result nobody else relies
// on, corpus.Load for validate and every write.
func loadCorpus(env Env, load func(root string) *corpus.Corpus) (*corpus.Corpus, error) {
	root, err := corpusRoot(env)
	if err != nil {
		return nil, err
	}
	return load(root), nil
}

// invocation is how the output should tell the reader to run chroniclr on
// the same corpus: with --root if the command was given one.
func invocation(env Env, c *corpus.Corpus) render.Invocation { return invocationAt(env, c.Root) }

func invocationAt(env Env, root string) render.Invocation {
	return render.NewInvocation(env.Dir, root, env.Root != "")
}

// recorded fills provenance of the write from the environment, never from input,
// so an agent cannot claim to be a human by passing a field.
func recorded(env Env, root string) decision.Recorded {
	r := decision.Recorded{At: env.Now().UTC().Format(time.RFC3339)}
	if env.Getenv("CLAUDECODE") == "1" {
		r.By = "agent:claude-code"
		r.Session = env.Getenv("CLAUDE_CODE_SESSION_ID")
	} else {
		r.By = "human"
		if name := env.git(root, "config", "user.name"); name != "" {
			r.By = "human:" + name
		}
	}
	r.BaseCommit = env.git(root, "rev-parse", "HEAD")
	return r
}

func (env Env) git(dir string, args ...string) string {
	if env.Git == nil {
		return gitOutput(dir, args...)
	}
	return env.Git(dir, args...)
}

func gitOutput(dir string, args ...string) string {
	out, err := gitcmd.Command(context.Background(), dir, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
