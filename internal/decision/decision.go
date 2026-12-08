package decision

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"golang.org/x/text/unicode/norm"
)

// Force says how strongly a decision binds later work inside its scope.
type Force string

const (
	ForceRequired  Force = "required"
	ForcePreferred Force = "preferred"
	ForcePrecedent Force = "precedent"
)

// MustExplain reports whether an agent has to read the decision before editing in its scope.
// What is enforced is knowing about the decision, not obeying it.
func (f Force) MustExplain() bool { return f == ForceRequired || f == ForcePreferred }

// Meaning says what f asks of later work inside the scope. Every
// explanation of a decision carries it; the spec's table of forces says
// the same, and a test holds the two together.
func (f Force) Meaning() string {
	switch f {
	case ForceRequired:
		return "Must hold inside the scope. Departing from it means revisiting the decision itself, with the person you work for."
	case ForcePreferred:
		return "The default inside the scope. Departing from it needs a stated reason."
	}
	return "A past choice, recorded for reference. It binds nothing."
}

func (f Force) Valid() bool {
	return f == ForceRequired || f == ForcePreferred || f == ForcePrecedent
}

// Stronger reports whether f binds more than g: required, then preferred, then precedent.
func (f Force) Stronger(g Force) bool { return f.rank() > g.rank() }

func (f Force) rank() int {
	switch f {
	case ForceRequired:
		return 2
	case ForcePreferred:
		return 1
	}
	return 0
}

// Scope lists repository-relative, slash-separated glob patterns (doublestar syntax).
type Scope struct {
	Include []string `json:"include" yaml:"include"`
	Exclude []string `json:"exclude,omitempty" yaml:"exclude,omitempty"`
}

// Recorded tells when, by whom and from where a record entered the corpus.
type Recorded struct {
	At         string `json:"at" yaml:"at"`
	By         string `json:"by" yaml:"by"`
	Session    string `json:"session,omitempty" yaml:"session,omitempty" render:"text"`
	BaseCommit string `json:"baseCommit,omitempty" yaml:"baseCommit,omitempty" render:"text"`
}

// Decision is an immutable snapshot of an answer to a question and of the deliberation behind it.
type Decision struct {
	ID            string `json:"id" yaml:"id"`
	Question      string `json:"question,omitempty" yaml:"question,omitempty"`
	Statement     string `json:"statement" yaml:"statement" render:"text"`
	Rationale     string `json:"rationale" yaml:"rationale" render:"text"`
	RecordedForce Force  `json:"force" yaml:"force"`
	Scope         Scope  `json:"scope" yaml:"scope"`
	Context       string `json:"context,omitempty" yaml:"context,omitempty" render:"text"`

	Criteria       []Criterion       `json:"criteria,omitempty" yaml:"criteria,omitempty"`
	Options        []Option          `json:"options,omitempty" yaml:"options,omitempty"`
	Arguments      []Argument        `json:"arguments,omitempty" yaml:"arguments,omitempty"`
	Claims         []Claim           `json:"claims,omitempty" yaml:"claims,omitempty"`
	Consequences   *Consequences     `json:"consequences,omitempty" yaml:"consequences,omitempty"`
	ReconsiderWhen []Reconsideration `json:"reconsiderWhen" yaml:"reconsiderWhen"`
	Relations      []Relation        `json:"relations,omitempty" yaml:"relations,omitempty"`
	Supersedes     []string          `json:"supersedes,omitempty" yaml:"supersedes,omitempty"`

	Recorded Recorded `json:"recorded" yaml:"recorded"`
}

// MaxStatement is the most bytes a current decision's statement may have.
// The statement is what an edit requires reading, so every summary shows
// it whole, and it must fit a summary with room to spare; what does not
// fit in it belongs in the rationale or the context. The corpus reports a
// longer one (corpus.Corpus.checkCurrent).
const MaxStatement = 2 * 1024

// Validate checks the rules of a single decision that its JSON Schema cannot
// state: local IDs and the references between parts of the decision. The
// schema in spec/decision.schema.json defines the shape and is checked first.
func (d *Decision) Validate() error {
	var errs []error
	for _, p := range append(append([]string{}, d.Scope.Include...), d.Scope.Exclude...) {
		if err := checkPattern(p); err != nil {
			errs = append(errs, fmt.Errorf("scope pattern %q %w", p, err))
		}
	}
	errs = append(errs, d.validateDeliberation()...)
	return errors.Join(errs...)
}

// checkPattern checks what the schema cannot: that a scope pattern is valid
// doublestar syntax. Its form as a clean repository-relative path is a
// schema rule ($defs/glob). A backslash only escapes a character of the
// syntax, so that a file named with one, such as src/[id]/page.tsx, can be
// named as src/\\[id\\]/page.tsx; any other backslash, as in a path
// written with Windows separators, is refused.
func checkPattern(p string) error {
	// A pattern is matched in NFC (corpus.MatchScope).
	p = norm.NFC.String(p)
	if strings.Contains(escaped.ReplaceAllString(p, ""), "\\") || !doublestar.ValidatePattern(p) {
		return errors.New("is not a valid repository-relative glob")
	}
	return nil
}

var escaped = regexp.MustCompile(`\\[*?\[\]{}\\]`)
