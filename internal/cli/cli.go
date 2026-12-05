// Package cli implements the chroniclr command line.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Env carries the process environment so commands can be tested.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Dir    string
	Getenv func(string) string
	Now    func() time.Time
}

// OSEnv returns an Env bound to the real process.
func OSEnv() Env {
	wd, _ := os.Getwd()
	return Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Dir: wd, Getenv: os.Getenv, Now: time.Now}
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
	}
}

// Run executes the command line and returns the process exit code.
func Run(env Env, args []string) int {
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
	fmt.Fprintln(w, "usage: chroniclr <command> [options]")
	fmt.Fprintln(w)
	for _, name := range sortedKeys(commands) {
		fmt.Fprintf(w, "  %-10s %s\n", name, commands[name].summary)
	}
}

func loadCorpus(env Env) (*corpus.Corpus, error) {
	root, err := corpus.FindRoot(env.Dir)
	if err != nil {
		return nil, err
	}
	return corpus.Load(root)
}

// readInput decodes one JSON value from stdin, rejecting unknown fields.
func readInput(env Env, v any) error {
	data, err := io.ReadAll(env.Stdin)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return errors.New("expected a JSON object on stdin")
	}
	if err := corpus.DecodeJSON(data, v); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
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
		if name := gitOutput(root, "config", "user.name"); name != "" {
			r.By = "human:" + name
		}
	}
	r.BaseCommit = gitOutput(root, "rev-parse", "HEAD")
	return r
}

func gitOutput(dir string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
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
