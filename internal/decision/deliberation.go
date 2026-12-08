package decision

import "fmt"

// Criterion is an axis the options were judged on. Priority records how much
// it weighed at the time, since changing priorities can change the outcome
// even when facts and options stay the same.
type Criterion struct {
	ID       string `json:"id" yaml:"id"`
	Text     string `json:"text" yaml:"text" render:"text"`
	Priority string `json:"priority,omitempty" yaml:"priority,omitempty"` // must | high | medium | low
}

// Option is one answer that was considered.
type Option struct {
	ID              string `json:"id" yaml:"id"`
	Text            string `json:"text" yaml:"text" render:"text"`
	Chosen          bool   `json:"chosen" yaml:"chosen"`
	RejectedBecause string `json:"rejectedBecause,omitempty" yaml:"rejectedBecause,omitempty" render:"text"`
}

// Argument is a reason for (pro) or against (con) an option, optionally
// with respect to a criterion and resting on claims.
type Argument struct {
	Option    string   `json:"option" yaml:"option"`
	Criterion string   `json:"criterion,omitempty" yaml:"criterion,omitempty"`
	Stance    string   `json:"stance" yaml:"stance"` // pro | con
	Text      string   `json:"text" yaml:"text" render:"text"`
	Claims    []string `json:"claims,omitempty" yaml:"claims,omitempty"`
}

// Claim is one statement the decision rests on. It should be atomic: one
// thing that can be checked, confirmed or refuted on its own.
type Claim struct {
	ID         string     `json:"id" yaml:"id"`
	Text       string     `json:"text" yaml:"text" render:"text"`
	Kind       string     `json:"kind" yaml:"kind"`     // fact | assumption | requirement | preference | decision
	Status     string     `json:"status" yaml:"status"` // unverified | confirmed | refuted
	Assumed    bool       `json:"assumed,omitempty" yaml:"assumed,omitempty"`
	Provenance Provenance `json:"provenance" yaml:"provenance"`
	VerifyBy   string     `json:"verifyBy,omitempty" yaml:"verifyBy,omitempty" render:"text"`
}

// Provenance separates who asserted a claim from who wrote it down, and how
// the written text relates to its source.
type Provenance struct {
	Source     string `json:"source,omitempty" yaml:"source,omitempty" render:"text"`
	AssertedBy string `json:"assertedBy" yaml:"assertedBy"`
	RecordedBy string `json:"recordedBy" yaml:"recordedBy"`
	Extraction string `json:"extraction" yaml:"extraction"` // quote | summary | inference | observation
	// Revision pins the version of a source that can change, such as git:<commit>.
	Revision string `json:"revision,omitempty" yaml:"revision,omitempty" render:"text"`
	// Excerpt is the part of the source the claim was taken from, as it read then.
	Excerpt string `json:"excerpt,omitempty" yaml:"excerpt,omitempty" render:"text"`
}

// Consequences expected at the time of the decision.
type Consequences struct {
	Expected          []string `json:"expected,omitempty" yaml:"expected,omitempty" render:"text"`
	AcceptedTradeoffs []string `json:"acceptedTradeoffs,omitempty" yaml:"acceptedTradeoffs,omitempty" render:"text"`
	// Reversal is what undoing the decision later would mean redoing.
	Reversal string `json:"reversal,omitempty" yaml:"reversal,omitempty" render:"text"`
}

// Reconsideration states what would justify revisiting the decision.
type Reconsideration struct {
	Text   string   `json:"text" yaml:"text" render:"text"`
	Claims []string `json:"claims,omitempty" yaml:"claims,omitempty"`
}

// Relation links a decision to another decision.
type Relation struct {
	Type   string `json:"type" yaml:"type"` // based_on | refines | requires | conflicts_with
	Target string `json:"target" yaml:"target"`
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
	unique := func(id, what string) {
		if ids[id] {
			add("duplicate %s id %q", what, id)
		}
		ids[id] = true
	}
	for _, c := range d.Criteria {
		unique(c.ID, "criterion")
	}
	chosen := 0
	for _, o := range d.Options {
		unique(o.ID, "option")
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
		unique(c.ID, "claim")
	}
	for i, a := range d.Arguments {
		if !ids[a.Option] {
			add("argument %d refers to unknown option %q", i+1, a.Option)
		}
		if a.Criterion != "" && !ids[a.Criterion] {
			add("argument %d refers to unknown criterion %q", i+1, a.Criterion)
		}
		for _, c := range a.Claims {
			if !ids[c] {
				add("argument %d refers to unknown claim %q", i+1, c)
			}
		}
	}
	for i, r := range d.ReconsiderWhen {
		for _, c := range r.Claims {
			if !ids[c] {
				add("reconsiderWhen %d refers to unknown claim %q", i+1, c)
			}
		}
	}
	for _, r := range d.Relations {
		if r.Target == d.ID {
			add("decision relates to itself")
		}
	}
	for _, id := range d.Supersedes {
		if id == d.ID {
			add("decision supersedes itself")
		}
	}
	return errs
}
