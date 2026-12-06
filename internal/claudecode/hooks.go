package claudecode

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/worktree"
)

var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// sessionsKept is how long the state of an inactive session is kept.
const sessionsKept = 30 * 24 * time.Hour

// maxListed is the most decisions or problems one list in a notice names;
// the rest are counted, with the command that lists them.
const maxListed = 10

// Handle processes one hook event read from in and writes the hook output to out.
// The returned error is for diagnostics only; callers must still exit 0.
func Handle(in io.Reader, out io.Writer) error {
	var input Input
	if err := json.NewDecoder(in).Decode(&input); err != nil {
		return fmt.Errorf("read hook input: %w", err)
	}
	// A subagent's events carry its agent ID and the session's ID; what it
	// receives is kept in a context of its own (session.State.Agent).
	if input.SessionID == "" {
		return nil
	}
	h := &handler{input: &input}
	result, err := h.dispatch()
	if err != nil || result == nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

type handler struct {
	input *Input
}

// ctx is the context of the agent the event comes from.
func (h *handler) ctx(s *session.State) *session.Context { return s.Agent(h.input.AgentID) }

func (h *handler) update(create bool, fn func(*session.State) *output) (*output, error) {
	var result *output
	err := session.Update(h.input.SessionID, create, func(s *session.State) error {
		result = fn(s)
		return nil
	})
	return result, err
}

func (h *handler) dispatch() (*output, error) {
	in := h.input
	switch in.HookEventName {
	case "SessionStart":
		return h.sessionStart()
	case "UserPromptSubmit":
		root, err := corpus.FindRoot(in.Cwd)
		return h.update(false, func(s *session.State) *output {
			s.Turn = session.Turn{}
			if err == nil {
				ensureTree(s, root)
			}
			return nil
		})
	case "Stop":
		return h.update(false, h.beforeStop)
	case "SubagentStop":
		return h.update(false, func(s *session.State) *output {
			if in.AgentID != "" {
				s.EndAgent(in.AgentID)
			}
			return nil
		})
	case "PostToolUse":
		switch {
		case in.ToolName == "Bash":
			return h.afterBash()
		case in.ToolName == "Read":
			return h.withFile(h.afterRead)
		case editTools[in.ToolName]:
			return h.withFile(h.afterEdit)
		}
	case "PreToolUse":
		if editTools[in.ToolName] {
			return h.withFile(h.beforeEdit)
		}
	}
	return nil, nil
}

// fileTarget is the file a tool acts on, within the corpus that covers it.
type fileTarget struct {
	corpus *corpus.Corpus
	// rels are the repository-relative forms of the path (see corpus.RelPaths).
	rels []string
	// inv is how the agent reaches this corpus from its working directory.
	inv render.Invocation
}

func (t fileTarget) display() string { return t.rels[0] }

func (t fileTarget) inCorpusDir() bool {
	for _, r := range t.rels {
		if corpus.InCorpusDir(r) {
			return true
		}
	}
	return false
}

// withFile finds the corpus that covers the tool's file, from the file's own
// location, and runs fn on it. Files outside every corpus are left alone.
func (h *handler) withFile(fn func(*session.State, fileTarget) *output) (*output, error) {
	path := h.input.filePath()
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(h.input.Cwd, path)
	}
	root, err := corpus.FindRoot(nearestDir(filepath.Dir(path)))
	if err != nil {
		return nil, nil
	}
	if len(corpus.RelPaths(root, path)) == 0 {
		return nil, nil
	}
	c, err := corpus.Load(root)
	if err != nil {
		return nil, err
	}
	t, _ := newTarget(c, h.input.Cwd, path)
	return h.update(true, func(s *session.State) *output {
		h.ctx(s).Forget(c.Root, c.Diagnostics)
		ensureTree(s, c.Root)
		return fn(s, t)
	})
}

// newTarget is the file at path, which is inside the corpus c.
func newTarget(c *corpus.Corpus, cwd, path string) (fileTarget, bool) {
	rels := corpus.RelPaths(c.Root, path)
	if len(rels) == 0 {
		return fileTarget{}, false
	}
	return fileTarget{corpus: c, rels: rels, inv: invocationFor(cwd, c.Root)}, true
}

// ensureTree records the working tree of the corpus at root the first time
// the turn meets it. Outside Git nothing is recorded, and changes made
// other than with the edit tools go unnoticed.
func ensureTree(s *session.State, root string) {
	if s.Turn.Trees[root] != nil {
		return
	}
	if s.Turn.Trees == nil {
		s.Turn.Trees = map[string]*session.Tree{}
	}
	// A tree outside Git is kept empty, so it is not tried again each time.
	snap, _ := worktree.Take(root)
	s.Turn.Trees[root] = &session.Tree{Base: snap, Last: snap}
}

