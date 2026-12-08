package corpus

import (
	"github.com/kawasima/chroniclr/internal/decision"
)

// projectExaminations indexes examinations by source, derives each
// source's heads and checks what examinations refer to. The heads of a
// source are its examinations that no other examination of it names in
// previous; as with supersession, an examination in a cycle does not count
// as taken into account by another member of the cycle, so a cycle leaves
// its members heads and is reported. Recorded times and file order play no
// part.
func (c *Corpus) projectExaminations() {
	c.examinationsOf = map[string][]string{}
	ids := sortedIDs(c.Examinations)
	for _, id := range ids {
		s := c.Examinations[id].Source
		c.examinationsOf[s] = append(c.examinationsOf[s], id)
	}
	// sameSource lists the previous examinations that exist and are of the
	// same source: only those are edges of a source's graph.
	sameSource := func(id string) []string {
		x := c.Examinations[id]
		var out []string
		for _, p := range x.Previous {
			if q := c.Examinations[p]; q != nil && q.Source == x.Source {
				out = append(out, p)
			}
		}
		return out
	}
	scc := stronglyConnected(ids, sameSource)
	members := map[int][]string{}
	for _, id := range ids {
		members[scc[id]] = append(members[scc[id]], id)
	}
	followed := map[string]bool{}
	for _, id := range ids {
		for _, p := range sameSource(id) {
			if scc[p] != scc[id] {
				followed[p] = true
			}
		}
	}
	c.examinationHeads = map[string][]string{}
	for _, s := range sortedIDs(c.examinationsOf) {
		for _, id := range c.examinationsOf[s] {
			if !followed[id] {
				c.examinationHeads[s] = append(c.examinationHeads[s], id)
			}
		}
	}
	for _, id := range ids {
		x, p := c.Examinations[id], c.RecordPath(id)
		for _, prev := range x.Previous {
			q := c.Examinations[prev]
			switch {
			case q == nil:
				c.report(SeverityError, "missing-reference", p, []string{id}, []string{key("missing-reference", id, "previous", prev)}, "%s names %s in previous, which does not exist", id, prev)
			case q.Source != x.Source:
				c.report(SeverityError, "examination-source-mismatch", p, []string{id, prev}, []string{key("examination-source-mismatch", id, prev)}, "%s names %s in previous, which examined another source", id, prev)
			}
		}
		for _, r := range x.Records {
			if !c.known(r) {
				c.report(SeverityError, "missing-reference", p, []string{id}, []string{key("missing-reference", id, "records", r)}, "%s names %s in records, which does not exist", id, r)
			}
		}
		if m := members[scc[id]]; len(m) > 1 && m[0] == id {
			c.report(SeverityError, "examination-cycle", p, m, []string{key("examination-cycle", key(m...))},
				"%s name one another in previous in a cycle; each of them stays a head. Record one examination that names them all", idList(m))
		}
	}
}

// known reports whether a record with id is in the corpus.
func (c *Corpus) known(id string) bool {
	k, _ := decision.ParseID(id)
	switch k {
	case decision.KindQuestion:
		return c.Questions[id] != nil
	case decision.KindDecision:
		return c.Decisions[id] != nil
	case decision.KindWithdrawal:
		return c.Withdrawals[id] != nil
	case decision.KindAnnotation:
		return c.Annotations[id] != nil
	case decision.KindReframing:
		return c.Reframings[id] != nil
	case decision.KindExamination:
		return c.Examinations[id] != nil
	}
	return false
}

// ExaminationHeads returns the heads of source in ID order: its
// examinations that no other examination of it takes into account.
func (c *Corpus) ExaminationHeads(source string) []string {
	return c.examinationHeads[source]
}

// ExaminationsOf returns every examination of source in ID order.
func (c *Corpus) ExaminationsOf(source string) []string {
	return c.examinationsOf[source]
}
