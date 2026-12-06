// Command release checks that a change to what is released raises the
// release's version.
//
//	go run ./scripts/release BEFORE
//
// compares the commit BEFORE with HEAD, whose files must be the working
// tree. What is released is the plugin (plugin/) and every file the
// chroniclr command is built from on any platform, as the Go tool lists
// them: Go and assembly sources, files built only elsewhere, and embedded
// files, such as the record schemas. The version is the plugin manifest's,
// which the command embeds; Claude Code takes it as the identity of an
// installed plugin, so two releases must never share one. It is a semantic
// version, it never goes down, and it goes up when what is released
// changes.
//
// It exits 0 when the change keeps these rules, 1 when it breaks one, and
// 2 when it cannot establish which.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	command  = "./cmd/chroniclr"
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
	if err := os.Chdir(strings.TrimSpace(top)); err != nil {
		return err
	}
	in, err := inputs()
	if err != nil {
		return err
	}
	out, err := git("diff", "-z", "--no-renames", "--name-status", before, "HEAD")
	if err != nil {
		return err
	}
	var changes []change
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		changes = append(changes, change{path: fields[i+1], deleted: fields[i] == "D"})
	}
	was, err := git("show", before+":"+manifest)
	if err != nil {
		return err
	}
	is, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	return check(changes, in, version([]byte(was)), version(is))
}

// change is a path that differs between the two states.
type change struct {
	path    string
	deleted bool
}

// released tells whether a changed path is part of the release: a file in
// inputs, a file under plugin/, the module's go.mod or go.sum, or a
// deleted file that is not a test from a directory that still holds
// inputs, since inputs are listed only for the later state.
func released(c change, inputs map[string]bool) bool {
	p := c.path
	switch {
	case inputs[p], strings.HasPrefix(p, "plugin/"), p == "go.mod", p == "go.sum":
		return true
	case !c.deleted, strings.HasSuffix(p, "_test.go"), strings.Contains("/"+p, "/testdata/"):
		return false
	}
	for q := range inputs {
		if path.Dir(q) == path.Dir(p) {
			return true
		}
	}
	return false
}

var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// check applies the rules to a change from version was to version is.
func check(changes []change, inputs map[string]bool, was, is string) error {
	v, ok := parse(is)
	if !ok {
		return ruleError(fmt.Sprintf("%s: version %q is not MAJOR.MINOR.PATCH", manifest, is))
	}
	if w, ok := parse(was); ok && compare(v, w) < 0 {
		return ruleError(fmt.Sprintf("%s: version %s is lower than %s", manifest, is, was))
	}
	if is != was {
		return nil
	}
	for _, c := range changes {
		if released(c, inputs) {
			return ruleError(fmt.Sprintf("%s changed, which is released, but %s still has version %s: raise it, or installed plugins keep the release they have", c.path, manifest, is))
		}
	}
	return nil
}

func parse(s string) ([3]int, bool) {
	m := semver.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func compare(a, b [3]int) int {
	for i := range a {
		if a[i] != b[i] {
			return a[i] - b[i]
		}
	}
	return 0
}

func version(b []byte) string {
	var m struct {
		Version string `json:"version"`
	}
	json.Unmarshal(b, &m)
	return m.Version
}

// inputs lists, relative to the module root, the files the command is
// built from on any platform.
func inputs() (map[string]bool, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=Dir,GoFiles,CgoFiles,IgnoredGoFiles,EmbedFiles,SFiles,Module", command)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	root, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for dec.More() {
		var p struct {
			Dir                                                    string
			GoFiles, CgoFiles, IgnoredGoFiles, EmbedFiles, SFiles []string
			Module                                                 *struct{ Main bool }
		}
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		if p.Module == nil || !p.Module.Main {
			continue
		}
		for _, files := range [][]string{p.GoFiles, p.CgoFiles, p.IgnoredGoFiles, p.EmbedFiles, p.SFiles} {
			for _, f := range files {
				if strings.HasSuffix(f, "_test.go") {
					continue
				}
				rel, err := filepath.Rel(root, filepath.Join(p.Dir, f))
				if err != nil {
					return nil, err
				}
				in[filepath.ToSlash(rel)] = true
			}
		}
	}
	if len(in) == 0 {
		return nil, errors.New("go list found no files the command is built from")
	}
	return in, nil
}

func git(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}
