package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kawasima/chroniclr"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
)

var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

// sessionsKept is how long the state of an inactive session is kept.
const sessionsKept = 30 * 24 * time.Hour

// A hook runs within bounds counted from when it starts, which leave it
// the time to save what it found and answer before Claude Code stops it at
// hookTimeout, the timeout hooks.json gives every hook: it waits for a
// session's lock until lockBy, and runs Git, and waits for any other
// lock, until workBy. Reading files and saving the session's state are
// not bounded: a file system that stops answering stops the hook.
const (
	hookTimeout = 60 * time.Second
	lockBy      = 10 * time.Second
	workBy      = 45 * time.Second
)

// maxListed is the most decisions or problems one list in a notice names;
// the rest are counted, with the command that lists them.
const maxListed = 10

// Handle processes one hook event read from in and writes the hook output to out.
// The returned error is for diagnostics only; callers must still exit 0.
func Handle(in io.Reader, out io.Writer) error { return handle(in, out, time.Now()) }

// handle is Handle for a hook that started at start, from which its bounds
// are counted (lockBy, workBy).
func handle(in io.Reader, out io.Writer, start time.Time) error {
	var input Input
	var result *output
	err := json.NewDecoder(in).Decode(&input)
	switch {
	case err != nil:
		// Nothing of the event can be checked, so it is told like any
		// other hook that could not do its work.
		err = fmt.Errorf("read hook input: %w", err)
	case input.SessionID == "":
		// A subagent's events carry its agent ID and the session's ID;
		// what it receives is kept in a context of its own
		// (session.State.Agent).
		return nil
	default:
		locking, cancelLock := context.WithDeadline(context.Background(), start.Add(lockBy))
		defer cancelLock()
		work, cancelWork := context.WithDeadline(context.Background(), start.Add(workBy))
		defer cancelWork()
		h := &handler{input: &input, locking: locking, work: work}
		if filepath.IsAbs(input.Cwd) {
			// Claude Code gives the directory as the session spelled it,
			// which can go through links; the system, and Git, resolve
			// from where it is (corpus.Workdir).
			cwd, err := corpus.Workdir(input.Cwd)
			if err != nil {
				h.fail(fmt.Errorf("could not tell where the working directory %s is: %w", render.PathWord(input.Cwd), err))
			}
			input.Cwd = cwd
		}
		result = h.dispatch()
		err = errors.Join(h.failures...)
		switch {
		case h.notes.Lost:
			// The hook did its work, on a state started over and saved.
			result = tell(input.HookEventName, result, "Chroniclr: "+session.ErrLost.Error()+".")
		case h.notes.Unread:
			result = tell(input.HookEventName, result, "Chroniclr: "+session.ErrEventUnread.Error()+".")
		}
	}
	if err != nil {
		result = failed(result, input.HookEventName, err)
	}
	if result != nil {
		if werr := json.NewEncoder(out).Encode(result); werr != nil {
			return werr
		}
	}
	return err
}

// contextEvents are the events whose output can add to the agent's
// context.
var contextEvents = map[string]bool{"SessionStart": true, "UserPromptSubmit": true, "PreToolUse": true, "PostToolUse": true, "PostToolUseFailure": true}

// failed tells the agent and the person that a hook could not do its
// work. What lifts a refusal, and what keeps the question at the end of a
// turn from being asked again, is recorded in the session's state, which a
// failed hook may not have saved: a refusal from it might never be lifted,
// and a turn might never end. So a hook that failed never refuses or
// blocks; it says what it would have asked instead, since work going on
// unchecked must not go on unnoticed.
func failed(out *output, event string, err error) *output {
	if out != nil {
		if hs := out.HookSpecificOutput; hs != nil && hs.PermissionDecision == "deny" {
			hs.AdditionalContext = strings.TrimSpace("Chroniclr would have refused this edit until:\n\n" + hs.PermissionDecisionReason + "\n\n" + hs.AdditionalContext)
			hs.PermissionDecision, hs.PermissionDecisionReason = "", ""
		}
		if out.Decision == "block" {
			out.SystemMessage = strings.TrimSpace(out.SystemMessage + " Chroniclr would have asked before the turn ended: " + out.Reason)
			out.Decision, out.Reason = "", ""
		}
	}
	return tell(event, out, fmt.Sprintf("Chroniclr could not finish its %s hook: %v. It neither refuses nor stops work when it cannot record that, so decisions covering this work may not have been applied to it: do what it would have asked, and tell the person you work for.", event, err))
}

