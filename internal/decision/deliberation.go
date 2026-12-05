package decision

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Criterion is an axis the options were judged on. Priority records how much
// it weighed at the time, since changing priorities can change the outcome
// even when facts and options stay the same.
type Criterion struct {
	ID       string `json:"id" yaml:"id"`
	Text     string `json:"text" yaml:"text"`
	Priority string `json:"priority,omitempty" yaml:"priority,omitempty"` // must | high | medium | low
}

// Option is one answer that was considered.
type Option struct {
	ID              string `json:"id" yaml:"id"`
	Text            string `json:"text" yaml:"text"`
	Chosen          bool   `json:"chosen" yaml:"chosen"`
	RejectedBecause string `json:"rejectedBecause,omitempty" yaml:"rejectedBecause,omitempty"`
}

// Argument is a reason for (pro) or against (con) an option, optionally
// with respect to a criterion and resting on claims.
type Argument struct {
	Option    string   `json:"option" yaml:"option"`
	Criterion string   `json:"criterion,omitempty" yaml:"criterion,omitempty"`
	Stance    string   `json:"stance" yaml:"stance"` // pro | con
	Text      string   `json:"text" yaml:"text"`
	Claims    []string `json:"claims,omitempty" yaml:"claims,omitempty"`
}

// Claim is one statement the decision rests on. It should be atomic: one
// thing that can be checked, confirmed or refuted on its own.
type Claim struct {
	ID         string     `json:"id" yaml:"id"`
	Text       string     `json:"text" yaml:"text"`
	Kind       string     `json:"kind" yaml:"kind"`     // fact | assumption | requirement | preference | decision
	Status     string     `json:"status" yaml:"status"` // unverified | confirmed | refuted
	Assumed    bool       `json:"assumed,omitempty" yaml:"assumed,omitempty"`
	Provenance Provenance `json:"provenance" yaml:"provenance"`
	VerifyBy   string     `json:"verifyBy,omitempty" yaml:"verifyBy,omitempty"`
}

// Provenance separates who asserted a claim from who wrote it down, and how
// the written text relates to its source.
type Provenance struct {
	Source     string `json:"source,omitempty" yaml:"source,omitempty"`
	AssertedBy string `json:"assertedBy" yaml:"assertedBy"`
	RecordedBy string `json:"recordedBy" yaml:"recordedBy"`
	Extraction string `json:"extraction" yaml:"extraction"` // quote | summary | inference | observation
}

// Consequences expected at the time of the decision.
type Consequences struct {
	Expected          []string `json:"expected,omitempty" yaml:"expected,omitempty"`
	AcceptedTradeoffs []string `json:"acceptedTradeoffs,omitempty" yaml:"acceptedTradeoffs,omitempty"`
}

// Reconsideration states what would justify revisiting the decision.
type Reconsideration struct {
	Text   string   `json:"text" yaml:"text"`
	Claims []string `json:"claims,omitempty" yaml:"claims,omitempty"`
}

// Relation links a decision to another decision.
type Relation struct {
	Type   string `json:"type" yaml:"type"` // based_on | refines | requires | conflicts_with
	Target string `json:"target" yaml:"target"`
}

var (
	ClaimKinds    = []string{"fact", "assumption", "requirement", "preference", "decision"}
	ClaimStatuses = []string{"unverified", "confirmed", "refuted"}
	Extractions   = []string{"quote", "summary", "inference", "observation"}
	Priorities    = []string{"must", "high", "medium", "low"}
	Stances       = []string{"pro", "con"}
	RelationTypes = []string{"based_on", "refines", "requires", "conflicts_with"}
	criterionIDRE = regexp.MustCompile(`^K[0-9]+$`)
	optionIDRE    = regexp.MustCompile(`^O[0-9]+$`)
	claimIDRE     = regexp.MustCompile(`^C[0-9]+$`)
	actorRE       = regexp.MustCompile(`^(human|agent)(:.+)?$`)
)

