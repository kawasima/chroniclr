package decision

import (
	"errors"
	"fmt"
	"strings"
)

// Question is a problem that is decided, possibly more than once over time.
// It holds only the problem's identity and background; the options and
// criteria considered belong to each decision's snapshot.
type Question struct {
	ID         string   `json:"id" yaml:"id"`
	Text       string   `json:"text" yaml:"text"`
	Background string   `json:"background,omitempty" yaml:"background,omitempty"`
	Recorded   Recorded `json:"recorded" yaml:"recorded"`
}

// Validate checks the rules a single question must satisfy on its own.
func (q *Question) Validate() error {
	var errs []error
	if k, ok := ParseID(q.ID); !ok || k != KindQuestion {
		errs = append(errs, fmt.Errorf("id %q is not a question id", q.ID))
	}
	if strings.TrimSpace(q.Text) == "" {
		errs = append(errs, errors.New("text is empty"))
	}
	errs = append(errs, q.Recorded.validate()...)
	return errors.Join(errs...)
}
