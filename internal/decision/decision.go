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
	ID        string   `json:"id" yaml:"id"`
	Question  string   `json:"question,omitempty" yaml:"question,omitempty"`
	Statement string   `json:"statement" yaml:"statement"`
	Force     Force    `json:"force" yaml:"force"`
	Scope     Scope    `json:"scope" yaml:"scope"`
	Recorded  Recorded `json:"recorded" yaml:"recorded"`
}

// Validate checks the rules a single decision must satisfy on its own.
func (d *Decision) Validate() error {
	var errs []error
	if k, ok := ParseID(d.ID); !ok || k != KindDecision {
		errs = append(errs, fmt.Errorf("id %q is not a decision id", d.ID))
	}
	if d.Question != "" {
		if k, ok := ParseID(d.Question); !ok || k != KindQuestion {
			errs = append(errs, fmt.Errorf("question %q is not a question id", d.Question))
		}
	}
	if strings.TrimSpace(d.Statement) == "" {
		errs = append(errs, errors.New("statement is empty"))
	}
	if !d.Force.Valid() {
		errs = append(errs, fmt.Errorf("force %q is not one of required, preferred, precedent", d.Force))
	}
	errs = append(errs, d.Scope.validate()...)
	if d.Recorded.At == "" || d.Recorded.By == "" {
		errs = append(errs, errors.New("recorded.at and recorded.by are required"))
	}
	return errors.Join(errs...)
}

func (s Scope) validate() []error {
	var errs []error
	if len(s.Include) == 0 {
		errs = append(errs, errors.New("scope.include is empty"))
	}
	for _, p := range append(append([]string{}, s.Include...), s.Exclude...) {
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || !doublestar.ValidatePattern(p) {
			errs = append(errs, fmt.Errorf("scope pattern %q is not a valid repository-relative glob", p))
		}
	}
	return errs
}
