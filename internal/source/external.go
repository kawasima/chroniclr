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

	"github.com/kawasima/chroniclr/internal/corpus"
)

// External is an adapter run as the executable chroniclr-source-<kind>:
// each call runs it through Exec with the operation as its one argument, a
// JSON request on stdin and a JSON response on stdout. What it answers is
// checked by Access, as every adapter's answer is.
type External struct {
	Kind string
	Path string
}

// FindExternal looks up the adapter for kind on PATH. A kind that is not a
// plain name is refused, and an executable found through a relative entry
// of PATH is not run.
func FindExternal(kind string) (*External, error) {
	if !corpus.ValidSourceKind(kind) {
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
	in, err := json.Marshal(req)
	if err != nil {
		return err
	}
	stdout, err := Exec(ctx, e.Path, []string{op}, in)
	if err != nil {
		return fmt.Errorf("the adapter for %s failed on %s: %w", e.Kind, op, err)
	}
	if err := strictJSON(stdout, out); err != nil {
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
	err := e.call(ctx, "describe", struct{}{}, &d)
	return d, err
}

func (e *External) List(ctx context.Context, scopes []string, cursor string) (Listing, error) {
	var l Listing
	err := e.call(ctx, "list", map[string]any{"cursor": cursor, "scopes": scopes}, &l)
	return l, err
}

func (e *External) Revision(ctx context.Context, refs []string) ([]Resolution, error) {
	var r struct {
		Results []Resolution `json:"results"`
	}
	err := e.call(ctx, "revision", map[string]any{"refs": refs}, &r)
	return r.Results, err
}

func (e *External) Read(ctx context.Context, source string) (Snapshot, error) {
	var s Snapshot
	err := e.call(ctx, "read", map[string]string{"source": source}, &s)
	return s, err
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
