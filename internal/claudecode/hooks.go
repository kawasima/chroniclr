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
		// It also arrives when a background subagent reports back: work
		// not settled stays (session.Work).
		root, err := findRoot(in.Cwd)
		return h.update(false, func(s *session.State) *output {
			s.Turn = session.Turn{}
			s.Work.Restart()
			if err == nil {
				s.Work.Meet(root)
			}
			for _, r := range s.Work.Roots() {
				s.Work.Meet(r)
			}
			return nil
		})
	case "Stop":
		return h.update(false, h.beforeStop)
	case "SubagentStop":
		// What the subagent changed is observed before its context goes, so
		// that it is the turn's even if the turn already ended.
		return h.update(false, func(s *session.State) *output {
			for _, root := range s.Work.Roots() {
				s.Work.Observe(root) // if it fails, the next observation finds it
			}
			if in.AgentID != "" {
				s.EndAgent(in.AgentID)
			}
			return nil
		})
	case "PostToolUseFailure":
		// A command that failed may still have changed files.
		if shellTools[in.ToolName] {
			return h.afterBash(false)
		}
	case "PostToolUse":
		switch {
		case shellTools[in.ToolName]:
			return h.afterBash(true)
		case in.ToolName == "Read":
			return h.withFile(h.afterRead)
		case editTools[in.ToolName]:
			return h.withFile(h.afterEdit)
		}
	case "PreToolUse":
		switch {
		case shellTools[in.ToolName]:
			return h.beforeBash()
		case editTools[in.ToolName]:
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
	root, err := findRoot(nearestDir(filepath.Dir(path)))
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
		s.Work.Meet(c.Root)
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

// invocationFor returns how to run chroniclr on the corpus at root from cwd:
// plainly when cwd is inside that repository, else with --root. The hooks
// find the corpus from the file being edited; the commands they suggest
// must reach the same one.
func invocationFor(cwd, root string) render.Invocation {
	r, err := corpus.FindRoot(cwd)
	// Paths are shown relative to the working directory, in the spelling
	// roots are kept in (findRoot).
	return render.NewInvocation(corpus.Canonical(cwd), root, err != nil || !sameDir(r, root))
}

// findRoot finds the corpus above start, spelled canonically: everything
// the hooks keep per corpus is keyed by its root, and two paths to one
// repository must not make two of it.
func findRoot(start string) (string, error) {
	root, err := corpus.FindRoot(start)
	if err != nil {
		return "", err
	}
	return corpus.Canonical(root), nil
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
	root, err := findRoot(h.input.Cwd)
	var c *corpus.Corpus
	if err == nil {
		if c, err = corpus.Load(root); err != nil {
			return nil, err
		}
	}
	return h.update(c != nil, func(s *session.State) *output {
		if h.input.Source == "compact" || h.input.Source == "clear" {
			s.NextEpoch(h.input.AgentID)
		}
		if c == nil {
			return nil
		}
		// What is told is told to the context of the agent that starts.
		ctx := h.ctx(s)
		ctx.Forget(c.Root, c.Diagnostics)
		inv := invocationFor(h.input.Cwd, root)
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
		n.list("Required decisions that apply to the whole repository:", repoWide, nil, inv.Cmd("resolve", "--path", "<file>"), "")
		appendProblems(n, ctx, c, inv)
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

// list appends heading, as many of lines as fit (at most maxListed), the
// rest, and trailer: what the reader is to do with the list. The rest is
// reached by all, a command that lists them, or else by their names, as
// many as fit. A list and its trailer arrive together or not at all, so a
// list never arrives without the commands that act on it. It returns how
// many lines it showed and how many items it reached, shown or not:
// lines[:reached]. What it did not reach was not told.
func (n *notice) list(heading string, lines, names []string, all, trailer string) (shown, reached int) {
	if trailer != "" {
		trailer = "\n" + trailer
	}
	rest := func(from, named int) string {
		switch left := len(lines) - from; {
		case left == 0:
			return ""
		case all != "":
			return fmt.Sprintf("\n- … and %d more: `%s`", left, all)
		case named == left:
			return fmt.Sprintf("\n- … and %d more: %s", left, strings.Join(names[from:], ", "))
		case named > 0:
			return fmt.Sprintf("\n- … and %d more, among them: %s", left, strings.Join(names[from:from+named], ", "))
		default:
			return fmt.Sprintf("\n- … and %d more", left)
		}
	}
	text := heading
	for shown < len(lines) && shown < maxListed && n.fits("\n"+text+"\n"+lines[shown]+rest(shown+1, 0)+trailer) {
		text += "\n" + lines[shown]
		shown++
	}
	named := 0
	if all != "" {
		named = len(lines) - shown
	} else {
		for shown+named < len(lines) && n.fits("\n"+text+rest(shown, named+1)+trailer) {
			named++
		}
	}
	if shown+named == 0 || !n.fits("\n"+text+rest(shown, named)+trailer) {
		return 0, 0
	}
	n.add(text + rest(shown, named) + trailer)
	return shown, shown + named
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

// StopChangeHeading heads the changes not settled that fall under required
// reading nobody working on them has read.
const StopChangeHeading = "Chroniclr: files observed to change fall under decisions that nobody working on them has read"

// beforeStop asks once per turn, and only after code was edited, whether
// anything should be recorded. Code counts as edited when an edit tool
// changed it or when a change to it was observed in a working tree, whoever
// made it, even one undone since. Such files under required reading that
// nobody working on them has read are named first. The turn flags, not
// stop_hook_active, make sure it asks at most once: a turn that still ends
// without reading them ends.
//
// The changes this check covered to the end, observed, resolved and told
// in full, are settled (session.Work.Settle). The others stay, and the end
// of the next turn checks them again, as it does changes observed from
// here on by work that outlives the turn.
func (h *handler) beforeStop(s *session.State) *output {
	if s.Turn.Prompted {
		return nil
	}
	w := &s.Work
	var groups []corpusChanges
	observed := map[string]bool{}
	for _, root := range w.Roots() {
		// If it fails, what was observed before is still checked.
		observed[root] = w.Observe(root) == nil
		if rels := w.Changed(root); len(rels) > 0 {
			if g, ok := h.unreadChanges(s, root, rels, s.ExplainedByAnyone, nil); ok {
				groups = append(groups, g)
			}
		}
	}
	reached := map[string]int{}
	var reason string
	if s.Turn.Edited {
		s.Turn.Prompted = true
		// Only the checklist has room kept for it; everything that grows
		// with the work goes through the notice and its budget.
		n := newNoticeWithin(len(StopChecklist) + 1)
		c := &s.Context
		for _, g := range groups {
			reached[g.root] = tellChanges(n, c, StopChangeHeading,
				"Run `%s` for each one as a command of its own, with nothing piped or chained, and check that the changes agree with it; fix what does not, or say why the decision no longer holds. If a change was not made in this turn, say so.", g, len(groups) > 1)
			tellUnreadable(n, c, g.root, c.Unshown(g.root, g.unreadable), g.inv, len(groups) > 1)
		}
		for _, root := range s.Turn.Roots {
			if inv := invocationFor(h.input.Cwd, root); inv.Rooted() {
				n.add(fmt.Sprintf("Records about code in %s belong to its corpus: run the commands as `%s ...`.", root, inv.Cmd()))
			}
		}
		if reason = n.String(); reason != "" {
			reason += "\n"
		}
	}
	var settled []string
	for _, g := range groups {
		if observed[g.root] && g.complete && reached[g.root] == len(g.unread) {
			settled = append(settled, g.root)
		}
	}
	w.Settle(settled)
	if !s.Turn.Prompted {
		return nil
	}
	return &output{Decision: "block", Reason: reason + StopChecklist}
}

type pendingDecision struct {
	query.Match
	hash string
}

// pending resolves the target and returns the decisions covering it, with
// the content hash the agent would receive from explain now. hashes holds
// those already computed in the same corpus, by ID, and gains the others.
func pending(t fileTarget, hashes map[string]string) ([]pendingDecision, query.Resolution) {
	if t.inCorpusDir() {
		return nil, query.Resolution{Complete: true}
	}
	res := query.Resolve(t.corpus, t.rels...)
	var out []pendingDecision
	for _, m := range res.Matches {
		hash, ok := hashes[m.Decision.ID]
		if !ok {
			e, err := query.Explain(t.corpus, m.Decision.ID)
			if err != nil {
				// A decision that covers the file but cannot be explained
				// leaves the resolution incomplete, not empty.
				res.Complete = false
				continue
			}
			hash = e.ContentHash()
			hashes[m.Decision.ID] = hash
		}
		out = append(out, pendingDecision{m, hash})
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
	n := newNotice()
	meetFile(n, s, h.ctx(s), t, explainHint(t.inv))
	if n.b.Len() == 0 {
		return nil
	}
	return addContext("PostToolUse", n.String())
}

// meetFile is what the hooks do when an agent reads a file, with Read or
// through a command: forget the corpus's fixed problems, watch its working
// tree, list the decisions covering the file that context c has not been
// shown and the record files that could not be read, and tell the corpus's
// problems. hint goes with the list of decisions. It reports whether it
// listed a decision.
func meetFile(n *notice, s *session.State, c *session.Context, t fileTarget, hint string) bool {
	c.Forget(t.corpus.Root, t.corpus.Diagnostics)
	s.Work.Meet(t.corpus.Root)
	shown := tellCovering(n, c, t, hint)
	appendProblems(n, c, t.corpus, t.inv)
	return shown
}

// tellCovering lists the decisions covering t that context c has not been
// shown, followed by hint, and the record files that could not be read, and
// reports whether it listed a decision.
func tellCovering(n *notice, c *session.Context, t fileTarget, hint string) bool {
	ds, res := pending(t, map[string]string{})
	var fresh []pendingDecision
	for _, d := range ds {
		if !c.Notified(d.Decision.ID, d.hash) {
			fresh = append(fresh, d)
		}
	}
	shown, reached := n.list(fmt.Sprintf("Chroniclr: recorded decisions cover %s:", t.display()), lines(fresh), nil, t.inv.Cmd("resolve", "--path", t.inv.Path(t.display())), hint)
	delivered(c, fresh, shown, reached)
	tellUnreadable(n, c, t.corpus.Root, c.Unshown(t.corpus.Root, res.Unreadable), t.inv, false)
	return shown > 0
}

func explainHint(inv render.Invocation) string {
	return fmt.Sprintf("Run `%s` to see why a decision was made, what was rejected and what would justify revisiting it.", inv.Cmd("explain", "<ID>"))
}

// delivered records what a list of decisions delivered: the first shown
// were shown, the rest up to reached were counted or named, the others not
// told at all.
func delivered(s *session.Context, ds []pendingDecision, shown, reached int) {
	for i, d := range ds[:reached] {
		if i < shown {
			s.Notify(d.Decision.ID, d.hash)
		} else {
			s.Count(d.Decision.ID, d.hash)
		}
	}
}

// deliveredProblems is delivered for problems of the corpus at root.
func deliveredProblems(s *session.Context, root string, ds []corpus.Diagnostic, shown, reached int) {
	for i, d := range ds[:reached] {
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
	ds, res := pending(t, map[string]string{})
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
		shown, reached := n.list(fmt.Sprintf("Chroniclr: this edit to %s falls under decisions you have not read in the current context:", t.display()), ls, ids(missing), all,
			fmt.Sprintf("Run `%s` for each one as a command of its own, with nothing piped or chained, and read it; then retry the edit. ", t.inv.Cmd("explain", "<ID>"))+
				"You are asked to know these decisions, not to obey them blindly: if you conclude one no longer holds, say so and why.")
		delivered(s, missing, shown, reached)
	}
	tellBeyond(n, s, unknownBeyond, t.display(), t.inv, all)
	unknown := s.Unknown(t.corpus.Root, res.Unreadable)
	newlyIncomplete := len(unknown) > 0 && len(unknown) == len(res.Unreadable)
	if !tellUnreadable(n, s, t.corpus.Root, unknown, t.inv, false) {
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
func tellUnreadable(n *notice, s *session.Context, root string, ds []corpus.Diagnostic, inv render.Invocation, several bool) bool {
	var ls []string
	for _, d := range ds {
		ls = append(ls, "- "+render.FirstLine(d.Message))
	}
	shown, reached := n.list(fmt.Sprintf("Chroniclr could not read %d decision or withdrawal file(s)%s, so the decisions listed for this code may be incomplete or out of date:", len(ds), inCorpus(root, inv, several)), ls, nil, inv.Cmd("validate", "--page", "1"),
		"Fix or report the file(s) if you can; otherwise keep in mind that a decision may cover this code without being listed.")
	deliveredProblems(s, root, ds, shown, reached)
	return shown > 0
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

// tellBeyond lists the binding decisions beyond the required ones that
// cover what, which the agent did not know of. They never stop an edit.
// all lists them; without it, as when they cover several files, those not
// shown are named.
func tellBeyond(n *notice, c *session.Context, ds []pendingDecision, what string, inv render.Invocation, all string) {
	heading := fmt.Sprintf("Chroniclr: %d binding decision(s) beyond the %d you must read before editing also cover %s. They are not required before an edit:", len(ds), render.MaxRequired, what)
	shown, reached := n.list(heading, lines(ds), ids(ds), all, fmt.Sprintf("Run `%s` for the ones that bear on it.", inv.Cmd("explain", "<ID>")))
	delivered(c, ds, shown, reached)
}

func ids(ds []pendingDecision) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Decision.ID
	}
	return out
}

// shellTools are the tools that run shell commands.
var shellTools = map[string]bool{"Bash": true, "PowerShell": true}

// ShellChangeHeading opens the notice after a shell command, when files
// observed to change fall under required reading the agent has not read.
// The hooks observe the working tree, not the command, so the notice does
// not say who made the change.
const ShellChangeHeading = "Chroniclr: files observed to change in the working tree fall under decisions you have not read in the current context"

// beforeBash watches the working trees the command may touch before it
// runs, so that its own changes are found afterwards.
func (h *handler) beforeBash() (*output, error) {
	roots := h.watchedRoots(h.namedFiles())
	if len(roots) == 0 {
		return nil, nil
	}
	return h.update(true, func(s *session.State) *output {
		for _, root := range roots {
			s.Work.Meet(root)
		}
		return nil
	})
}

// afterBash runs when a shell command ended, succeeded or not. A command
// that succeeded counts as an explanation when its output is exactly the
// summary with the receipt. Then the working trees are observed and the
// changes checked against what the agent knows. Files the command names
// are told as reading them would.
func (h *handler) afterBash(succeeded bool) (*output, error) {
	event := "PostToolUse"
	var r render.Receipt
	receipt := false
	if succeeded {
		r, receipt = render.ParseReceipt(h.input.bashStdout())
	} else {
		event = "PostToolUseFailure"
	}
	named := h.namedFiles()
	roots := h.watchedRoots(named)
	targets := h.namedTargets(named)
	agent := h.input.AgentID
	return h.update(receipt || len(roots) > 0, func(s *session.State) *output {
		c := h.ctx(s)
		if receipt {
			s.ReceiveIn(agent, r.DecisionID, r.ContentHash)
		}
		w := &s.Work
		for _, root := range roots {
			w.Meet(root) // first met here: compared from now on
		}
		// Every change not settled is checked each time, and the agent is
		// told what has not reached it: required reading it has not done
		// and was not told of, binding decisions beyond it it does not know
		// of, and record files it was not shown that could not be read, as
		// an edit with the edit tools would tell. What a check could not do,
		// or a notice could not fit, has not reached it, so it comes next
		// time.
		reached := func(id, hash string) bool { return c.Explained(id, hash) || w.ToldOf(agent, id, hash) }
		var groups []corpusChanges
		for _, root := range w.Roots() {
			w.Observe(root) // if it fails, what was observed before is still checked
			if rels := w.Changed(root); len(rels) > 0 {
				if g, ok := h.unreadChanges(s, root, rels, reached, c.Known); ok {
					groups = append(groups, g)
				}
			}
		}
		n := newNotice()
		several := len(groups) > 1
		for _, g := range groups {
			k := tellChanges(n, c, ShellChangeHeading,
				"Run `%s` for each one as a command of its own, with nothing piped or chained, and check that the change agrees with it. If you made the change, fix it if it does not agree, or say why the decision no longer holds; if you did not make it, say so rather than change it.", g, several)
			for _, u := range g.unread[:k] {
				w.TellOf(agent, u.Decision.ID, u.hash)
			}
			tellBeyond(n, c, g.beyond, "the files observed to change"+inCorpus(g.root, g.inv, several), g.inv, "")
			tellUnreadable(n, c, g.root, c.Unshown(g.root, g.unreadable), g.inv, several)
		}
		hinted := map[string]bool{}
		for _, target := range targets {
			hint := ""
			if !hinted[target.corpus.Root] {
				hint = explainHint(target.inv)
			}
			if meetFile(n, s, c, target, hint) {
				hinted[target.corpus.Root] = true
			}
		}
		if n.b.Len() == 0 {
			return nil
		}
		return addContext(event, n.String())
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
	shown, reached := n.list(fmt.Sprintf("Chroniclr: the decision records have %d problem(s) you have not been shown%s:", len(untold), inCorpus(c.Root, inv, false)), ls, nil, inv.Cmd("validate", "--page", "1"),
		"Decisions involved say so when explained.")
	deliveredProblems(s, c.Root, untold, shown, reached)
}