func oneOf(v string, allowed []string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// AssignLocalIDs fills empty criterion, option and claim IDs with K1.., O1.., C1..
// following the existing numbering.
func (d *Decision) AssignLocalIDs() {
	next := func(used map[string]bool, prefix string) func() string {
		n := 0
		return func() string {
			for {
				n++
				id := fmt.Sprintf("%s%d", prefix, n)
				if !used[id] {
					used[id] = true
					return id
				}
			}
		}
	}
	used := map[string]bool{}
	for _, c := range d.Criteria {
		used[c.ID] = true
	}
	for _, o := range d.Options {
		used[o.ID] = true
	}
	for _, c := range d.Claims {
		used[c.ID] = true
	}
	nk, no, nc := next(used, "K"), next(used, "O"), next(used, "C")
	for i := range d.Criteria {
		if d.Criteria[i].ID == "" {
			d.Criteria[i].ID = nk()
		}
	}
	for i := range d.Options {
		if d.Options[i].ID == "" {
			d.Options[i].ID = no()
		}
	}
	for i := range d.Claims {
		if d.Claims[i].ID == "" {
			d.Claims[i].ID = nc()
		}
	}
}

// Claim returns the claim with the given local ID.
func (d *Decision) Claim(id string) *Claim {
	for i := range d.Claims {
		if d.Claims[i].ID == id {
			return &d.Claims[i]
		}
	}
	return nil
}

func (d *Decision) validateDeliberation() []error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	ids := map[string]bool{}
	unique := func(id string, re *regexp.Regexp, what string) {
		if !re.MatchString(id) {
			add("%s id %q is malformed", what, id)
		}
		if ids[id] {
			add("duplicate %s id %q", what, id)
		}
		ids[id] = true
	}
	for _, c := range d.Criteria {
		unique(c.ID, criterionIDRE, "criterion")
		if strings.TrimSpace(c.Text) == "" {
			add("criterion %s has no text", c.ID)
		}
		if c.Priority != "" && !oneOf(c.Priority, Priorities) {
			add("criterion %s: priority %q is not one of %v", c.ID, c.Priority, Priorities)
		}
	}
	chosen := 0
	for _, o := range d.Options {
		unique(o.ID, optionIDRE, "option")
		if strings.TrimSpace(o.Text) == "" {
			add("option %s has no text", o.ID)
		}
		if o.Chosen {
			chosen++
			if o.RejectedBecause != "" {
				add("option %s is chosen but has rejectedBecause", o.ID)
			}
		}
	}
	if len(d.Options) > 0 && chosen != 1 {
		add("exactly one option must be chosen, found %d", chosen)
	}
	for _, c := range d.Claims {
		unique(c.ID, claimIDRE, "claim")
		if strings.TrimSpace(c.Text) == "" {
			add("claim %s has no text", c.ID)
		}
		if !oneOf(c.Kind, ClaimKinds) {
			add("claim %s: kind %q is not one of %v", c.ID, c.Kind, ClaimKinds)
		}
		if !oneOf(c.Status, ClaimStatuses) {
			add("claim %s: status %q is not one of %v", c.ID, c.Status, ClaimStatuses)
		}
		if !oneOf(c.Provenance.Extraction, Extractions) {
			add("claim %s: extraction %q is not one of %v", c.ID, c.Provenance.Extraction, Extractions)
		}
		if !actorRE.MatchString(c.Provenance.AssertedBy) {
			add("claim %s: assertedBy %q must be human[:name] or agent[:name]", c.ID, c.Provenance.AssertedBy)
		}
		if !actorRE.MatchString(c.Provenance.RecordedBy) {
			add("claim %s: recordedBy %q must be human[:name] or agent[:name]", c.ID, c.Provenance.RecordedBy)
		}
	}
	has := func(id string, re *regexp.Regexp) bool { return re.MatchString(id) && ids[id] }
	for i, a := range d.Arguments {
		if !has(a.Option, optionIDRE) {
			add("argument %d refers to unknown option %q", i+1, a.Option)
		}
		if a.Criterion != "" && !has(a.Criterion, criterionIDRE) {
			add("argument %d refers to unknown criterion %q", i+1, a.Criterion)
		}
		if !oneOf(a.Stance, Stances) {
			add("argument %d: stance %q is not one of %v", i+1, a.Stance, Stances)
		}
		if strings.TrimSpace(a.Text) == "" {
			add("argument %d has no text", i+1)
		}
		for _, c := range a.Claims {
			if !has(c, claimIDRE) {
				add("argument %d refers to unknown claim %q", i+1, c)
			}
		}
	}
	for i, r := range d.ReconsiderWhen {
		if strings.TrimSpace(r.Text) == "" {
			add("reconsiderWhen %d has no text", i+1)
		}
		for _, c := range r.Claims {
			if !has(c, claimIDRE) {
				add("reconsiderWhen %d refers to unknown claim %q", i+1, c)
			}
		}
	}
	for _, r := range d.Relations {
		if !oneOf(r.Type, RelationTypes) {
			add("relation type %q is not one of %v", r.Type, RelationTypes)
		}
		if k, ok := ParseID(r.Target); !ok || k != KindDecision {
			add("relation target %q is not a decision id", r.Target)
		} else if r.Target == d.ID {
			add("decision relates to itself")
		}
	}
	seen := map[string]bool{}
	for _, id := range d.Supersedes {
		if err := checkID(id, KindDecision, "supersedes"); err != nil {
			errs = append(errs, err)
		} else if id == d.ID {
			add("decision supersedes itself")
		} else if seen[id] {
			add("supersedes lists %s twice", id)
		}
		seen[id] = true
	}
	return errs
}

// ErrNoStatement is returned for a decision without a statement.
var ErrNoStatement = errors.New("statement is empty")
