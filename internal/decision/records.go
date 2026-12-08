package decision

import (
	"errors"
	"slices"
)

// Withdrawal takes a decision out of effect without replacing it.
type Withdrawal struct {
	ID       string   `json:"id" yaml:"id"`
	Decision string   `json:"decision" yaml:"decision"`
	Reason   string   `json:"reason" yaml:"reason" render:"text"`
	Recorded Recorded `json:"recorded" yaml:"recorded"`
}

func (w *Withdrawal) Validate() error { return nil }

// Target points at a decision or at one claim inside it.
type Target struct {
	Decision string `json:"decision" yaml:"decision"`
	Claim    string `json:"claim,omitempty" yaml:"claim,omitempty"`
}

// Annotation adds knowledge found after a decision was made. With a claim
// target and a status it records that the claim was confirmed or refuted;
// otherwise it adds later-found context. It never rewrites the decision:
// reasons found later are kept apart from the reasons the decision had.
type Annotation struct {
	ID     string `json:"id" yaml:"id"`
	Target Target `json:"target" yaml:"target"`
	Status string `json:"status,omitempty" yaml:"status,omitempty"` // confirmed | refuted | unverified
	// Force, when set, is a force the decision is raised to: what was built
	// on it since it was made makes it costlier to undo. It only raises.
	Force      Force      `json:"force,omitempty" yaml:"force,omitempty"`
	Text       string     `json:"text" yaml:"text" render:"text"`
	Provenance Provenance `json:"provenance" yaml:"provenance"`
	Recorded   Recorded   `json:"recorded" yaml:"recorded"`
}

func (a *Annotation) Validate() error { return nil }

// Reframing records that two questions are related, typically that a
// question once taken as given turned out to be one answer to a broader one.
// Neither question nor any decision changes.
type Reframing struct {
	ID       string   `json:"id" yaml:"id"`
	From     string   `json:"from" yaml:"from"`
	To       string   `json:"to" yaml:"to"`
	Relation string   `json:"relation" yaml:"relation"` // broader: To is broader than From | narrower | related
	Reason   string   `json:"reason" yaml:"reason" render:"text"`
	Recorded Recorded `json:"recorded" yaml:"recorded"`
}

func (r *Reframing) Validate() error {
	if r.From == r.To {
		return errors.New("from and to are the same question")
	}
	return nil
}

// Examination records that a source outside the corpus, such as an issue or
// a discussion, was examined at a revision, and what came of it: the records
// that express it, or why there was nothing to record. Examining the source
// again adds an examination that names this one in Previous; the
// examinations of a source that no other names are its heads. An
// examination changes no decision's force or lifecycle.
type Examination struct {
	ID string `json:"id" yaml:"id"`
	// Source is the source's identity as its adapter assigns it.
	Source string `json:"source" yaml:"source"`
	// Locator is where the source was found when it was examined, for people.
	Locator string `json:"locator,omitempty" yaml:"locator,omitempty"`
	// Revision is the revision that was read, as its adapter gave it.
	Revision   string   `json:"revision" yaml:"revision"`
	Previous   []string `json:"previous,omitempty" yaml:"previous,omitempty"`
	Records    []string `json:"records,omitempty" yaml:"records,omitempty"`
	References []string `json:"references,omitempty" yaml:"references,omitempty"`
	// Reason says why the source holds nothing to record; it is given
	// exactly when Records is empty.
	Reason   string   `json:"reason,omitempty" yaml:"reason,omitempty" render:"text"`
	Recorded Recorded `json:"recorded" yaml:"recorded"`
}

func (x *Examination) Validate() error {
	if slices.Contains(x.Previous, x.ID) {
		return errors.New("an examination cannot name itself in previous")
	}
	return nil
}
