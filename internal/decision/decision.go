package decision

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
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

func (f Force) Valid() bool {
	return f == ForceRequired || f == ForcePreferred || f == ForcePrecedent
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
	Session    string `json:"session,omitempty" yaml:"session,omitempty"`
	BaseCommit string `json:"baseCommit,omitempty" yaml:"baseCommit,omitempty"`
}

// Decision is an immutable snapshot of an answer to a question and of the deliberation behind it.
type Decision struct {
	ID        string `json:"id" yaml:"id"`
	Question  string `json:"question,omitempty" yaml:"question,omitempty"`
	Statement string `json:"statement" yaml:"statement"`
	Rationale string `json:"rationale" yaml:"rationale"`
	Force     Force  `json:"force" yaml:"force"`
	Scope     Scope  `json:"scope" yaml:"scope"`
	Context   string `json:"context,omitempty" yaml:"context,omitempty"`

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

// checkPattern checks that a scope pattern can match the paths it is
// matched against: repository-relative, slash-separated and clean, such as
// "src/ast/Node.java". A pattern that could never match one would leave
// the decision silently out of effect.
func checkPattern(p string) error {
	if strings.Contains(p, "\\") || !doublestar.ValidatePattern(p) {
		return errors.New("is not a valid repository-relative glob")
	}
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "":
			return errors.New(`has an empty path segment; write it without a leading, trailing or doubled "/" (a directory is "dir/**")`)
		case ".", "..":
			return errors.New(`has a "." or ".." segment; write it relative to the repository root without them`)
		}
	}
	return nil
}
