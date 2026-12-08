package render

import (
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/digest"
	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/query"
)

// An explanation is one list of blocks, each a heading with its entries.
// Every form of it is made from that list: a section prints the blocks
// that belong to it in full, the Markdown document prints all of them, and
// the summary printed by explain, which an agent must read before editing
// under a binding decision, prints what fits in SummaryBudget. A block the
// summary shows in part names its section, which has it whole.

// SummaryBudget is the most bytes the summary printed by explain may have,
// receipt included. A hook asks for at most MaxRequired summaries per edit.
const SummaryBudget = 8 * 1024

// MaxRequired is the most decisions a single edit can require reading.
const MaxRequired = 8

// maxTail is the most bytes the closing pointer to the sections may take.
const maxTail = 1024

// receiptRoom is the most bytes the receipt line and the blank line
// before it take.
const receiptRoom = 256

// Sections names the sections, for `explain --section`.
var Sections = []string{"context", "reconsider", "arguments", "claims", "consequences", "annotations", "related"}

// A block is one heading of an explanation and its entries.
type block struct {
	name    string // how the summary names the block when it leaves it out
	heading string // the text before the entries
	section string // the section that prints the block in full
	entries []entry
}

// An entry is one item of a block: its head, which the summary shows, and
// its detail, which only the full form has. Both end with a line break. A
// core entry is what an edit requires knowing of the decision: its
// statement, its force with what that asks, and its lifecycle. The summary
// always shows it, whatever else is long, and decision.MaxStatement keeps
// it within the summary's budget.
type entry struct {
	head, detail string
	core         bool
}

func titled(name, section string, entries ...entry) block {
	return block{name: name, heading: "\n## " + name + "\n\n", section: section, entries: entries}
}

func (k block) full() string {
	var b strings.Builder
	b.WriteString(k.heading)
	for _, en := range k.entries {
		b.WriteString(en.head + en.detail)
	}
	return b.String()
}

// shown is the digest of what explain shows of an explanation: every block
// in full, as rendered for the reader. The summary and the sections are
// cut from these blocks, so it names what each of them is part of, and it
// changes whenever any of them would, whatever the cause: a record about
// the decision, a record file that became readable or unreadable, or the
// directory the reader asks from. It is not the receipt's content hash,
// which names what was recorded about the decision and decides what must
// be read again before an edit.
//
// Each block is hashed as its section and its text, as fields: a section
// is the blocks of its name, so text that would read the same
// concatenated but falls in other sections, or across other block
// boundaries, is another explanation.
func shown(ks []block) string {
	fields := make([]string, 0, 2*len(ks))
	for _, k := range ks {
		fields = append(fields, k.section, k.full())
	}
	sum := digest.Fields(fields...)
	return hex.EncodeToString(sum[:8])
}

// written is the block in full, or nothing if it has no entries.
func (k block) written() string {
	if len(k.entries) == 0 {
		return ""
	}
	return k.full()
}

func (k block) stub() string {
	return fmt.Sprintf("\n%s: left out for space; it is in section %s.\n", k.name, k.section)
}

// note ends a block the summary shows in part.
func (k block) note(dropped int) string {
	if dropped > 0 {
		return fmt.Sprintf("(%d more; they are in section %s.)\n", dropped, k.section)
	}
	return fmt.Sprintf("(Abridged; all of it is in section %s.)\n", k.section)
}

// size is the length of the block in full.
func (k block) size() int {
	n := len(k.heading)
	for _, en := range k.entries {
		n += len(en.head) + len(en.detail)
	}
	return n
}

// abridge renders the block in at most room bytes: whole if it fits,
// otherwise its core entries and the heads of the other entries that fit
// whole, in order, and a note of the rest. Text is never cut: what does not
// fit is left out and named, so a condition is never lost from the end of
// a sentence. A block with no core entry and no head that fits renders the
// stub. Core entries are shown even beyond room.
func (k block) abridge(room int) string {
	if k.size() <= room {
		return k.full()
	}
	used := len(k.heading)
	for _, en := range k.entries {
		if en.core {
			used += len(en.head)
		}
	}
	var heads strings.Builder
	shown := 0
	for _, en := range k.entries {
		fits := used+len(en.head)+len(k.note(len(k.entries)-shown-1)) <= room
		if en.core || fits {
			heads.WriteString(en.head)
			shown++
		}
		if !en.core && fits {
			used += len(en.head)
		}
	}
	if shown == 0 {
		return k.stub()
	}
	if shown == len(k.entries) && k.size() == len(k.heading)+heads.Len() {
		return k.full() // core entries beyond room, and nothing left out
	}
	return k.heading + heads.String() + k.note(len(k.entries)-shown)
}

