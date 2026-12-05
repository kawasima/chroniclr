package decision

import (
	"errors"
	"fmt"
	"strings"
)

// Withdrawal takes a decision out of effect without replacing it.
type Withdrawal struct {
	ID       string   `json:"id" yaml:"id"`
	Decision string   `json:"decision" yaml:"decision"`
	Reason   string   `json:"reason" yaml:"reason"`
	Recorded Recorded `json:"recorded" yaml:"recorded"`
}

func (w *Withdrawal) Validate() error {
	var errs []error
	errs = append(errs, checkID(w.ID, KindWithdrawal, "id"), checkID(w.Decision, KindDecision, "decision"))
	if strings.TrimSpace(w.Reason) == "" {
		errs = append(errs, errors.New("reason is empty"))
	}
	errs = append(errs, w.Recorded.validate()...)
	return errors.Join(errs...)
}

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
	ID         string     `json:"id" yaml:"id"`
	Target     Target     `json:"target" yaml:"target"`
	Status     string     `json:"status,omitempty" yaml:"status,omitempty"` // confirmed | refuted | unverified
	Text       string     `json:"text" yaml:"text"`
	Provenance Provenance `json:"provenance" yaml:"provenance"`
	Recorded   Recorded   `json:"recorded" yaml:"recorded"`
}

func (a *Annotation) Validate() error {
	var errs []error
	errs = append(errs, checkID(a.ID, KindAnnotation, "id"), checkID(a.Target.Decision, KindDecision, "target.decision"))
	if a.Target.Claim != "" && !claimIDRE.MatchString(a.Target.Claim) {
		errs = append(errs, fmt.Errorf("target.claim %q is malformed", a.Target.Claim))
	}
	if a.Status != "" {
		if a.Target.Claim == "" {
			errs = append(errs, errors.New("status applies to a claim; set target.claim"))
		}
		if !oneOf(a.Status, ClaimStatuses) {
			errs = append(errs, fmt.Errorf("status %q is not one of %v", a.Status, ClaimStatuses))
		}
	}
	if strings.TrimSpace(a.Text) == "" {
		errs = append(errs, errors.New("text is empty"))
	}
	if !oneOf(a.Provenance.Extraction, Extractions) {
		errs = append(errs, fmt.Errorf("provenance.extraction %q is not one of %v", a.Provenance.Extraction, Extractions))
	}
	if !actorRE.MatchString(a.Provenance.AssertedBy) || !actorRE.MatchString(a.Provenance.RecordedBy) {
		errs = append(errs, errors.New("provenance.assertedBy and recordedBy must be human[:name] or agent[:name]"))
	}
	errs = append(errs, a.Recorded.validate()...)
	return errors.Join(errs...)
}

// Reframing records that two questions are related, typically that a
// question once taken as given turned out to be one answer to a broader one.
// Neither question nor any decision changes.
type Reframing struct {
	ID       string   `json:"id" yaml:"id"`
	From     string   `json:"from" yaml:"from"`
	To       string   `json:"to" yaml:"to"`
	Relation string   `json:"relation" yaml:"relation"` // broader: To is broader than From | narrower | related
	Reason   string   `json:"reason" yaml:"reason"`
	Recorded Recorded `json:"recorded" yaml:"recorded"`
}

var ReframingRelations = []string{"broader", "narrower", "related"}

func (r *Reframing) Validate() error {
	var errs []error
	errs = append(errs, checkID(r.ID, KindReframing, "id"), checkID(r.From, KindQuestion, "from"), checkID(r.To, KindQuestion, "to"))
	if r.From == r.To {
		errs = append(errs, errors.New("from and to are the same question"))
	}
	if !oneOf(r.Relation, ReframingRelations) {
		errs = append(errs, fmt.Errorf("relation %q is not one of %v", r.Relation, ReframingRelations))
	}
	if strings.TrimSpace(r.Reason) == "" {
		errs = append(errs, errors.New("reason is empty"))
	}
	errs = append(errs, r.Recorded.validate()...)
	return errors.Join(errs...)
}

func checkID(id string, want Kind, field string) error {
	if k, ok := ParseID(id); !ok || k != want {
		return fmt.Errorf("%s %q is not a %c- id", field, id, want)
	}
	return nil
}