type handler struct {
	input *Input
	// locking bounds the wait for a session's lock, and work the Git
	// commands of the hook and its wait for any other lock (workBy).
	locking, work context.Context
	// corpora are the corpora this hook has loaded, by root: one hook reads
	// each at most once.
	corpora map[string]*corpus.Corpus
	// names looks up the places and spellings of paths, reading each
	// directory once in this hook. Repositories are told apart by the
	// file system, by the session (session.State.Root), not by name.
	names corpus.Names
	// invocations holds how to reach each corpus from the working
	// directory (invocationFor), by root.
	invocations map[string]render.Invocation
	// required is how many summaries this edit has required so far, of
	// render.MaxRequired, whichever corpora they are in (beforeEdit).
	required int
	// failures are what this hook could not do. Each leaves the rest of
	// its work to be done, and all are told (failed).
	failures []error
	// notes are what updating the session's state found besides what the
	// hook does: that the state was started over (session.ErrLost) or an
	// event could not be read (session.ErrEventUnread). They are facts the
	// agent is told, not failures: the hook did its work on the state.
	notes session.Notes
}

// fail records err, unless it is nil, as something this hook could not do.
func (h *handler) fail(err error) {
	if err != nil {
		h.failures = append(h.failures, err)
	}
}

// corpus returns the corpus at root, loaded once per hook, from the
// record cache where it can be (corpus.LoadCached): what a hook finds is
// the session's, which nobody else relies on.
func (h *handler) corpus(root string) *corpus.Corpus {
	c := h.corpora[root]
	if c == nil {
		if h.corpora == nil {
			h.corpora = map[string]*corpus.Corpus{}
		}
		c = corpus.LoadCached(root)
		h.corpora[root] = c
	}
	return c
}

// ctx is the context of the agent the event comes from.
func (h *handler) ctx(s *session.State) *session.Context { return s.Agent(h.input.AgentID) }

// update runs fn on the session's state and saves it. Its output is
// returned even when saving failed, which is a failure.
func (h *handler) update(create bool, fn func(*session.State) *output) *output {
	return h.witnessed(create, session.Event{}, fn)
}

// witnessed is update for a hook that witnessed e (session.Event), which
// the update records apart first and applies before fn.
func (h *handler) witnessed(create bool, e session.Event, fn func(*session.State) *output) *output {
	var result *output
	e.Agent = h.input.AgentID
	notes, err := session.Update(h.locking, h.input.SessionID, create, e, func(s *session.State) error {
		result = fn(s)
		return nil
	})
	h.notes.Lost = h.notes.Lost || notes.Lost
	h.notes.Unread = h.notes.Unread || notes.Unread
	h.fail(err)
	return result
}

// events maps each hook event the plugin registers to what handles it.
// The plugin registers every tool for the tool events; which tools are
// handled is decided here alone.
var events = map[string]func(*handler) *output{
	// Whether the releases match does not depend on the records or the
	// session's state, and a start that failed is when it matters most. A
	// prompt asks again, since either may be updated during a session.
	"SessionStart": func(h *handler) *output {
		return tell("SessionStart", h.sessionStart(), releaseNotice())
	},
	"UserPromptSubmit": func(h *handler) *output {
		// It also arrives when a background subagent reports back: work
		// not settled stays (session.Work).
		root, found := h.findRoot(h.input.Cwd)
		out := h.witnessed(false, session.Event{Turn: true}, func(s *session.State) *output {
			s.Work.Restart(h.work)
			if found {
				s.Work.Meet(h.work, s.Root(root))
			}
			n := newNotice()
			person, _ := unobserved(n, &s.Work)
			return told("UserPromptSubmit", nil, n, person)
		})
		return tell("UserPromptSubmit", out, releaseNotice())
	},
	"Stop": func(h *handler) *output { return h.update(false, h.beforeStop) },
	"SubagentStop": func(h *handler) *output {
		// What the subagent changed is observed at its end, so that it is
		// the turn's even if the turn already ended; what it held counts
		// for the changes of every tree not settled since it ended.
		return h.witnessed(false, session.Event{End: h.input.AgentID != ""}, func(s *session.State) *output {
			s.Work.ObserveAll(h.work)
			n := newNotice()
			person, _ := unobserved(n, &s.Work)
			return told("SubagentStop", nil, n, person)
		})
	},
	"PreToolUse": func(h *handler) *output {
		switch t := h.input.ToolName; {
		case shellTools[t]:
			return h.beforeBash()
		case editTools[t]:
			return h.withFile(h.beforeEdit)
		}
		return nil
	},
	"PostToolUse": func(h *handler) *output {
		switch t := h.input.ToolName; {
		case shellTools[t]:
			return h.afterBash(true)
		case t == "Read":
			return h.withFile(h.afterRead)
		case editTools[t]:
			return h.withFile(h.afterEdit)
		}
		return nil
	},
	// A command that failed may still have changed files.
	"PostToolUseFailure": func(h *handler) *output {
		if shellTools[h.input.ToolName] {
			return h.afterBash(false)
		}
		return nil
	},
}

