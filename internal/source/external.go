package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// kindName is what a kind of source may be called: a plain name, so that
// it can name nothing but the executable chroniclr-source-<kind>.
var kindName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidKind reports whether kind is a plain name a kind of source may have.
func ValidKind(kind string) bool { return kindName.MatchString(kind) }

const (
	// externalTimeout bounds one call of an external adapter.
	externalTimeout = 60 * time.Second
	// externalLimit bounds what one call may print.
	externalLimit = 8 << 20
)

// External is an adapter run as the executable chroniclr-source-<kind>:
// each call runs it with the operation as its one argument, a JSON request
// on stdin and a JSON response on stdout, with no shell, a timeout and a
// limit on its output.
type External struct {
	Kind string
	Path string
}

// FindExternal looks up the adapter for kind on PATH. A kind that is not a
// plain name is refused, and an executable found through a relative entry
// of PATH is not run.
func FindExternal(kind string) (*External, error) {
	if !ValidKind(kind) {
		return nil, fmt.Errorf("%q is not a kind of source: a kind is a lowercase name of letters, digits and hyphens", kind)
	}
	path, err := exec.LookPath("chroniclr-source-" + kind)
	if err != nil {
		return nil, fmt.Errorf("%w: no adapter for %s: %v", ErrUnavailable, kind, err)
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%w: the adapter for %s was found at a relative path, %s", ErrUnavailable, kind, path)
	}
	return &External{Kind: kind, Path: path}, nil
}

// call runs one operation of the adapter and decodes its response into
// out, refusing fields the contract does not have.
func (e *External) call(ctx context.Context, op string, req, out any) error {
	ctx, cancel := context.WithTimeout(ctx, externalTimeout)
	defer cancel()
	in, err := json.Marshal(req)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, e.Path, op)
	cmd.Stdin = bytes.NewReader(in)
	stdout := &limited{max: externalLimit}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &limitedWriter{w: &stderr, n: 4096}
	err = cmd.Run()
	switch {
	case stdout.over:
		return fmt.Errorf("the adapter for %s printed more than %d bytes for %s", e.Kind, externalLimit, op)
	case ctx.Err() != nil:
		return fmt.Errorf("the adapter for %s did not answer %s in %s", e.Kind, op, externalTimeout)
	case err != nil:
		return fmt.Errorf("the adapter for %s failed on %s: %v: %s", e.Kind, op, err, strings.TrimSpace(stderr.String()))
	}
	if err := strictJSON(stdout.buf.Bytes(), out); err != nil {
		return fmt.Errorf("the adapter for %s answered %s with %v", e.Kind, op, err)
	}
	return nil
}

// strictJSON decodes exactly one JSON value into out, refusing fields out
// does not have.
func strictJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid JSON: %v", err)
	}
	if dec.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

func (e *External) Describe(ctx context.Context) (Description, error) {
	var d Description
	if err := e.call(ctx, "describe", struct{}{}, &d); err != nil {
		return d, err
	}
	return d, e.checked(d.check())
}

func (e *External) List(ctx context.Context, cursor string) (Listing, error) {
	var l Listing
	if err := e.call(ctx, "list", map[string]string{"cursor": cursor}, &l); err != nil {
		return l, err
	}
	for _, o := range l.Observations {
		if err := o.check(false); err != nil {
			return l, e.checked(err)
		}
	}
	return l, nil
}

func (e *External) Revision(ctx context.Context, ref string) (Observation, error) {
	var o Observation
	if err := e.call(ctx, "revision", map[string]string{"source": ref}, &o); err != nil {
		return o, err
	}
	return o, e.checked(o.check(false))
}

func (e *External) Read(ctx context.Context, source string) (Snapshot, error) {
	var s Snapshot
	if err := e.call(ctx, "read", map[string]string{"source": source}, &s); err != nil {
		return s, err
	}
	return s, e.checked(s.check())
}

func (e *External) checked(err error) error {
	if err != nil {
		return fmt.Errorf("the adapter for %s answered outside the contract: %w", e.Kind, err)
	}
	return nil
}

// token reports whether s is one word with no white space.
func token(s string) bool { return s != "" && !strings.ContainsFunc(s, isSpace) }

func isSpace(r rune) bool { return strings.ContainsRune(" \t\n\r\v\f\u0085 ", r) }

func (d Description) check() error {
	if d.Protocol != Protocol {
		return fmt.Errorf("it speaks protocol %d, not %d", d.Protocol, Protocol)
	}
	for _, p := range d.Patterns {
		if _, err := regexp.Compile(p.Regexp); err != nil {
			return fmt.Errorf("pattern %q: %v", p.Regexp, err)
		}
		if p.Locator == "" || p.Scope == "" {
			return fmt.Errorf("pattern %q writes no locator or no scope", p.Regexp)
		}
	}
	return nil
}

func (o Observation) check(revision bool) error {
	// A revision is required only where the contract requires one; the
	// revision of a snapshot is computed from its items by Revise.
	switch {
	case !token(o.Source):
		return fmt.Errorf("source %q is not one word", o.Source)
	case !token(o.Scope):
		return fmt.Errorf("scope %q of %s is not one word", o.Scope, o.Source)
	case o.Locator != "" && !token(o.Locator):
		return fmt.Errorf("locator %q of %s is not one word", o.Locator, o.Source)
	case revision && !token(o.Revision), !revision && o.Revision != "" && !token(o.Revision):
		return fmt.Errorf("revision %q of %s is not one word", o.Revision, o.Source)
	}
	return nil
}

func (s Snapshot) check() error {
	if err := s.Observation.check(false); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, it := range s.Items {
		if it.ID == "" || seen[it.ID] {
			return fmt.Errorf("an item of %s has an empty or repeated ID %q", s.Source, it.ID)
		}
		seen[it.ID] = true
	}
	for _, r := range s.References {
		if !token(r) {
			return fmt.Errorf("reference %q of %s is not one word", r, s.Source)
		}
	}
	return nil
}

// limited keeps what is written up to max bytes and notes going over.
type limited struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		l.over = true
		return 0, errors.New("output limit reached")
	}
	return l.buf.Write(p)
}

// limitedWriter keeps the first n bytes written and drops the rest.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
