package corpus

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/plain"
)

// Lifecycle of a decision, derived from the records that refer to it.
const (
	Current    = "current"
	Superseded = "superseded"
	Withdrawn  = "withdrawn"
)

// Severity of a diagnostic. Errors are inconsistencies that validate
// rejects; warnings are reasons to look at a decision again.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Diagnostic is one problem found in the corpus. Every query and hook sees
// the same diagnostics: loading a corpus and checking it are one step.
type Diagnostic struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	// Subjects are the records the problem concerns, in ID order. A
	// decision's explanation shows every diagnostic it is a subject of.
	Subjects []string `json:"subjects"`
	Message  string   `json:"message" render:"text"`
	// Path is the file the problem is reported at. It is not part of the
	// JSON form, so content hashes do not depend on where the repository is.
	Path string `json:"-"`
	// Violations identify the broken invariants, independently of how the
	// message words them: a rule and the records it binds, such as
	// "competing-answers Q-…". The size of a violation is the number of
	// subjects; see Grows.
	Violations []string `json:"-"`
	// kind is, for an unreadable file, the kind of record it should hold,
	// and cause why it could not be read.
	kind  decision.Kind
	cause error
}

// violationSizes maps each violation of ds to its largest size.
func violationSizes(ds []Diagnostic) map[string]int {
	out := map[string]int{}
	for _, d := range ds {
		for _, v := range d.Violations {
			out[v] = max(out[v], len(d.Subjects))
		}
	}
	return out
}

// Grows reports whether d is a violation that before does not have, or one
// that now binds more records than it did: a third current answer to a
// question that already had two grows the violation, and a repair that
// leaves two of three does not.
func (d Diagnostic) Grows(before map[string]int) bool {
	if len(d.Violations) == 0 {
		return true
	}
	for _, v := range d.Violations {
		if n, ok := before[v]; !ok || len(d.Subjects) > n {
			return true
		}
	}
	return false
}

// ViolationSizes maps every violation in the corpus to its size, for
// comparison with Grows.
func (c *Corpus) ViolationSizes() map[string]int { return violationSizes(c.Diagnostics) }

func key(parts ...string) string { return strings.Join(parts, " ") }

// Status is the derived lifecycle of one decision.
type Status struct {
	Lifecycle string `json:"lifecycle"`
	// Force is the force the decision binds with, raises included (Force).
	Force decision.Force `json:"force"`
	// RaisedBy names the annotations that raise it above its recorded force.
	RaisedBy     []string `json:"raisedBy,omitempty"`
	SupersededBy []string `json:"supersededBy,omitempty"`
	WithdrawnBy  []string `json:"withdrawnBy,omitempty"`
}

// ClaimAssessment is a later verdict on a claim, from an annotation.
type ClaimAssessment struct {
	Annotation string `json:"annotation"`
	Status     string `json:"status"`
}