func (h *handler) dispatch() *output {
	if handle := events[h.input.HookEventName]; handle != nil {
		return handle(h)
	}
	return nil
}

// fileTarget is the file a tool acts on, within the corpus that covers it.
type fileTarget struct {
	corpus *corpus.Corpus
	// rels are the repository-relative forms of the path (see corpus.Names.RelPaths).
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

// withFile runs fn on the tool's file in every corpus that holds it
// (places), each writing to one notice, and reports whether one stopped the
// tool: an edit is then refused, with the notice. Files outside every
// corpus are left alone.
//
// What a hook establishes is kept whatever else it could not establish:
// when some spelling of the file cannot be found, the corpus is still
// watched and fn still runs on the spellings that were found, and the
// failure is told with what fn decided (failed). When none was found, an
// edit is still an edit of code.
func (h *handler) withFile(fn func(*session.State, fileTarget, *notice) bool) *output {
	path, err := h.input.filePath()
	h.fail(err)
	if path == "" {
		return nil
	}
	places := h.places(path)
	if len(places) == 0 {
		return nil
	}
	return h.witnessed(true, h.touched(places), func(s *session.State) *output {
		n := newNotice()
		stop := false
		for _, p := range keyed(s, places) {
			t := h.target(p)
			s.Loaded(t.corpus)
			s.Work.Meet(h.work, t.corpus.Root)
			if len(t.rels) > 0 {
				stop = fn(s, t, n) || stop
			}
		}
		switch {
		case stop:
			return deny(n.String())
		case n.b.Len() > 0:
			// The permission decision stays with Claude Code.
			return addContext(h.input.HookEventName, n.String())
		}
		return nil
	})
}

// touched is what the hook witnessed of a tool acting on the file in
// places: an edit tool, after it ran, edited the code of each repository
// where the file is not a record (session.Event.Edited), and before it
// runs, is to have each working tree recorded (session.Event.Unmet). A
// file whose spellings were not found is code.
func (h *handler) touched(places []corpus.Place) session.Event {
	var e session.Event
	if !editTools[h.input.ToolName] {
		return e
	}
	for _, p := range places {
		switch h.input.HookEventName {
		case "PreToolUse":
			e.Unmet = append(e.Unmet, p.Root)
		case "PostToolUse":
			if !(fileTarget{rels: p.Rels}).inCorpusDir() {
				e.Edited = append(e.Edited, p.Root)
			}
		}
	}
	return e
}

// places returns every corpus that holds the file at path, written
// relative to the working directory or not (corpus.Names.Places), with the
// file's spellings in it. What could not be found is a failure.
func (h *handler) places(path string) []corpus.Place {
	found, err := h.names.Places(corpus.Abs(h.input.Cwd, path))
	if err != nil {
		h.fail(unspelled(path, err))
	}
	return found
}

// unspelled is the failure of finding every spelling of path, and says
// what the decisions told for it are then: those that the spellings found
// reach, which a spelling not found could add to or, by an exclusion,
// take from.
func unspelled(path string, err error) error {
	return fmt.Errorf("could not tell every repository and spelling of %s, so the decisions told for it are those its spellings found reach, which a spelling not found could add to or exclude it from: %w", render.PathWord(path), err)
}

// keyed returns the places of one file (corpus.Names.Places) under the
// roots the session keeps them by (session.State.Root).
func keyed(s *session.State, places []corpus.Place) []corpus.Place {
	out := slices.Clone(places)
	for i := range out {
		out[i].Root = s.Root(out[i].Root)
	}
	return out
}

// target is the file of p in its corpus.
func (h *handler) target(p corpus.Place) fileTarget {
	return fileTarget{corpus: h.corpus(p.Root), rels: p.Rels, inv: h.invocationFor(p.Root)}
}

// invocationFor returns how to run chroniclr on the corpus at root from cwd:
// plainly when cwd is inside that repository, else with --root. The hooks
// find the corpus from the file being edited; the commands they suggest
// must reach the same one.
func (h *handler) invocationFor(root string) render.Invocation {
	if inv, ok := h.invocations[root]; ok {
		return inv
	}
	inv := h.newInvocation(root)
	if h.invocations == nil {
		h.invocations = map[string]render.Invocation{}
	}
	h.invocations[root] = inv
	return inv
}

func (h *handler) newInvocation(root string) render.Invocation {
	// Paths are shown relative to the working directory when it is in the
	// repository, from the root as the working directory spells it.
	cwd := h.input.Cwd
	if r, err := corpus.FindRoot(cwd); err == nil && corpus.SameDir(r, root) {
		return render.NewInvocation(cwd, r, false)
	}
	return render.NewInvocation(cwd, root, true)
}

// findRoot finds the corpus above start and reports whether there is one.
func (h *handler) findRoot(start string) (string, bool) {
	root, err := corpus.FindRoot(start)
	if !errors.Is(err, corpus.ErrNoCorpus) {
		h.fail(err)
	}
	return root, err == nil
}

func (h *handler) sessionStart() *output {
	// A context that was reset is reset whether or not a corpus is found,
	// and whether or not this hook can update the state (session.Event).
	reset := h.input.Source == "compact" || h.input.Source == "clear"
	root, found := h.findRoot(h.input.Cwd)
	// Pruning other sessions comes after this one's state, which it must
	// not keep waiting.
	defer corpus.PruneCaches(sessionsKept)
	defer session.Prune(sessionsKept)
	return h.witnessed(found, session.Event{Reset: reset}, func(s *session.State) *output {
		if !found {
			return nil
		}
		root := s.Root(root)
		c := h.corpus(root)
		// What is told is told to the context of the agent that starts.
		ctx := h.ctx(s)
		s.Loaded(c)
		inv := h.invocationFor(root)
		current := 0
		var repoWide []pendingDecision
		for _, id := range sortedDecisionIDs(c) {
			d := c.Decisions[id]
			st := c.Status(id)
			if st.Lifecycle != corpus.Current {
				continue
			}
			current++
			if st.Force == decision.ForceRequired && coversRepository(d.Scope) {
				if e, err := query.Explain(c, id); err == nil && !ctx.Notified(id, e.ContentHash()) {
					repoWide = append(repoWide, pendingDecision{query.Match{Decision: d, Status: st}, e.ContentHash()})
				}
			}
		}
		n := newNotice()
		n.add(fmt.Sprintf("This repository records design decisions with Chroniclr (%d in effect). ", current) +
			"When a decision covers code you read or edit you will be told; run " + explainCommand(inv, "") + " to read why it was made before changing that code. " +
			"When you make a design choice the code will not explain by itself, record it (see the chroniclr skill).")
		shown, reached := n.list("Required decisions that apply to the whole repository:", lines(repoWide), nil, inv.Cmd("resolve", "--path")+" <file>", "")
		delivered(ctx, repoWide, shown, reached)
		appendProblems(n, ctx, c, inv)
		appendSources(n, c.Root, survey(h.work, c), inv)
		return addContext("SessionStart", n.String())
	})
}

// coversRepository reports whether s covers every file: an exclusion
// leaves some out.
func coversRepository(s decision.Scope) bool {
	if len(s.Exclude) > 0 {
		return false
	}
	for _, p := range s.Include {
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
// context. A notice takes items in order of importance while they fit in
// what tell leaves it, and tell adds at most two messages of maxTold
// outside it: the release notice, and that the hook could not finish or
// started its state over.
const HookBudget = 8 * 1024

// maxTold is the most bytes of one message tell adds.
const maxTold = 1024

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

func newNotice() *notice { return newNoticeWithin(0) }

// newNoticeWithin is a notice that leaves room bytes of HookBudget for
// text the caller adds after it, besides what tell adds.
func newNoticeWithin(room int) *notice { return &notice{limit: HookBudget - 2*(maxTold+2) - room} }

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
// afterEdit does nothing beyond what every tool on a file does
// (withFile): that code was edited is what the hook witnessed
// (handler.touched).
func (h *handler) afterEdit(*session.State, fileTarget, *notice) bool { return false }

// StopChecklist is returned once per turn in which code was edited.
const StopChecklist = `Before you finish, check whether this turn produced design knowledge that later sessions will need. Chroniclr keeps it; the code alone will not.
- Did you settle a question the code will not explain by itself? Record it with ` + "`chroniclr record`" + ` (and ` + "`chroniclr question record`" + ` for a new question).
- Did you replace or drop a recorded decision, merged or not? Use ` + "`chroniclr supersede <ID>`" + ` or ` + "`chroniclr withdraw <ID>`" + `. Only a record that was itself written wrong, whose corrected form records the same decision and which is not on the default branch, is recorded again instead (see the chroniclr skill).
- Did you learn something about an existing decision, such as a claim that turned out true or false? Use ` + "`chroniclr annotate`" + `. Did this work build on a decision so that undoing it would now invalidate something of another kind than its record says, or enough to raise its force? Raise it with an annotation (see the chroniclr skill), not a supersession.
- Did you reject an option worth remembering? Put it in the decision's options with rejectedBecause.
- Did you go ahead on an assumption you have not verified? Record it as a claim with "assumed": true and verifyBy.
If none applies, say so in one line and stop. Do not invent a decision to satisfy this check.`

// StopChangeHeading heads the changes not settled that fall under binding
// decisions nobody working on them has read.
const StopChangeHeading = "Chroniclr: files observed to change fall under decisions that nobody working on them has read"

// beforeStop asks once per turn, and only after code was edited, whether
// anything should be recorded. Code counts as edited when an edit tool
// changed it or when a change to it was observed in a working tree, whoever
// made it, even one undone since. The changes are checked first, as after a
// shell command, against what anyone working on them read (checkChanges).
// The turn flags, not stop_hook_active, make sure it asks at most once: a
// turn that still ends without reading what it was told ends.
//
// Every Stop observes the trees, so that what was changed after the
// question was asked stays with the work. The changes of a tree the check
// covered to the end are settled; the others stay, and the end of the next
// turn checks them again.
func (h *handler) beforeStop(s *session.State) *output {
	observed := s.Work.ObserveAll(h.work)
	// Only the checklist has room kept for it; everything that grows with
	// the work goes through the notice and its budget. What could not be
	// observed is told first, whatever else the end of the turn does,
	// without keeping it from ending.
	n := newNoticeWithin(len(StopChecklist) + 1)
	person, reached := unobserved(n, &s.Work)
	if s.Turn.Asked() {
		return told("Stop", nil, n, person)
	}
	// Code changed whether or not its decisions can be read.
	now := time.Now()
	for _, root := range s.Work.Roots() {
		for _, rel := range s.Work.Changed(root) {
			if !corpus.InCorpusDir(rel) {
				s.Turn.Mark(root, now)
				break
			}
		}
	}
	for _, root := range h.checkChanges(s, n, observed, audience{
		told:      session.EndOfTurn,
		ctx:       &s.Context,
		read:      s.ExplainedByAnyone,
		heading:   StopChangeHeading,
		howToRead: "and check that the changes agree with it; fix what does not, or depart from the decision as it says. If a change was not made in this turn, say so.",
	}, nil) {
		// Settling drops a gap in what was observed, which must have been
		// told first.
		if _, gap := s.Work.Unobserved()[root]; !gap || reached[root] {
			s.Work.Settle(root)
		}
	}
	// What the check tells concerns changed code, so a turn that edited
	// nothing has nothing to tell.
	if !s.Turn.Edited() {
		return told("Stop", nil, n, person)
	}
	s.Turn.Ask(now)
	// The outside sources current work refers to come after the decisions,
	// which bind the changes, and before where records belong.
	for _, root := range s.Turn.Roots() {
		appendCurrentSources(n, &s.Context, root, survey(h.work, h.corpus(root)), h.invocationFor(root))
	}
	// Where records of a corpus are written comes after the decisions: it is
	// told at every end of a turn that edited code, and the changes it would
	// otherwise take the room of stay until told (checkChanges).
	for _, root := range s.Turn.Roots() {
		if inv := h.invocationFor(root); inv.Rooted() {
			n.add(fmt.Sprintf("Records about code in %s belong to its corpus: run the commands as `%s ...`.", render.PathWord(root), inv.Cmd()))
		}
	}
	reason := n.String()
	if reason != "" {
		reason += "\n"
	}
	return told("Stop", &output{Decision: "block", Reason: reason + StopChecklist}, nil, person)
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
	return fmt.Sprintf("- %s [%s] %s%s", p.Decision.ID, p.Force, plain.OneLine(p.Decision.Statement), note)
}

func (h *handler) afterRead(s *session.State, t fileTarget, n *notice) bool {
	h.meetFile(n, s, h.ctx(s), t, explainHint(t.inv))
	return false
}

// meetFile is what the hooks do when an agent reads a file, with Read or
// through a command: forget the corpus's fixed problems, watch its working
// tree, list the decisions covering the file that context c has not been
// shown and the record files that could not be read, and tell the corpus's
// problems. hint goes with the list of decisions. It reports whether it
// listed a decision.
func (h *handler) meetFile(n *notice, s *session.State, c *session.Context, t fileTarget, hint string) bool {
	s.Loaded(t.corpus)
	s.Work.Meet(h.work, t.corpus.Root)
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
	shown, reached := n.list(fmt.Sprintf("Chroniclr: recorded decisions cover %s:", render.Word(t.inv.Path(t.display()))), lines(fresh), nil, t.inv.Cmd("resolve", "--path", t.inv.Path(t.display())), hint)
	delivered(c, fresh, shown, reached)
	tellUnreadable(n, c, t.corpus.Root, c.Unshown(t.corpus.Root, res.Unreadable), t.inv, false)
	return shown > 0
}

func explainHint(inv render.Invocation) string {
	return "Run " + explainCommand(inv, "") + " to see why a decision was made, what was rejected and what would justify revisiting it."
}

// explainCommand is how every hook message asks for explain: the command,
// for which decisions, and the condition on which its receipt counts, which
// an agent told only part of it chains the command and is not counted as
// having read the decision. which is "" or says which decisions, such as
// "for each one".
func explainCommand(inv render.Invocation, which string) string {
	if which != "" {
		which += " "
	}
	return fmt.Sprintf("`%s` %sas a command of its own, with nothing piped or chained,", inv.Cmd("explain")+" <ID>", which)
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
// binding decisions that cover the file, telling them in n, and reports
// whether it refuses. Progress is guaranteed: at most render.MaxRequired
// summaries are required for one edit, each at most render.SummaryBudget
// bytes, in whichever corpora hold the file, the first corpus's first.
//
// Refusing is how the hook stops an edit, not how it tells things. Only two
// conditions stop one: a required summary that has not been read, and a
// corpus that has just become incomplete as far as the agent knows (none
// of its unreadable files has been told), which stops one edit. Anything
// else the agent should know before editing, such as binding decisions
// beyond the required ones or a further unreadable file, goes with the
// edit as context. However many there are, none of it adds a refusal.
func (h *handler) beforeEdit(st *session.State, t fileTarget, n *notice) bool {
	s := h.ctx(st)
	ds, res := pending(t, map[string]string{})
	required, beyond := requiredReading(ds, render.MaxRequired-h.required)
	h.required += len(required)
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
		shown, reached := n.list(fmt.Sprintf("Chroniclr: this edit to %s falls under decisions you have not read in the current context:", render.Word(t.inv.Path(t.display()))), ls, ids(missing), all,
			"Run "+explainCommand(t.inv, "for each one")+" and read it; then retry the edit. "+
				"You are asked to know these decisions, not to obey them blindly; each says what departing from it takes.")
		delivered(s, missing, shown, reached)
	}
	tellBeyond(n, s, unknownBeyond, t.display(), t.inv, all)
	unknown := s.Unknown(t.corpus.Root, res.Unreadable)
	newlyIncomplete := len(unknown) > 0 && len(unknown) == len(res.Unreadable)
	if tellUnreadable(n, s, t.corpus.Root, unknown, t.inv, false) == 0 {
		newlyIncomplete = false
	}
	if newlyIncomplete {
		n.add("The edit was stopped once so that you know this before making it; retry it to go ahead.")
	}
	return len(missing) > 0 || newlyIncomplete
}

// tellUnreadable tells the agent that the decisions listed for a file may
// not be all of them, because of the unreadable files ds, and returns how
// many of them reached it.
func tellUnreadable(n *notice, s *session.Context, root string, ds []corpus.Diagnostic, inv render.Invocation, several bool) int {
	var ls []string
	for _, d := range ds {
		ls = append(ls, "- "+plain.OneLine(d.Message))
	}
	shown, reached := n.list(fmt.Sprintf("Chroniclr could not read %d record file(s)%s, so the decisions listed for this code, or their force, may be incomplete or out of date:", len(ds), inCorpus(root, inv, several)), ls, nil, inv.Cmd("validate", "--page", "1"),
		"Fix or report the file(s) if you can; otherwise keep in mind that a decision may cover this code without being listed.")
	deliveredProblems(s, root, ds, shown, reached)
	return reached
}

// requiredReading splits the binding decisions among ds, which pending
// returned, into those an edit requires reading and the rest.
func requiredReading(ds []pendingDecision, limit int) (required, beyond []pendingDecision) {
	for _, d := range ds {
		if d.Force.MustExplain() {
			required = append(required, d)
		}
	}
	if len(required) > limit {
		required, beyond = required[:limit], required[limit:]
	}
	return required, beyond
}

// tellBeyond lists, before an edit, the binding decisions beyond the
// required ones that cover what, which the agent did not know of, and
// returns how many reached it. They never stop an edit. all lists them.
//
// It asks for the ones that bear on the edit, yet what the agent knows is
// kept per context, not per edit: a decision told before one edit is not
// told again before a later edit it may bear on. That is a known limit
// (issue #6); checks after a change keep what they told per change
// (checkChanges).
func tellBeyond(n *notice, c *session.Context, ds []pendingDecision, what string, inv render.Invocation, all string) int {
	heading := fmt.Sprintf("Chroniclr: %d binding decision(s) beyond the %d you must read before editing also cover %s. They are not required before an edit:", len(ds), render.MaxRequired, what)
	shown, reached := n.list(heading, lines(ds), ids(ds), all, "Run "+explainCommand(inv, "for the ones that bear on it")+" and read them.")
	delivered(c, ds, shown, reached)
	return reached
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
// observed to change fall under binding decisions the agent has not read.
// The hooks observe the working tree, not the command, so the notice does
// not say who made the change.
const ShellChangeHeading = "Chroniclr: files observed to change in the working tree fall under decisions you have not read in the current context"

// beforeBash watches the working trees the command may touch before it
// runs, so that its own changes are found afterwards.
func (h *handler) beforeBash() *output {
	roots := h.watchedRoots(h.namedPlaces())
	if len(roots) == 0 {
		return nil
	}
	// A tree this hook cannot record before the command runs is known not
	// to have been (session.Event.Unmet).
	return h.witnessed(true, session.Event{Unmet: roots}, func(s *session.State) *output {
		for _, root := range roots {
			s.Work.Meet(h.work, s.Root(root))
		}
		return nil
	})
}

// afterBash runs when a shell command ended, succeeded or not. A command
// that succeeded counts as an explanation when its output is exactly the
// summary with the receipt. Then the working trees are observed and the
// changes checked against what the agent knows. Files the command names
// are told as reading them would.
func (h *handler) afterBash(succeeded bool) *output {
	event := "PostToolUse"
	var r render.Receipt
	receipt := false
	if succeeded {
		r, receipt = render.ParseReceipt(h.input.bashStdout())
	} else {
		event = "PostToolUseFailure"
	}
	places := h.namedPlaces()
	roots := h.watchedRoots(places)
	agent := h.input.AgentID
	var e session.Event
	if receipt {
		e.Received = []session.Receipt{{Decision: r.DecisionID, Hash: r.ContentHash}}
	}
	return h.witnessed(receipt || len(roots) > 0, e, func(s *session.State) *output {
		c := h.ctx(s)
		for _, root := range roots {
			s.Work.Meet(h.work, s.Root(root)) // first met here: compared from now on
		}
		observed := s.Work.ObserveAll(h.work)
		n := newNotice()
		person, _ := unobserved(n, &s.Work)
		// The files the command names are told as when read.
		named := func() {
			hinted := map[string]bool{}
			for _, p := range keyed(s, slices.Concat(places...)) {
				target := h.target(p)
				if len(target.rels) == 0 || target.inCorpusDir() {
					continue
				}
				hint := ""
				if !hinted[p.Root] {
					hint = explainHint(target.inv)
				}
				if h.meetFile(n, s, c, target, hint) {
					hinted[p.Root] = true
				}
			}
		}
		h.checkChanges(s, n, observed, audience{
			told:      agent,
			ctx:       c,
			read:      func(_, id, hash string) bool { return c.Explained(id, hash) },
			heading:   ShellChangeHeading,
			howToRead: "and check that the change agrees with it. If you made the change and it does not agree, fix it or depart from the decision as it says; if you did not make it, say so rather than change it.",
		}, named)
		return told(event, nil, n, person)
	})
}

// UnobservedHeading opens the list of working trees where work goes or
// went unobserved.
const UnobservedHeading = "Chroniclr could not observe all the work in these working trees, so files changed there other than with the edit tools are not all checked against their decisions; tell the person you work for:"

// unobserved lists in n, first, the working trees where work goes or went
// unobserved, with why (session.Work.Unobserved): what changed there other
// than with the edit tools is not checked against their decisions, and
// work going on unchecked must not go on unnoticed. It returns the text
// it added, for the person too, and the roots it reached.
//
// The list comes back at every check until the trees are settled, which
// takes their decisions told in full, so it takes at most half of what is
// left of n: a reason of any length, or many trees, then never leaves the
// decisions without room, and the trees it does not show are named. Of a
// list cut short, the trees with only a gap go first: an end of a turn that
// told one settles it and it leaves the list, while a tree that cannot be
// observed now stays however often it is told, and before them would keep
// them from being told for as long as it fails. When not one tree fits,
// how many there are is told, and none is reached.
func unobserved(n *notice, w *session.Work) (string, map[string]bool) {
	why := w.Unobserved()
	var roots []string
	for _, root := range w.Roots() {
		if why[root] != "" {
			roots = append(roots, root)
		}
	}
	slices.SortStableFunc(roots, func(a, b string) int {
		return b2i(w.Failing(a)) - b2i(w.Failing(b))
	})
	var lines, names []string
	for _, root := range roots {
		lines = append(lines, fmt.Sprintf("- %s: %s", render.PathWord(root), plain.OneLine(why[root])))
		names = append(names, render.PathWord(root))
	}
	reached := map[string]bool{}
	half := &notice{limit: (n.limit - n.b.Len()) / 2}
	if _, k := half.list(UnobservedHeading, lines, names, "", ""); k > 0 && n.add(half.String()) {
		for _, root := range roots[:k] {
			reached[root] = true
		}
		return strings.TrimSpace(half.String()), reached
	}
	if len(roots) == 0 {
		return "", reached
	}
	short := fmt.Sprintf(UnobservedUnnamed, len(roots))
	if !n.add(short) {
		return "", reached
	}
	return short, reached
}

// UnobservedUnnamed says how many working trees went unobserved when not
// one of their names fits.
const UnobservedUnnamed = "Chroniclr could not observe all the work in %d working tree(s), whose names did not fit in this notice, so files changed there other than with the edit tools are not all checked against their decisions; tell the person you work for."

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// appendProblems tells the agent about errors in a corpus it has not been
// shown in this context.
func appendProblems(n *notice, s *session.Context, c *corpus.Corpus, inv render.Invocation) {
	untold := s.Unshown(c.Root, c.Errors())
	var ls []string
	for _, d := range untold {
		ls = append(ls, "- "+plain.OneLine(d.Message))
	}
	shown, reached := n.list(fmt.Sprintf("Chroniclr: the decision records have %d problem(s) you have not been shown%s:", len(untold), inCorpus(c.Root, inv, false)), ls, nil, inv.Cmd("validate", "--page", "1"),
		"Decisions involved say so when explained.")
	deliveredProblems(s, c.Root, untold, shown, reached)
}

// releaseNotice says that the plugin Claude Code loaded is not the release
// the command was built from, or "" when it is or no plugin runs the hook:
// the skill and hook settings then describe another program than the one
// the hooks run. The plugin's directory is known only to a hook the plugin
// runs. A command older than this check, 0.2.0, cannot tell.
func releaseNotice() string {
	dir := os.Getenv("CLAUDE_PLUGIN_ROOT")
	if dir == "" {
		return ""
	}
	plugin := ""
	if b, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json")); err == nil {
		plugin, _ = chroniclr.ManifestVersion(b)
	}
	if plugin == chroniclr.Version() {
		return ""
	}
	if plugin == "" {
		plugin = "of unknown version"
	} else {
		plugin = "version " + plugin
	}
	return fmt.Sprintf("Chroniclr: the plugin Claude Code loaded is %s, but the chroniclr command is version %s, so the skill and hook settings do not match the program the hooks run. "+
		"Install the same release of both, the command first: run `go install github.com/kawasima/chroniclr/cmd/chroniclr@latest`, then `claude plugin marketplace update chroniclr` and `claude plugin update chroniclr@chroniclr`, and start a new session.", plugin, chroniclr.Version())
}

// told is the output of event: out, or else what n holds as context for
// the agent where event takes it, with person shown to the person.
func told(event string, out *output, n *notice, person string) *output {
	if out == nil && n != nil && n.b.Len() > 0 && contextEvents[event] {
		out = addContext(event, n.String())
	}
	if person != "" {
		if out == nil {
			out = &output{}
		}
		out.SystemMessage = person
	}
	return out
}

// tell puts msg, for the agent and the person, before what the output of
// event already says. What an error says may come from anywhere, Git's
// stderr or a file's name, so msg is shown on one line (plain.Line); a
// message longer than maxTold as shown, which only an error can make, is
// cut after its last word that fits.
func tell(event string, out *output, msg string) *output {
	if msg == "" {
		return out
	}
	msg = plain.Line(msg)
	if len(msg) > maxTold {
		const more = " …"
		cut := strings.LastIndexByte(msg[:maxTold-len(more)+1], ' ')
		if cut < 0 {
			cut = maxTold - len(more)
			for !utf8.RuneStart(msg[cut]) {
				cut--
			}
		}
		msg = msg[:cut] + more
	}
	if out == nil {
		out = &output{}
	}
	out.SystemMessage = strings.TrimSpace(out.SystemMessage + " " + msg)
	switch hs := out.HookSpecificOutput; {
	case hs != nil && hs.PermissionDecision != "":
		hs.PermissionDecisionReason = strings.TrimSpace(msg + "\n\n" + hs.PermissionDecisionReason)
	case hs != nil:
		hs.AdditionalContext = strings.TrimSpace(msg + "\n\n" + hs.AdditionalContext)
	case contextEvents[event]:
		out.HookSpecificOutput = &specificOutput{HookEventName: event, AdditionalContext: msg}
	}
	return out
}