// fair shares total among demands so that each gets all it asks or an
// equal share of what the others leave, whichever is less (max-min
// fairness). It returns nil when total is negative.
func fair(demands []int, total int) []int {
	if total < 0 {
		return nil
	}
	order := make([]int, len(demands))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return demands[a] - demands[b] })
	share := make([]int, len(demands))
	for j, i := range order {
		share[i] = min(demands[i], total/(len(order)-j))
		total -= share[i]
	}
	return share
}

// ExplainSummary renders the summary of an explanation, ending with its
// receipt. Every block keeps at least its stub, and the rest of the budget
// is shared fairly among the blocks by what each would take whole, so no
// long field crowds out the others.
func ExplainSummary(e *query.Explanation, inv Invocation) string {
	// What is shown takes its shape once, here; the receipt's content hash
	// is of what was recorded (e).
	d := readable(e.Decision)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", d.ID)
	// The sections are asked for with the digest of what this summary was
	// cut from, so that a section cut from something else is refused.
	ks := blocks(readable(e), inv)
	of := shown(ks)
	tail := fmt.Sprintf("\nIn full: `%s`.\n", inv.Cmd("explain", d.ID, "--of", of, "--section")+" <"+strings.Join(Sections, "|")+">")
	if len(tail) > maxTail {
		// A repository path too long to repeat; the agent has it already.
		tail = fmt.Sprintf("\nIn full: run this command again, with the same --root, as `explain %s --of %s --section <%s>`.\n", d.ID, of, strings.Join(Sections, "|"))
	}
	// Every block gets at least the room of its core entries, or of its
	// stub. The rest is shared fairly among
	// the blocks by what each lacks to be whole. A block shown in part may
	// use less than it was given; what it leaves is shared again, until a
	// round shows nothing more.
	out := make([]string, len(ks))
	room := make([]int, len(ks))
	total := SummaryBudget - b.Len() - len(tail) - receiptRoom
	spare := total
	for i, k := range ks {
		// Its least form, or the whole block if that is shorter.
		out[i] = k.abridge(len(k.abridge(0)))
		room[i] = len(out[i])
		spare -= room[i]
	}
	for shown := total - spare; spare > 0; {
		lack := make([]int, len(ks))
		for i, k := range ks {
			lack[i] = max(k.size()-room[i], 0)
		}
		for i, extra := range fair(lack, spare) {
			if extra > 0 {
				out[i] = ks[i].abridge(room[i] + extra)
				room[i] = len(out[i])
			}
		}
		now := 0
		for _, n := range room {
			now += n
		}
		if now <= shown {
			break
		}
		shown, spare = now, total-now
	}
	b.WriteString(strings.Join(out, ""))
	b.WriteString(tail)
	text := b.String()
	r := Receipt{DecisionID: d.ID, ContentHash: e.ContentHash(), PayloadHash: payloadHash(text)}
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + FormatReceipt(r) + "\n"
}

// ExplainSection renders page n of one section of an explanation in full.
//
// A section is cut from the same blocks as its summary, so it is named by
// the same digest of what explain shows (shown): its heading gives it, the
// summary's command for the sections passes it as --of, and so do the
// pages that continue a section. A section asked for with a digest that no
// longer holds is refused and points to the summary, since what was read
// of it changed too.
func ExplainSection(e *query.Explanation, name string, at PageRef, inv Invocation) (string, int, error) {
	e = readable(e)
	d := e.Decision
	if !slices.Contains(Sections, name) {
		return "", 0, fmt.Errorf("unknown section %q; use one of %s", name, strings.Join(Sections, ", "))
	}
	ks := blocks(e, inv)
	of := shown(ks)
	if at.Of != "" && at.Of != of {
		return "", 0, fmt.Errorf("what explain shows of %s changed since you read its summary or an earlier page: records about it were added, a record file became readable or unreadable, or it was asked from another directory. Read the summary again: `%s`", d.ID, inv.Cmd("explain", d.ID))
	}
	var b strings.Builder
	for _, k := range ks {
		if k.section == name {
			b.WriteString(k.full())
		}
	}
	if strings.TrimSpace(b.String()) == "" {
		fmt.Fprintf(&b, "%s records no %s.\n", d.ID, name)
	}
	heading := fmt.Sprintf("# %s (section %s of %s)", d.ID, name, of)
	return pageOf(of, heading, b.String(), at, inv, "explain", d.ID, "--section", name)
}

