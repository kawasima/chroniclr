package corpus

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/plain"
)

// ErrExists is returned when a record file with the same ID already exists.
var ErrExists = errors.New("record already exists")

// RejectedError lists the problems a record would have introduced.
type RejectedError struct{ Problems []Diagnostic }

func (e *RejectedError) Error() string {
	var b strings.Builder
	b.WriteString("the record would make the corpus inconsistent:")
	for _, d := range e.Problems {
		b.WriteString("\n- " + plain.OneLine(d.Message))
	}
	return b.String()
}

// IncompleteError says a record was not checked, and so not written,
// because part of the corpus could not be read.
type IncompleteError struct{ Unreadable []Diagnostic }

func (e *IncompleteError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the record cannot be checked against the corpus: %d record file(s) could not be read, and one of them may hold a record it conflicts with:", len(e.Unreadable))
	for i, d := range e.Unreadable {
		if i == 10 {
			fmt.Fprintf(&b, "\n- … and %d more", len(e.Unreadable)-i)
			break
		}
		b.WriteString("\n- " + plain.OneLine(d.Message))
	}
	b.WriteString("\nFix or remove the file(s), then record again.")
	return b.String()
}

// Publish adds one record to the corpus at root. Under the corpus write
// lock it loads the corpus, calls build with the corpus and a fresh ID (build
// may refuse), and refuses the record if adding it would introduce an error
// the corpus does not already have. Only then is the file created.
//
// The check is only as good as the corpus it reads: a file that cannot be
// read may hold a competing answer or the decision a new record refers to.
// So nothing is written while any record file is unreadable.
//
// The lock serializes writers in one working tree. Records made on other
// branches can still disagree once merged; validate reports that.
func Publish(root string, k decision.Kind, build func(c *Corpus, id string) (Record, error)) (string, string, error) {
	local := filepath.Join(root, DirName, ".local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		return "", "", err
	}
	release, err := filelock.Lock(context.Background(), filepath.Join(local, "write.lock"))
	if err != nil {
		return "", "", fmt.Errorf("lock the corpus: %w", err)
	}
	defer release()
	c := Load(root)
	if len(c.loadProblems) > 0 {
		return "", "", &IncompleteError{c.loadProblems}
	}
	for range 5 {
		id, err := decision.NewID(k)
		if err != nil {
			return "", "", err
		}
		if c.has(id) {
			continue
		}
		rec, err := build(c, id)
		if err != nil {
			return "", "", err
		}
		if added := newErrors(c, c.with(k, id, rec)); len(added) > 0 {
			return "", "", &RejectedError{added}
		}
		path, err := Create(root, id, rec)
		if errors.Is(err, ErrExists) {
			continue
		}
		return id, path, err
	}
	return "", "", errors.New("could not allocate a unique id")
}

func (c *Corpus) has(id string) bool {
	_, err := os.Lstat(c.RecordPath(id))
	return err == nil
}

// with returns a copy of the corpus with one more record, projected anew.
func (c *Corpus) with(k decision.Kind, id string, rec Record) *Corpus {
	n := &Corpus{
		Root:         c.Root,
		Questions:    maps.Clone(c.Questions),
		Decisions:    maps.Clone(c.Decisions),
		Withdrawals:  maps.Clone(c.Withdrawals),
		Annotations:  maps.Clone(c.Annotations),
		Reframings:   maps.Clone(c.Reframings),
		Examinations: maps.Clone(c.Examinations),
		loadProblems: c.loadProblems,
	}
	switch r := rec.(type) {
	case *decision.Question:
		n.Questions[id] = r
	case *decision.Decision:
		n.Decisions[id] = r
	case *decision.Withdrawal:
		n.Withdrawals[id] = r
	case *decision.Annotation:
		n.Annotations[id] = r
	case *decision.Reframing:
		n.Reframings[id] = r
	case *decision.Examination:
		n.Examinations[id] = r
	default:
		panic(fmt.Sprintf("record of kind %c has type %T", k, rec))
	}
	n.project()
	return n
}

// newErrors returns the errors of after that are new or larger than in
// before. Violations are compared, not messages: a record that shrinks an
// existing inconsistency, such as withdrawing one of three competing
// answers, is a repair and is allowed.
func newErrors(before, after *Corpus) []Diagnostic {
	had := violationSizes(before.Errors())
	var out []Diagnostic
	for _, d := range after.Errors() {
		if d.Grows(had) {
			out = append(out, d)
		}
	}
	return out
}

// Create writes a new record file for id under root/.chroniclr. The record
// must pass the same checks as on loading; a tool never writes a file that
// Load would reject. Create never overwrites: the content is written to a
// temporary file and hard-linked into place, which fails if the target
// exists, so a half-written file is never visible under its final name.
func Create(root, id string, rec Record) (string, error) {
	k, ok := decision.ParseID(id)
	if !ok {
		return "", fmt.Errorf("invalid id %q", id)
	}
	data, err := EncodeYAML(rec)
	if err != nil {
		return "", err
	}
	g, err := ParseYAML(data)
	if err != nil {
		return "", fmt.Errorf("encoded record does not read back: %w", err)
	}
	if err := DecodeRecord(k, g, NewRecord(k)); err != nil {
		return "", err
	}
	if got, _ := g.(map[string]any)["id"].(string); got != id {
		return "", fmt.Errorf("record id %q does not match %s", got, id)
	}
	dir := filepath.Join(root, DirName, KindDir(k))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// A record is a file of the repository like any other, created with the
	// permissions the user's umask gives new files, not those of a private
	// temporary file. It is written whole under a name of its own and then
	// linked to its final name, which never replaces a record.
	tmp, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf(".tmp-%s-%d", id, os.Getpid())), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	final := filepath.Join(dir, id+".yaml")
	if err := os.Link(tmp.Name(), final); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("%s: %w", final, ErrExists)
		}
		return "", err
	}
	return final, nil
}

// NewRecord returns an empty record of kind k.
func NewRecord(k decision.Kind) Record {
	switch k {
	case decision.KindQuestion:
		return &decision.Question{}
	case decision.KindDecision:
		return &decision.Decision{}
	case decision.KindWithdrawal:
		return &decision.Withdrawal{}
	case decision.KindAnnotation:
		return &decision.Annotation{}
	case decision.KindReframing:
		return &decision.Reframing{}
	case decision.KindExamination:
		return &decision.Examination{}
	}
	panic(fmt.Sprintf("unknown record kind %c", k))
}
