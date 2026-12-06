// Command release checks that a change to what is released raises the
// release's version.
//
//	go run ./scripts/release BEFORE
//
// compares the commit BEFORE with HEAD, whose files must be the working
// tree. What is released is what the scope of the current required
// decision answering the release question covers, in either state: the
// rule and the files it is about are one definition. The version is the
// plugin manifest's, which the command embeds; Claude Code takes it as the
// identity of an installed plugin, so two releases must never share one.
// It is MAJOR.MINOR.PATCH, it never goes down, and it goes up when what is
// released changes.
//
// It exits 0 when the change keeps these rules, 1 when it breaks one, and
// 2 when it cannot establish which.
package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kawasima/chroniclr"
	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

const (
	// question asks what a release is; a decision answering it may be
	// superseded, the question stays.
	question = "Q-G9H7DRNCCGTX"
	manifest = "plugin/.claude-plugin/plugin.json"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/release BEFORE")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var broken ruleError
		if errors.As(err, &broken) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}

type ruleError string

func (e ruleError) Error() string { return string(e) }

func run(before string) error {
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if err := os.Chdir(strings.TrimSpace(string(top))); err != nil {
		return err
	}
	now, err := rule(".")
	if err != nil {
		return err
	}
	if now == nil {
		return fmt.Errorf("no current required decision answers %s, which says what is released", question)
	}
	scopes := []decision.Scope{now.Scope}
	earlier, err := ruleAt(before)
	if err != nil {
		return err
	}
	if earlier != nil {
		scopes = append(scopes, earlier.Scope)
	}
	out, err := git("diff", "-z", "--no-renames", "--name-only", before, "HEAD")
	if err != nil {
		return err
	}
	changed := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	was, err := git("show", before+":"+manifest)
	if err != nil {
		return err
	}
	is, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	return check(changed, scopes, was, is)
}

// rule returns the current required decision answering question in the
// records under root, or nil if there is none.
func rule(root string) (*decision.Decision, error) {
	c, err := corpus.Load(root)
	if err != nil {
		return nil, err
	}
	if u := c.Unreadable(decision.KindDecision, decision.KindWithdrawal); len(u) > 0 {
		return nil, fmt.Errorf("%s: %s", root, u[0].Message)
	}
	var found []*decision.Decision
	for _, d := range c.Decisions {
		if d.Question == question && d.Force == decision.ForceRequired && c.Status(d.ID).Lifecycle == corpus.Current {
			found = append(found, d)
		}
	}
	if len(found) > 1 {
		return nil, fmt.Errorf("%s: %d current decisions answer %s; settle which one says what is released", root, len(found), question)
	}
	if len(found) == 0 {
		return nil, nil
	}
	return found[0], nil
}

// ruleAt returns the rule as the commit at held it.
func ruleAt(at string) (*decision.Decision, error) {
	if out, err := git("ls-tree", "--name-only", at, "--", corpus.DirName); err != nil || len(out) == 0 {
		return nil, err
	}
	out, err := git("archive", "--format=tar", at, "--", corpus.DirName)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "chroniclr-release-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	r := tar.NewReader(bytes.NewReader(out))
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(h.Name))
		b, err := io.ReadAll(r)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(p), 0o755)
		}
		if err == nil {
			err = os.WriteFile(p, b, 0o644)
		}
		if err != nil {
			return nil, err
		}
	}
	return rule(dir)
}

// check applies the rules to a change of the paths changed, from the
// manifest was to the manifest is.
func check(changed []string, scopes []decision.Scope, was, is []byte) error {
	v, err := chroniclr.ManifestVersion(is)
	if err != nil {
		return err
	}
	r, err := chroniclr.ParseRelease(v)
	if err != nil {
		return ruleError(fmt.Sprintf("%s: %v", manifest, err))
	}
	w, err := chroniclr.ManifestVersion(was)
	if err != nil {
		return err
	}
	if wr, err := chroniclr.ParseRelease(w); err == nil && r.Before(wr) {
		return ruleError(fmt.Sprintf("%s: version %s is lower than %s", manifest, v, w))
	}
	if v != w {
		return nil
	}
	for _, p := range changed {
		if released(p, scopes) {
			return ruleError(fmt.Sprintf("%s changed, which is released, but %s still has version %s: raise it, or installed plugins keep the release they have", p, manifest, v))
		}
	}
	return nil
}

// released reports whether p is in any of scopes. Files under .chroniclr/
// are never in a scope.
func released(p string, scopes []decision.Scope) bool {
	if p == "" || corpus.InCorpusDir(p) {
		return false
	}
	for _, s := range scopes {
		if _, ok := corpus.MatchScope(s, p); ok {
			return true
		}
	}
	return false
}

func git(args ...string) ([]byte, error) {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}