// Document writes the whole explanation as a stand-alone Markdown document
// for people, in the spirit of an architecture decision record.
func Document(w io.Writer, e *query.Explanation) error {
	e = readable(e)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n", e.Decision.ID, plain.OneLine(e.Decision.Statement))
	for _, k := range blocks(e, DefaultInvocation) {
		b.WriteString(k.full())
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// blocks lays out an explanation, most important first, from e as
// readable shaped it: every form shapes what it shows once, where it starts.
func blocks(e *query.Explanation, inv Invocation) []block {
	d := e.Decision
	var ks []block
	add := func(k block) {
		if len(k.entries) > 0 {
			ks = append(ks, k)
		}
	}
	text := func(name, section, s string) {
		if s != "" {
			add(titled(name, section, entry{head: para(s)}))
		}
	}
	core := func(k block) block {
		for i := range k.entries {
			k.entries[i].core = true
		}
		return k
	}

	add(block{name: "Status", heading: "\n", section: "related", entries: statusEntries(e, inv)})
	if q := e.Question; q != nil {
		en := entry{head: para(q.Text)}
		if q.Background != "" {
			en.detail = "\n" + para(q.Background)
		}
		add(titled("Question "+q.ID, "context", en))
	}
	add(core(titled("Decision", "context", entry{head: para(d.Statement)})))
	text("Rationale", "context", d.Rationale)
	add(reconsiderBlock(d))
	add(criteriaBlock("Criteria", d.Criteria))
	add(list("Options", "arguments", len(d.Options), func(i int) entry { return optionEntry(d.Options[i], d.Arguments) }))
	add(list("Claims", "claims", len(d.Claims), func(i int) entry { return claimEntry(d.Claims[i], e.Verdicts[d.Claims[i].ID]) }))
	var consequences []string
	if cq := d.Consequences; cq != nil {
		consequences = slices.Clone(cq.Expected)
		for _, x := range cq.AcceptedTradeoffs {
			consequences = append(consequences, "Accepted trade-off: "+x)
		}
		if cq.Reversal != "" {
			consequences = append(consequences, "Undoing it means redoing: "+cq.Reversal)
		}
	}
	add(list("Expected consequences", "consequences", len(consequences), func(i int) entry {
		return entry{head: "- " + indent(consequences[i], "  ") + "\n"}
	}))
	add(annotationsBlock(e.Annotations))
	add(list("Reframed questions", "related", len(e.Reframings), func(i int) entry {
		r := e.Reframings[i]
		return entry{head: fmt.Sprintf("- Reframed (%s): %s is %s: %s\n  Reason: %s\n", r.Reframing.ID, r.Other.ID, reframeWord(r, d.Question), indent(r.Other.Text, "  "), indent(r.Reframing.Reason, "  "))}
	}))
	add(list("Related decisions", "related", len(e.Related), func(i int) entry {
		r := e.Related[i]
		return decisionEntry(r.Type, r.Decision, r.Force, r.Lifecycle)
	}))
	text("Context", "context", d.Context)
	return ks
}

// list is a block of n entries.
func list(name, section string, n int, en func(int) entry) block {
	es := make([]entry, n)
	for i := range es {
		es[i] = en(i)
	}
	return titled(name, section, es...)
}

func reconsiderBlock(d *decision.Decision) block {
	return list("Reconsider when", "reconsider", len(d.ReconsiderWhen), func(i int) entry {
		r := d.ReconsiderWhen[i]
		h := "- " + indent(r.Text, "  ")
		if len(r.Claims) > 0 {
			h += " (concerns " + strings.Join(r.Claims, ", ") + ")"
		}
		return entry{head: h + "\n"}
	})
}

func criteriaBlock(name string, cs []decision.Criterion) block {
	return list(name, "arguments", len(cs), func(i int) entry {
		prio := cs[i].Priority
		if prio == "" {
			prio = "unstated"
		}
		return entry{head: fmt.Sprintf("- %s [%s] %s\n", cs[i].ID, prio, indent(cs[i].Text, "  "))}
	})
}

// annotationsBlock lists annotations newest first: when a new annotation is
// what changed, it is shown.
func annotationsBlock(as []*decision.Annotation) block {
	as = slices.Clone(as)
	slices.SortStableFunc(as, func(x, y *decision.Annotation) int { return strings.Compare(y.Recorded.At, x.Recorded.At) })
	k := list("Added after the decision", "annotations", len(as), func(i int) entry {
		a := as[i]
		return entry{
			head:   fmt.Sprintf("- %s on %s: %s\n", a.ID, annotationTarget(a), indent(a.Text, "  ")),
			detail: "  " + provenanceLine(a.Provenance, a.Recorded.At) + "\n" + excerpt(a.Provenance),
		}
	})
	k.heading += "These were not reasons the decision had when it was made. Newest first.\n\n"
	return k
}

// decisionEntry labels another decision by how it relates to this one.
func decisionEntry(typ string, d *decision.Decision, force decision.Force, lifecycle string) entry {
	return entry{head: fmt.Sprintf("- %s %s [%s, %s] %s\n", typ, d.ID, force, lifecycle, plain.OneLine(d.Statement))}
}

// forceLine says the force a decision binds with and what it asks, and,
// when annotations raised it, from what and by which.
func forceLine(d *decision.Decision, st corpus.Status) string {
	raised := ""
	if len(st.RaisedBy) > 0 {
		raised = fmt.Sprintf(", raised from %s by %s", d.RecordedForce, strings.Join(st.RaisedBy, ", "))
	}
	return fmt.Sprintf("Force: %s%s. %s", st.Force, raised, st.Force.Meaning())
}

// statusEntries are how the decision stands: force, scope, lifecycle,
// whether the corpus could be read whole, replacements, withdrawals and
// problems.
func statusEntries(e *query.Explanation, inv Invocation) []entry {
	d := e.Decision
	scope := strings.Join(d.Scope.Include, ", ")
	if len(d.Scope.Exclude) > 0 {
		scope += " (excluding " + strings.Join(d.Scope.Exclude, ", ") + ")"
	}
	// The force and the lifecycle are what an edit requires.
	es := []entry{
		{head: forceLine(d, e.Status) + "\n", core: true},
		{head: "Status: " + string(e.Status.Lifecycle) + "\n", core: true},
	}
	ls := []string{"Scope: " + scope, "Recorded: " + d.Recorded.At + " by " + d.Recorded.By}
	if n := len(e.Unreadable); n > 0 {
		ls = append(ls, incomplete(n, "this explanation", inv))
	}
	for _, s := range e.Successors {
		ls = append(ls, fmt.Sprintf("Superseded by: %s [%s] %s", s.Decision.ID, s.Force, plain.OneLine(s.Decision.Statement)))
	}
	if len(e.InEffect) > 0 && !slices.Equal(e.InEffect, e.Status.SupersededBy) {
		ls = append(ls, "Now in effect instead: "+strings.Join(e.InEffect, ", "))
	}
	for _, w := range e.Withdrawals {
		ls = append(ls, fmt.Sprintf("Withdrawn by: %s on %s by %s\n  Reason: %s", w.ID, w.Recorded.At, w.Recorded.By, indent(w.Reason, "  ")))
	}
	if len(d.Supersedes) > 0 {
		ls = append(ls, "Supersedes: "+strings.Join(d.Supersedes, ", "))
	}
	for _, dg := range e.Diagnostics {
		ls = append(ls, diagnosticLabel(dg)+": "+indent(dg.Message, "  "))
	}
	for _, l := range ls {
		es = append(es, entry{head: l + "\n"})
	}
	return es
}

func optionEntry(o decision.Option, args []decision.Argument) entry {
	state := "rejected"
	if o.Chosen {
		state = "chosen"
	}
	en := entry{head: fmt.Sprintf("- %s (%s) %s\n", o.ID, state, indent(o.Text, "  "))}
	if o.RejectedBecause != "" {
		en.head += "  Rejected because: " + indent(o.RejectedBecause, "  ") + "\n"
	}
	for _, a := range args {
		if a.Option != o.ID {
			continue
		}
		en.detail += "  - " + a.Stance
		if a.Criterion != "" {
			en.detail += " on " + a.Criterion
		}
		en.detail += ": " + indent(a.Text, "    ")
		if len(a.Claims) > 0 {
			en.detail += " (rests on " + strings.Join(a.Claims, ", ") + ")"
		}
		en.detail += "\n"
	}
	return en
}

// claimEntry is a claim with its status, who asserted it and its later
// verdicts as the head, and the rest of its provenance as detail.
func claimEntry(c decision.Claim, v corpus.Verdicts) entry {
	tags := []string{c.Kind, c.Status}
	if c.Assumed {
		tags = append(tags, "assumed")
	}
	tags = append(tags, "asserted by "+c.Provenance.AssertedBy, c.Provenance.Extraction)
	for _, a := range v.Assessments {
		tags = append(tags, "later "+a.Status+" ("+a.Annotation+")")
	}
	en := entry{
		head:   fmt.Sprintf("- %s [%s] %s\n", c.ID, strings.Join(tags, ", "), indent(c.Text, "  ")),
		detail: "  " + provenanceLine(c.Provenance, "") + "\n" + excerpt(c.Provenance),
	}
	if c.VerifyBy != "" {
		en.detail += "  Verify by: " + indent(c.VerifyBy, "  ") + "\n"
	}
	return en
}

// ClaimLine renders one claim with its status and full provenance.
func ClaimLine(c decision.Claim) string {
	en := claimEntry(readable(c), corpus.Verdicts{})
	return en.head + en.detail
}

func provenanceLine(p decision.Provenance, at string) string {
	s := fmt.Sprintf("Asserted by %s, recorded by %s", p.AssertedBy, p.RecordedBy)
	if at != "" {
		s += " at " + at
	}
	s += " (" + p.Extraction
	if p.Source != "" {
		s += " of " + indent(p.Source, "    ")
	}
	if p.Revision != "" {
		s += " at " + indent(p.Revision, "    ")
	}
	return s + ")"
}

func excerpt(p decision.Provenance) string {
	if p.Excerpt == "" {
		return ""
	}
	return "  Excerpt:\n    " + indent(p.Excerpt, "    ") + "\n"
}

func annotationTarget(a *decision.Annotation) string {
	t := "the decision"
	if a.Target.Claim != "" {
		t = "claim " + a.Target.Claim
	}
	if a.Status != "" {
		t += ", marking it " + a.Status
	}
	return t
}

// reframeWord says how the other question relates to the decision's question q.
func reframeWord(r query.ReframedQuestion, q string) string {
	rel := r.Reframing.Relation
	if r.Reframing.From != q { // q is the "to" side: invert
		switch rel {
		case "broader":
			rel = "narrower"
		case "narrower":
			rel = "broader"
		}
	}
	if rel == "related" {
		return "related"
	}
	return rel + " than this question"
}

func diagnosticLabel(d corpus.Diagnostic) string {
	if d.Severity == corpus.SeverityError {
		return "Problem"
	}
	return "Warning"
}

// diagnostics writes corpus problems that concern a decision.
func diagnostics(b *strings.Builder, ds []corpus.Diagnostic) {
	for _, d := range ds {
		fmt.Fprintf(b, "%s: %s\n", diagnosticLabel(d), indent(d.Message, "  "))
	}
}

func incomplete(n int, what string, inv Invocation) string {
	return fmt.Sprintf("Incomplete: %d record file(s) could not be read, so %s may lack a withdrawal, successor, annotation or reframing. `%s` lists them.", n, what, inv.Cmd("validate", "--page", "1"))
}

// incompleteNote says that what follows may lack records that could not be read.
func incompleteNote(b *strings.Builder, n int, what string, inv Invocation) {
	if n > 0 {
		b.WriteString(incomplete(n, what, inv) + "\n")
	}
}

// para is a text as a block of lines ending with a line break.
func para(s string) string { return strings.TrimRight(s, "\n") + "\n" }

func indent(s, prefix string) string {
	return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+prefix)
}