// project derives lifecycles and diagnostics from the loaded records. The
// result depends only on record contents.
func (c *Corpus) project() {
	c.withdrawnBy = map[string][]string{}
	c.annotationsOf = map[string][]string{}
	c.raisedBy = map[string][]string{}
	c.assessed = map[[2]string][]ClaimAssessment{}
	c.supersededBy = map[string][]string{}
	c.lifecycle = map[string]string{}
	c.successors = map[string][]string{}
	c.Diagnostics = append([]Diagnostic{}, c.loadProblems...)

	for _, id := range sortedIDs(c.Withdrawals) {
		w := c.Withdrawals[id]
		c.withdrawnBy[w.Decision] = append(c.withdrawnBy[w.Decision], id)
	}
	for _, id := range sortedIDs(c.Annotations) {
		a := c.Annotations[id]
		c.annotationsOf[a.Target.Decision] = append(c.annotationsOf[a.Target.Decision], id)
		if a.Force != "" {
			c.raisedBy[a.Target.Decision] = append(c.raisedBy[a.Target.Decision], id)
		}
		if a.Target.Claim != "" && a.Status != "" {
			k := [2]string{a.Target.Decision, a.Target.Claim}
			c.assessed[k] = append(c.assessed[k], ClaimAssessment{Annotation: id, Status: a.Status})
		}
	}
	c.answersOf = map[string][]string{}
	for _, id := range sortedIDs(c.Decisions) {
		if q := c.Decisions[id].Question; q != "" {
			c.answersOf[q] = append(c.answersOf[q], id)
		}
	}
	c.reframingsOf = map[string][]string{}
	for _, id := range sortedIDs(c.Reframings) {
		r := c.Reframings[id]
		c.reframingsOf[r.From] = append(c.reframingsOf[r.From], id)
		if r.To != r.From {
			c.reframingsOf[r.To] = append(c.reframingsOf[r.To], id)
		}
	}
	c.projectSupersession()
	for _, id := range sortedIDs(c.Decisions) {
		switch {
		case len(c.withdrawnBy[id]) > 0:
			c.lifecycle[id] = Withdrawn
		case len(c.supersededBy[id]) > 0:
			c.lifecycle[id] = Superseded
		default:
			c.lifecycle[id] = Current
		}
	}
	c.checkReferences()
	c.checkForks()
	c.checkCompetingAnswers()
	c.checkRelations()
	c.checkDerivationCycles()
	c.checkQuestionHierarchy()
	c.checkClaims()
	c.checkCurrent()

	sort.SliceStable(c.Diagnostics, func(i, j int) bool {
		a, b := c.Diagnostics[i], c.Diagnostics[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Message < b.Message
	})
	c.diagnosticsOf = map[string][]int{}
	for i, d := range c.Diagnostics {
		for _, s := range d.Subjects {
			c.diagnosticsOf[s] = append(c.diagnosticsOf[s], i)
		}
	}
}

// report adds a diagnostic. violations identify what is broken; see Diagnostic.
func (c *Corpus) report(sev, code, path string, subjects, violations []string, format string, a ...any) {
	subjects = slices.Clone(subjects)
	sort.Strings(subjects)
	subjects = slices.Compact(subjects)
	c.Diagnostics = append(c.Diagnostics, Diagnostic{Severity: sev, Code: code, Path: path, Subjects: subjects,
		Violations: violations, Message: fmt.Sprintf(format, a...)})
}

// projectSupersession derives which decisions are superseded. Decisions that
// supersede each other in a cycle are reported, and none of them counts as
// superseded by another member of the same cycle: an inconsistent history
// must not make decisions silently disappear from what applies to code.
func (c *Corpus) projectSupersession() {
	ids := sortedIDs(c.Decisions)
	scc := stronglyConnected(ids, func(id string) []string {
		var out []string
		for _, old := range c.Decisions[id].Supersedes {
			if c.Decisions[old] != nil {
				out = append(out, old)
			}
		}
		return out
	})
	members := map[int][]string{}
	for _, id := range ids {
		members[scc[id]] = append(members[scc[id]], id)
	}
	for _, id := range ids {
		for _, old := range c.Decisions[id].Supersedes {
			if c.Decisions[old] != nil && scc[old] != scc[id] {
				c.supersededBy[old] = append(c.supersededBy[old], id)
			}
		}
	}
	for _, id := range ids {
		if m := members[scc[id]]; len(m) > 1 && m[0] == id {
			c.report(SeverityError, "supersedes-cycle", c.RecordPath(id), m, []string{key("supersedes-cycle", key(m...))},
				"%s supersede one another in a cycle; none of them is treated as superseded by the others. Record one decision that supersedes them all", idList(m))
		}
	}
}

// stronglyConnected numbers the strongly connected components of a graph
// (Tarjan's algorithm). Nodes and edges are visited in a fixed order.
func stronglyConnected(nodes []string, next func(string) []string) map[string]int {
	index, low, comp := map[string]int{}, map[string]int{}, map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	n, nc := 0, 0
	var visit func(string)
	visit = func(v string) {
		index[v], low[v] = n, n
		n++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range next(v) {
			if _, seen := index[w]; !seen {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp[w] = nc
				if w == v {
					break
				}
			}
			nc++
		}
	}
	for _, v := range nodes {
		if _, seen := index[v]; !seen {
			visit(v)
		}
	}
	return comp
}

// checkCurrent reports what keeps a current decision from working as its
// author meant. A scope that names files under .chroniclr/, which no scope
// covers, is never told where it was meant to be. A statement that takes
// more than decision.MaxStatement as shown (plain.Text), which is what
// has to fit, does not fit the summary an edit requires: the summary shows
// it whole anyway, beyond its budget. Both are found where
// records are read, not refused there, since a published record cannot
// change; superseding it fixes both, and a new record cannot add either.
func (c *Corpus) checkCurrent() {
	for _, id := range sortedIDs(c.Decisions) {
		if c.lifecycle[id] != Current {
			continue
		}
		if n := len(plain.Text(c.Decisions[id].Statement)); n > decision.MaxStatement {
			c.report(SeverityError, "statement-too-long", c.RecordPath(id), []string{id}, []string{key("statement-too-long", id)},
				"%s's statement takes %d bytes as shown, more than %d: an edit requires reading it whole; supersede it with a statement that says only what was decided, and the rest in rationale or context", id, n, decision.MaxStatement)
		}
		for _, p := range c.Decisions[id].Scope.Include {
			if InCorpusDir(p) {
				c.report(SeverityError, "scope-in-corpus", c.RecordPath(id), []string{id}, []string{key("scope-in-corpus", id, p)},
					"%s's scope includes %s, but files under %s/ are in no scope; supersede it with a scope that names the code it is about", id, p, DirName)
			}
		}
		if c.Force(id).MustExplain() && c.Decisions[id].Question == "" {
			c.report(SeverityError, "binding-without-question", c.RecordPath(id), []string{id}, []string{key("binding-without-question", id)},
				"%s is %s but answers no question; a binding decision names the question it answers", id, c.Force(id))
		}
		c.checkRaisesKept(id)
	}
}

// checkRaisesKept reports a current decision weaker than a decision it
// replaces, directly or through others, whose force an annotation raised.
// A successor takes its predecessors' force when it is written; a raise
// recorded on another branch, or after the successor was written, would
// otherwise be lost without a word.
func (c *Corpus) checkRaisesKept(id string) {
	seen := map[string]bool{}
	stack := slices.Clone(c.Decisions[id].Supersedes)
	for len(stack) > 0 {
		old := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[old] || c.Decisions[old] == nil {
			continue
		}
		seen[old] = true
		if len(c.RaisedBy(old)) > 0 && c.Force(old).Stronger(c.Force(id)) {
			c.report(SeverityWarning, "raise-lost", c.RecordPath(id), []string{id, old}, []string{key("raise-lost", id, old)},
				"%s is %s, weaker than %s, which it replaces and which annotations raised to %s; raise %s with an annotation if what was built on %s still stands", id, c.Force(id), old, c.Force(old), id, old)
		}
		stack = append(stack, c.Decisions[old].Supersedes...)
	}
}

func (c *Corpus) checkReferences() {
	for _, id := range sortedIDs(c.Decisions) {
		d, p := c.Decisions[id], c.RecordPath(id)
		if d.Question != "" && c.Questions[d.Question] == nil {
			c.report(SeverityError, "missing-reference", p, []string{id}, []string{key("missing-reference", id, "question", d.Question)}, "%s answers question %s, which does not exist", id, d.Question)
		}
		for _, r := range d.Relations {
			if c.Decisions[r.Target] == nil {
				c.report(SeverityError, "missing-reference", p, []string{id}, []string{key("missing-reference", id, r.Type, r.Target)}, "%s %s %s, which does not exist", id, r.Type, r.Target)
			}
		}
		for _, old := range d.Supersedes {
			if c.Decisions[old] == nil {
				c.report(SeverityError, "missing-reference", p, []string{id}, []string{key("missing-reference", id, "supersedes", old)}, "%s supersedes %s, which does not exist", id, old)
			}
		}
	}
	for _, id := range sortedIDs(c.Withdrawals) {
		if w := c.Withdrawals[id]; c.Decisions[w.Decision] == nil {
			c.report(SeverityError, "missing-reference", c.RecordPath(id), []string{id}, []string{key("missing-reference", id, "withdraws", w.Decision)}, "%s withdraws %s, which does not exist", id, w.Decision)
		}
	}
	for _, id := range sortedIDs(c.Annotations) {
		a := c.Annotations[id]
		d := c.Decisions[a.Target.Decision]
		switch {
		case d == nil:
			c.report(SeverityError, "missing-reference", c.RecordPath(id), []string{id}, []string{key("missing-reference", id, "annotates", a.Target.Decision)}, "%s annotates %s, which does not exist", id, a.Target.Decision)
		case a.Target.Claim != "" && d.Claim(a.Target.Claim) == nil:
			c.report(SeverityError, "missing-reference", c.RecordPath(id), []string{id, d.ID}, []string{key("missing-reference", id, "annotates", d.ID, a.Target.Claim)}, "%s annotates claim %s, which %s does not have", id, a.Target.Claim, d.ID)
		}
	}
	for _, id := range sortedIDs(c.Reframings) {
		r := c.Reframings[id]
		for _, q := range []string{r.From, r.To} {
			if c.Questions[q] == nil {
				c.report(SeverityError, "missing-reference", c.RecordPath(id), []string{id}, []string{key("missing-reference", id, "reframes", q)}, "%s refers to question %s, which does not exist", id, q)
			}
		}
	}
}

// CurrentSuccessors returns the current decisions that replace id, directly
// or through later decisions, in ID order. Branches that end in a
// withdrawal contribute nothing.
//
// Supersession between decisions in a cycle does not count (see
// projectSupersession), so supersededBy is acyclic and the result for each
// decision is computed once and reused: a long history costs linear time.
func (c *Corpus) CurrentSuccessors(id string) []string {
	if out, ok := c.successors[id]; ok {
		return out
	}
	set := map[string]bool{}
	for _, s := range c.supersededBy[id] {
		if c.lifecycle[s] == Current {
			set[s] = true
		}
		for _, t := range c.CurrentSuccessors(s) {
			set[t] = true
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	c.successors[id] = out
	return out
}

// checkForks reports lineages that end in more than one current decision:
// parallel work replaced the same decision differently. Each replaced
// decision with several current successors is one violation, so merging
// some of the branches shrinks it.
func (c *Corpus) checkForks() {
	byEnds := map[string][]string{} // successor set -> replaced decisions
	var order []string
	for _, id := range sortedIDs(c.Decisions) {
		if len(c.supersededBy[id]) == 0 {
			continue
		}
		succ := c.CurrentSuccessors(id)
		if len(succ) < 2 {
			continue
		}
		k := key(succ...)
		if _, ok := byEnds[k]; !ok {
			order = append(order, k)
		}
		byEnds[k] = append(byEnds[k], id)
	}
	for _, k := range order {
		replaced := byEnds[k]
		succ := strings.Split(k, " ")
		var vs []string
		for _, r := range replaced {
			vs = append(vs, key("fork", r))
		}
		c.report(SeverityError, "fork", c.RecordPath(replaced[0]), succ, vs,
			"%s are all current and all replace %s, directly or through later decisions. Record one decision that supersedes them", idList(succ), replaced[0])
	}
}

func (c *Corpus) checkCompetingAnswers() {
	for _, q := range sortedIDs(c.Questions) {
		if cur := c.CurrentFor(q); len(cur) > 1 {
			c.report(SeverityError, "competing-answers", c.RecordPath(q), cur, []string{key("competing-answers", q)},
				"%s are all current answers to question %s. Supersede them with one decision", idList(cur), q)
		}
	}
}

// checkRelations reports current decisions whose relations no longer hold.
func (c *Corpus) checkRelations() {
	reported := map[string]bool{}
	for _, id := range sortedIDs(c.Decisions) {
		if c.lifecycle[id] != Current {
			continue
		}
		for _, r := range c.Decisions[id].Relations {
			t := c.Decisions[r.Target]
			if t == nil {
				continue
			}
			tl := c.lifecycle[t.ID]
			switch {
			case r.Type == "conflicts_with" && tl == Current:
				pair := []string{id, t.ID}
				sort.Strings(pair)
				if k := strings.Join(pair, ","); !reported[k] {
					reported[k] = true
					c.report(SeverityError, "conflict", c.RecordPath(id), pair, []string{key("conflict", pair[0], pair[1])}, "%s and %s are both current but conflict with each other", pair[0], pair[1])
				}
			case r.Type == "requires" && tl != Current:
				c.report(SeverityWarning, "requirement-lapsed", c.RecordPath(id), []string{id}, []string{key("requirement-lapsed", id, t.ID)},
					"%s requires %s, which is %s; %s may no longer hold", id, t.ID, c.describe(t.ID), id)
			case (r.Type == "based_on" || r.Type == "refines") && tl != Current:
				c.report(SeverityWarning, "foundation-changed", c.RecordPath(id), []string{id}, []string{key("foundation-changed", id, t.ID)},
					"%s is %s %s, which is %s", id, strings.ReplaceAll(r.Type, "_", " "), t.ID, c.describe(t.ID))
			}
		}
	}
}

func (c *Corpus) describe(id string) string {
	switch c.lifecycle[id] {
	case Withdrawn:
		return "withdrawn (" + strings.Join(c.withdrawnBy[id], ", ") + ")"
	case Superseded:
		return "superseded by " + strings.Join(c.supersededBy[id], ", ")
	}
	return c.lifecycle[id]
}

// checkDerivationCycles reports cycles through based_on and refines, which
// together must form a DAG.
func (c *Corpus) checkDerivationCycles() {
	ids := sortedIDs(c.Decisions)
	scc := stronglyConnected(ids, func(id string) []string {
		var out []string
		for _, r := range c.Decisions[id].Relations {
			if (r.Type == "based_on" || r.Type == "refines") && c.Decisions[r.Target] != nil {
				out = append(out, r.Target)
			}
		}
		return out
	})
	members := map[int][]string{}
	for _, id := range ids {
		members[scc[id]] = append(members[scc[id]], id)
	}
	for _, id := range ids {
		if m := members[scc[id]]; len(m) > 1 && m[0] == id {
			c.report(SeverityError, "derivation-cycle", c.RecordPath(id), m, []string{key("derivation-cycle", key(m...))}, "%s are based on or refine one another in a cycle", idList(m))
		}
	}
}

// checkQuestionHierarchy reports cycles in the broader/narrower hierarchy.
func (c *Corpus) checkQuestionHierarchy() {
	ids := sortedIDs(c.Questions)
	scc := stronglyConnected(ids, c.parentsOf)
	members := map[int][]string{}
	for _, id := range ids {
		members[scc[id]] = append(members[scc[id]], id)
	}
	for _, id := range ids {
		if m := members[scc[id]]; len(m) > 1 && m[0] == id {
			c.report(SeverityError, "question-cycle", c.RecordPath(id), m, []string{key("question-cycle", key(m...))}, "questions %s are each broader than another in a cycle", idList(m))
		}
	}
}

func (c *Corpus) checkClaims() {
	for _, id := range sortedIDs(c.Decisions) {
		for _, cl := range c.Decisions[id].Claims {
			v := c.Verdicts(id, cl)
			switch {
			case v.Conflicting():
				c.report(SeverityWarning, "claim-conflict", c.RecordPath(id), []string{id}, []string{key("claim-conflict", id, cl.ID)}, "claim %s of %s has conflicting verdicts (confirmed and refuted)", cl.ID, id)
			case v.Has("refuted"):
				c.report(SeverityWarning, "claim-refuted", c.RecordPath(id), []string{id}, []string{key("claim-refuted", id, cl.ID)}, "claim %s of %s has been refuted; the decision may need reconsideration", cl.ID, id)
			}
		}
	}
}

// Status returns the derived lifecycle of decision id.
func (c *Corpus) Status(id string) Status {
	var raised []string
	for _, a := range c.RaisedBy(id) {
		raised = append(raised, a.ID)
	}
	return Status{Lifecycle: c.lifecycle[id], Force: c.Force(id), RaisedBy: raised, SupersededBy: c.supersededBy[id], WithdrawnBy: c.withdrawnBy[id]}
}

// DiagnosticsOf returns the diagnostics that concern record id.
func (c *Corpus) DiagnosticsOf(id string) []Diagnostic { return c.DiagnosticsFor(id) }

// DiagnosticsFor returns the diagnostics that concern any of ids, each once,
// in corpus order. A query passes every record its result was built from.
func (c *Corpus) DiagnosticsFor(ids ...string) []Diagnostic {
	var idx []int
	for _, id := range ids {
		idx = append(idx, c.diagnosticsOf[id]...)
	}
	sort.Ints(idx)
	idx = slices.Compact(idx)
	out := make([]Diagnostic, 0, len(idx))
	for _, i := range idx {
		out = append(out, c.Diagnostics[i])
	}
	return out
}

// Unreadable returns the files of the given kinds that could not be read.
// A query that depends on records of those kinds cannot be sure its answer
// is complete while any exist.
func (c *Corpus) Unreadable(kinds ...decision.Kind) []Diagnostic {
	var out []Diagnostic
	for _, d := range c.loadProblems {
		if slices.Contains(kinds, d.kind) {
			out = append(out, d)
		}
	}
	return out
}

// Errors returns the diagnostics of error severity.
func (c *Corpus) Errors() []Diagnostic {
	var out []Diagnostic
	for _, d := range c.Diagnostics {
		if d.Severity == SeverityError {
			out = append(out, d)
		}
	}
	return out
}

// Verdicts collects what is known about a claim's truth: its status when the
// decision was recorded and every later verdict. Verdicts are never ordered
// by recency; disagreement is reported as such.
type Verdicts struct {
	Recorded    string            `json:"recorded"`
	Assessments []ClaimAssessment `json:"assessments,omitempty"`
	// Statuses lists the settled verdicts present (confirmed, refuted, in
	// that order), or just "unverified" when nothing settles the claim.
	Statuses []string `json:"statuses"`
}

// Has reports whether status is among the verdicts.
func (v Verdicts) Has(status string) bool { return slices.Contains(v.Statuses, status) }

// Conflicting reports whether the claim was both confirmed and refuted.
func (v Verdicts) Conflicting() bool { return v.Has("confirmed") && v.Has("refuted") }

// Verdicts returns the verdicts on one claim of a decision.
func (c *Corpus) Verdicts(decisionID string, cl decision.Claim) Verdicts {
	v := Verdicts{Recorded: cl.Status, Assessments: c.Assessments(decisionID, cl.ID)}
	seen := map[string]bool{cl.Status: true}
	for _, a := range v.Assessments {
		seen[a.Status] = true
	}
	for _, s := range []string{"confirmed", "refuted"} {
		if seen[s] {
			v.Statuses = append(v.Statuses, s)
		}
	}
	if len(v.Statuses) == 0 {
		v.Statuses = []string{"unverified"}
	}
	return v
}

// Assessments returns the later verdicts on one claim of a decision, in ID order.
func (c *Corpus) Assessments(decisionID, claimID string) []ClaimAssessment {
	return c.assessed[[2]string{decisionID, claimID}]
}

// AnnotationsOf returns every annotation on a decision, in ID order.
func (c *Corpus) AnnotationsOf(decisionID string) []*decision.Annotation {
	var out []*decision.Annotation
	for _, aid := range c.annotationsOf[decisionID] {
		out = append(out, c.Annotations[aid])
	}
	return out
}

// Force is the force a decision binds later work with: the strongest of
// the force it was recorded with and the forces annotations raise it to.
// It is derived like the lifecycle, so the record keeps its own force, and
// it does not depend on the order of the annotations. Every reader of a
// decision's force asks here; the stored field is the recorded force.
func (c *Corpus) Force(id string) decision.Force {
	d := c.Decisions[id]
	if d == nil {
		return ""
	}
	f := d.RecordedForce
	for _, aid := range c.raisedBy[id] {
		if g := c.Annotations[aid].Force; g.Stronger(f) {
			f = g
		}
	}
	return f
}

// RaisedBy returns the annotations that raise a decision's force above the
// force it was recorded with, in ID order.
func (c *Corpus) RaisedBy(id string) []*decision.Annotation {
	var out []*decision.Annotation
	if d := c.Decisions[id]; d != nil {
		for _, aid := range c.raisedBy[id] {
			if a := c.Annotations[aid]; a.Force.Stronger(d.RecordedForce) {
				out = append(out, a)
			}
		}
	}
	return out
}

// WithdrawalsOf returns the withdrawals of a decision, in ID order.
func (c *Corpus) WithdrawalsOf(decisionID string) []*decision.Withdrawal {
	var out []*decision.Withdrawal
	for _, id := range c.withdrawnBy[decisionID] {
		out = append(out, c.Withdrawals[id])
	}
	return out
}

// CurrentFor returns the current decisions answering question q, in ID order.
func (c *Corpus) CurrentFor(q string) []string {
	var out []string
	for _, id := range c.answersOf[q] {
		if c.lifecycle[id] == Current {
			out = append(out, id)
		}
	}
	return out
}

// RecordPath returns where the record with id is stored.
func (c *Corpus) RecordPath(id string) string {
	k, _ := decision.ParseID(id)
	return filepath.Join(c.Root, DirName, KindDir(k), id+".yaml")
}

func sortedIDs[V any](m map[string]V) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// maxNamed is the most records a diagnostic message names. Subjects keeps
// them all; the message stays one readable line however many there are.
const maxNamed = 10

// idList names ids for a message, at most maxNamed of them.
func idList(ids []string) string {
	if len(ids) <= maxNamed {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(ids[:maxNamed], ", "), len(ids)-maxNamed)
}