// invocationFor returns how to run chroniclr on the corpus at root from cwd:
// plainly when cwd is inside that repository, else with --root. The hooks
// find the corpus from the file being edited; the commands they suggest
// must reach the same one.
func invocationFor(cwd, root string) render.Invocation {
	r, err := corpus.FindRoot(cwd)
	return render.NewInvocation(cwd, root, err != nil || !sameDir(r, root))
}

func sameDir(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(fa, fb)
}

// nearestDir returns dir or its closest existing ancestor; a file being
// created may sit in directories that do not exist yet.
func nearestDir(dir string) string {
	for {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

func (h *handler) sessionStart() (*output, error) {
	session.Prune(sessionsKept)
	root, err := corpus.FindRoot(h.input.Cwd)
	var c *corpus.Corpus
	if err == nil {
		if c, err = corpus.Load(root); err != nil {
			return nil, err
		}
	}
	return h.update(c != nil, func(s *session.State) *output {
		if h.input.Source == "compact" || h.input.Source == "clear" {
			s.NextEpoch()
		}
		if c == nil {
			return nil
		}
		s.Forget(c.Root, c.Diagnostics)
		inv := render.NewInvocation(h.input.Cwd, root, false)
		current := 0
		var repoWide []string
		for _, id := range sortedDecisionIDs(c) {
			d := c.Decisions[id]
			if c.Status(id).Lifecycle != corpus.Current {
				continue
			}
			current++
			if d.Force == "required" && coversRepository(d.Scope.Include) {
				repoWide = append(repoWide, fmt.Sprintf("- %s %s", d.ID, render.FirstLine(d.Statement)))
			}
		}
		n := newNotice()
		n.add(fmt.Sprintf("This repository records design decisions with Chroniclr (%d in effect). ", current) +
			"When a decision covers code you read or edit you will be told; run `chroniclr explain <ID>` to read why it was made before changing that code. " +
			"When you make a design choice the code will not explain by itself, record it (see the chroniclr skill).")
		n.list("Required decisions that apply to the whole repository:", repoWide, inv.Cmd("resolve", "--path", "<file>"))
		appendProblems(n, &s.Context, c, inv)
		return addContext("SessionStart", n.String())
	})
}

func coversRepository(include []string) bool {
	for _, p := range include {
		if p == "**" || p == "**/*" {
			return true
		}
	}
	return false
}

func sortedDecisionIDs(c *corpus.Corpus) []string {
	ids := make([]string, 0, len(c.Decisions))
	for id := range c.Decisions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// HookBudget is the most bytes of text one hook adds to the agent's
// context. Every item a notice lists is bounded (render.FirstLine), and the
// notice takes items in order of importance while they fit.
const HookBudget = 8 * 1024

// notice is the text of one hook's message. Items are added in order of
// importance and only while they fit in HookBudget. What did not fit was
// not delivered, so callers record only what add and list report: being
// stored is not being told. A list cut short delivers two things, the
// items it shows and a count of the rest with the command that lists
// them; the session keeps them apart (session.Seen, session.Reach).
type notice struct {
	b     strings.Builder
	limit int
}

func newNotice() *notice { return &notice{limit: HookBudget} }

// newNoticeWithin is a notice that leaves room bytes of HookBudget for
// text the caller adds after it.
func newNoticeWithin(room int) *notice { return &notice{limit: HookBudget - room} }

func (n *notice) String() string { return n.b.String() }

func (n *notice) fits(text string) bool { return n.b.Len()+len(text)+1 <= n.limit }

// add appends a paragraph if it fits and reports whether it did.
func (n *notice) add(text string) bool {
	if n.b.Len() > 0 {
		text = "\n" + text
	}
	if !n.fits(text) {
		return false
	}
	n.b.WriteString(text)
	return true
}

// list appends heading and as many of lines as fit, at most maxListed,
// followed by a count of the rest and the command all that lists them. It
// returns how many lines it delivered: lines[:n].
func (n *notice) list(heading string, lines []string, all string) int {
	if len(lines) == 0 {
		return 0
	}
	rest := func(k int) string { return fmt.Sprintf("\n- … and %d more: `%s`", k, all) }
	text := heading
	shown := 0
	for _, l := range lines {
		if shown == maxListed {
			break
		}
		next := text + "\n" + l
		reserve := ""
		if shown+1 < len(lines) {
			reserve = rest(len(lines) - shown - 1)
		}
		if !n.fits("\n" + next + reserve) {
			break
		}
		text, shown = next, shown+1
	}
	if shown == 0 {
		return 0
	}
	if shown < len(lines) {
		text += rest(len(lines) - shown)
	}
	n.add(text)
	return shown
}

// afterEdit notes that this turn changed code in a repository with a corpus.
func (h *handler) afterEdit(s *session.State, t fileTarget) *output {
	if !t.inCorpusDir() {
		markEdited(s, t.corpus.Root)
	}
	return nil
}

func markEdited(s *session.State, root string) {
	s.Turn.Edited = true
	if !slices.Contains(s.Turn.Roots, root) {
		s.Turn.Roots = append(s.Turn.Roots, root)
	}
}

// StopChecklist is returned once per turn in which code was edited.
const StopChecklist = `Before you finish, check whether this turn produced design knowledge that later sessions will need. Chroniclr keeps it; the code alone will not.
- Did you settle a question the code will not explain by itself? Record it with ` + "`chroniclr record`" + ` (and ` + "`chroniclr question record`" + ` for a new question).
- Did you replace or drop a recorded decision, merged or not? Use ` + "`chroniclr supersede <ID>`" + ` or ` + "`chroniclr withdraw <ID>`" + `. A record that was itself written wrong and is not on the default branch is recorded again instead (see the chroniclr skill).
- Did you learn something about an existing decision, such as a claim that turned out true or false? Use ` + "`chroniclr annotate`" + `.
- Did you reject an option worth remembering? Put it in the decision's options with rejectedBecause.
- Did you go ahead on an assumption you have not verified? Record it as a claim with "assumed": true and verifyBy.
If none applies, say so in one line and stop. Do not invent a decision to satisfy this check.`

// beforeStop asks once per turn, and only after code was edited, whether
// anything should be recorded. Code counts as edited when an edit tool
// changed it or when the working tree changed since the turn first met it,
// whoever changed it. Changed files under required reading that nobody
// working in the turn has read are named first. The turn flags, not
// stop_hook_active, make sure it asks at most once: a turn that still ends
// without reading them ends.
func (h *handler) beforeStop(s *session.State) *output {
	t := &s.Turn
	if t.Prompted {
		return nil
	}
	unread := h.changes(s, func(tr *session.Tree) *worktree.Snapshot { return tr.Base }, false, s.ExplainedInTurn)
	if !t.Edited {
		return nil
	}
	t.Prompted = true
	tail := StopChecklist
	for _, root := range t.Roots {
		if inv := invocationFor(h.input.Cwd, root); inv.Rooted() {
			tail += fmt.Sprintf("\nRecords about code in %s belong to its corpus: run the commands as `%s ...`.", root, inv.Cmd())
		}
	}
	n := newNoticeWithin(len(tail) + 1)
	if k := n.list("Chroniclr: files changed in this turn fall under decisions that nobody working in it has read:", changeLines(unread), resolveAll(unread)); k > 0 {
		delivered(&s.Context, pendingOf(unread), k)
		n.add(fmt.Sprintf("Run `%s` for each one as a command of its own, with nothing piped or chained, and check that the changes agree with it; fix what does not, or say why the decision no longer holds. ", inv(unread).Cmd("explain", "<ID>")) +
			"If a change was not made in this turn, say so.")
	}
	reason := n.String()
	if reason != "" {
		reason += "\n"
	}
	return &output{Decision: "block", Reason: reason + tail}
}

type pendingDecision struct {
	query.Match
	hash string
}

// pending resolves the target and returns the decisions covering it, with
// the content hash the agent would receive from explain now.
func pending(t fileTarget) ([]pendingDecision, query.Resolution) {
	if t.inCorpusDir() {
		return nil, query.Resolution{Complete: true}
	}
	res := query.Resolve(t.corpus, t.rels...)
	var out []pendingDecision
	for _, m := range res.Matches {
		e, err := query.Explain(t.corpus, m.Decision.ID)
		if err != nil {
			continue
		}
		out = append(out, pendingDecision{m, e.ContentHash()})
	}
	return out, res
}

func (p pendingDecision) line() string {
	note := ""
	if n := len(p.Diagnostics); n > 0 {
		note = fmt.Sprintf(" (%d problem(s) reported; explain shows them)", n)
	}
	return fmt.Sprintf("- %s [%s] %s%s", p.Decision.ID, p.Decision.Force, render.FirstLine(p.Decision.Statement), note)
}

func (h *handler) afterRead(s *session.State, t fileTarget) *output {
	c := h.ctx(s)
	n := newNotice()
	if tellCovering(n, c, t) {
		n.add(explainHint(t.inv))
	}
	appendProblems(n, c, t.corpus, t.inv)
	if n.b.Len() == 0 {
		return nil
	}
	return addContext("PostToolUse", n.String())
}

// tellCovering lists the decisions covering t that context c has not been
// shown, and the record files that could not be read, and reports whether
// it listed a decision.
func tellCovering(n *notice, c *session.Context, t fileTarget) bool {
	ds, res := pending(t)
	var fresh []pendingDecision
	for _, d := range ds {
		if !c.Notified(d.Decision.ID, d.hash) {
			fresh = append(fresh, d)
		}
	}
	shown := n.list(fmt.Sprintf("Chroniclr: recorded decisions cover %s:", t.display()), lines(fresh), t.inv.Cmd("resolve", "--path", t.inv.Path(t.display())))
	delivered(c, fresh, shown)
	tellUnreadable(n, c, t.corpus.Root, c.Unshown(t.corpus.Root, res.Unreadable), t.inv)
	return shown > 0
}

func explainHint(inv render.Invocation) string {
	return fmt.Sprintf("Run `%s` to see why a decision was made, what was rejected and what would justify revisiting it.", inv.Cmd("explain", "<ID>"))
}

// delivered records what a list of decisions delivered: the first shown
// were shown, the rest were counted. A list that showed nothing delivered
// nothing.
func delivered(s *session.Context, ds []pendingDecision, shown int) {
	if shown == 0 {
		return
	}
	for i, d := range ds {
		if i < shown {
			s.Notify(d.Decision.ID, d.hash)
		} else {
			s.Count(d.Decision.ID, d.hash)
		}
	}
}

// deliveredProblems is delivered for problems of the corpus at root.
func deliveredProblems(s *session.Context, root string, ds []corpus.Diagnostic, shown int) {
	if shown == 0 {
		return
	}
	for i, d := range ds {
		r := session.Counted
		if i < shown {
			r = session.Shown
		}
		s.Reached(root, d, r)
	}
}

func lines(ds []pendingDecision) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.line()
	}
	return out
}

// beforeEdit refuses an edit until the agent has read the summaries of the
// binding decisions that cover the file. Progress is guaranteed: at most
// render.MaxRequired summaries are required for one edit, each at most
// render.SummaryBudget bytes.
//
// Refusing is how the hook stops an edit, not how it tells things. Only two
// conditions stop one: a required summary that has not been read, and a
// corpus that has just become incomplete as far as the agent knows (none
// of its unreadable files has been told), which stops one edit. Anything
// else the agent should know before editing, such as binding decisions
// beyond the required ones or a further unreadable file, goes with the
// edit as context. However many there are, none of it adds a refusal.
func (h *handler) beforeEdit(st *session.State, t fileTarget) *output {
	s := h.ctx(st)
	ds, res := pending(t)
	required, beyond := requiredReading(ds)
	var missing, unknownBeyond []pendingDecision
	for _, d := range required {
		if !s.Explained(d.Decision.ID, d.hash) {
			missing = append(missing, d)
		}
	}
	for _, d := range beyond {
		if !s.Known(d.Decision.ID, d.hash) {
			unknownBeyond = append(unknownBeyond, d)
		}
	}
	all := t.inv.Cmd("resolve", "--path", t.inv.Path(t.display()))
	n := newNotice()
	if len(missing) > 0 {
		var ls []string
		for _, d := range missing {
			l := d.line()
			if s.ReadBefore(d.Decision.ID, d.hash) {
				l += " (changed since you read it)"
			}
			ls = append(ls, l)
		}
		// MaxRequired lines of bounded length always fit.
		k := n.list(fmt.Sprintf("Chroniclr: this edit to %s falls under decisions you have not read in the current context:", t.display()), ls, all)
		delivered(s, missing, k)
		n.add(fmt.Sprintf("Run `%s` for each one as a command of its own, with nothing piped or chained, and read it; then retry the edit. ", t.inv.Cmd("explain", "<ID>")) +
			"You are asked to know these decisions, not to obey them blindly: if you conclude one no longer holds, say so and why.")
	}
	k := n.list(fmt.Sprintf("Chroniclr: %d binding decision(s) beyond the %d you must read before editing also cover %s. They are not required before this edit; read the ones that bear on it:", len(unknownBeyond), render.MaxRequired, t.display()),
		lines(unknownBeyond), all)
	delivered(s, unknownBeyond, k)
	unknown := s.Unknown(t.corpus.Root, res.Unreadable)
	newlyIncomplete := len(unknown) > 0 && len(unknown) == len(res.Unreadable)
	if !tellUnreadable(n, s, t.corpus.Root, unknown, t.inv) {
		newlyIncomplete = false
	}
	switch {
	case len(missing) > 0:
		return deny(n.String())
	case newlyIncomplete:
		n.add("The edit was stopped once so that you know this before making it; retry it to go ahead.")
		return deny(n.String())
	case n.b.Len() > 0:
		return addContext("PreToolUse", n.String()) // the permission decision stays with Claude Code
	}
	return nil
}

// tellUnreadable tells the agent that the decisions listed for a file may
// not be all of them, because of the unreadable files ds, and reports
// whether it told anything.
func tellUnreadable(n *notice, s *session.Context, root string, ds []corpus.Diagnostic, inv render.Invocation) bool {
	var ls []string
	for _, d := range ds {
		ls = append(ls, "- "+render.FirstLine(d.Message))
	}
	k := n.list(fmt.Sprintf("Chroniclr could not read %d decision or withdrawal file(s), so the decisions listed for this file may be incomplete or out of date:", len(ds)), ls, inv.Cmd("validate", "--page", "1"))
	deliveredProblems(s, root, ds, k)
	if k > 0 {
		n.add("Fix or report the file(s) if you can; otherwise keep in mind that a decision may cover this code without being listed.")
	}
	return k > 0
}

// requiredReading splits the binding decisions among ds, which pending
// returned, into those an edit requires reading and the rest.
func requiredReading(ds []pendingDecision) (required, beyond []pendingDecision) {
	for _, d := range ds {
		if d.Decision.Force.MustExplain() {
			required = append(required, d)
		}
	}
	if len(required) > render.MaxRequired {
		required, beyond = required[:render.MaxRequired], required[render.MaxRequired:]
	}
	return required, beyond
}

// ShellChangeHeading opens the notice after a Bash command that changed
// files under required reading the agent has not read.
const ShellChangeHeading = "Chroniclr: files this command changed fall under decisions you have not read in the current context:"

// afterBash counts an explanation as received when the command's output is
// exactly its summary with the receipt. It then tells what the command
// changed under required reading the agent has not read, and the decisions
// covering files the command names, as reading them with Read would.
func (h *handler) afterBash() (*output, error) {
	r, receipt := render.ParseReceipt(h.input.bashStdout())
	root, err := corpus.FindRoot(h.input.Cwd)
	inRepo := err == nil
	return h.update(receipt || inRepo, func(s *session.State) *output {
		c := h.ctx(s)
		if receipt {
			s.ReceiveIn(c, r.DecisionID, r.ContentHash)
		}
		if inRepo {
			ensureTree(s, root) // a tree first met here is compared from now on
		}
		n := newNotice()
		unread := h.changes(s, func(t *session.Tree) *worktree.Snapshot { return t.Last }, true, c.Explained)
		if k := n.list(ShellChangeHeading, changeLines(unread), resolveAll(unread)); k > 0 {
			delivered(c, pendingOf(unread), k)
			n.add(fmt.Sprintf("Run `%s` for each one as a command of its own, with nothing piped or chained, and check that the change agrees with it; fix it if not, or say why the decision no longer holds.", inv(unread).Cmd("explain", "<ID>")))
		}
		hint := render.Invocation{}
		for _, t := range h.namedTargets() {
			if tellCovering(n, c, t) {
				hint = t.inv
			}
		}
		if hint != (render.Invocation{}) {
			n.add(explainHint(hint))
		}
		if n.b.Len() == 0 {
			return nil
		}
		return addContext("PostToolUse", n.String())
	})
}

// appendProblems tells the agent about errors in a corpus it has not been
// shown in this context.
func appendProblems(n *notice, s *session.Context, c *corpus.Corpus, inv render.Invocation) {
	untold := s.Unshown(c.Root, c.Errors())
	var ls []string
	for _, d := range untold {
		ls = append(ls, "- "+render.FirstLine(d.Message))
	}
	k := n.list(fmt.Sprintf("Chroniclr: the decision records have %d problem(s) you have not been shown:", len(untold)), ls, inv.Cmd("validate", "--page", "1"))
	deliveredProblems(s, c.Root, untold, k)
	if k > 0 {
		n.add("Decisions involved say so when explained.")
	}
}
