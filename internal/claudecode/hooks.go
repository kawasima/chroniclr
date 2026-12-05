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

// maxListed is the most decisions or problems one notice lists; the rest
// are counted, with the command that lists them. A hook's output is bounded
// like every other output an agent reads.
const maxListed = 10

// Handle processes one hook event read from in and writes the hook output to out.
// The returned error is for diagnostics only; callers must still exit 0.
func Handle(in io.Reader, out io.Writer) error {
	var input Input
	if err := json.NewDecoder(in).Decode(&input); err != nil {
		return fmt.Errorf("read hook input: %w", err)
	}
	// Subagents have their own context. Sharing this session's deliveries
	// with them would defeat the point, and full support is out of scope.
	if input.AgentID != "" || input.SessionID == "" {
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
		return h.update(false, func(s *session.State) *output {
			s.Turn = session.Turn{}
			return nil
		})
	case "Stop":
		return h.update(false, h.beforeStop)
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
	rels := corpus.RelPaths(root, path)
	if len(rels) == 0 {
		return nil, nil
	}
	c, err := corpus.Load(root)
	if err != nil {
		return nil, err
	}
	t := fileTarget{corpus: c, rels: rels, inv: invocationFor(h.input.Cwd, root)}
	return h.update(true, func(s *session.State) *output { return fn(s, t) })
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
		var b strings.Builder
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
		fmt.Fprintf(&b, "This repository records design decisions with Chroniclr (%d in effect). ", current)
		b.WriteString("When a decision covers code you read or edit you will be told; run `chroniclr explain <ID>` to read why it was made before changing that code. ")
		b.WriteString("When you make a design choice the code will not explain by itself, record it (see the chroniclr skill).")
		if len(repoWide) > 0 {
			fmt.Fprintf(&b, "\nRequired decisions that apply to the whole repository:\n%s", strings.Join(capLines(repoWide, inv.Cmd("resolve", "--path", "<file>")), "\n"))
		}
		appendProblems(&b, s, c, inv)
		return addContext("SessionStart", b.String())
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

// capLines keeps the first maxListed lines and counts the rest, naming the
// command that lists them all.
func capLines(lines []string, all string) []string {
	if len(lines) <= maxListed {
		return lines
	}
	return append(lines[:maxListed:maxListed], fmt.Sprintf("- … and %d more: `%s`", len(lines)-maxListed, all))
}

// afterEdit notes that this turn changed code in a repository with a corpus.
func (h *handler) afterEdit(s *session.State, t fileTarget) *output {
	if !t.inCorpusDir() {
		s.Turn.Edited = true
		if !slices.Contains(s.Turn.Roots, t.corpus.Root) {
			s.Turn.Roots = append(s.Turn.Roots, t.corpus.Root)
		}
	}
	return nil
}

// StopChecklist is returned once per turn in which code was edited.
const StopChecklist = `Before you finish, check whether this turn produced design knowledge that later sessions will need. Chroniclr keeps it; the code alone will not.
- Did you settle a question the code will not explain by itself? Record it with ` + "`chroniclr record`" + ` (and ` + "`chroniclr question record`" + ` for a new question).
- Did you replace or drop a recorded decision? Use ` + "`chroniclr supersede <ID>`" + ` or ` + "`chroniclr withdraw <ID>`" + `.
- Did you learn something about an existing decision, such as a claim that turned out true or false? Use ` + "`chroniclr annotate`" + `.
- Did you reject an option worth remembering? Put it in the decision's options with rejectedBecause.
- Did you go ahead on an assumption you have not verified? Record it as a claim with "assumed": true and verifyBy.
If none applies, say so in one line and stop. Do not invent a decision to satisfy this check.`

// beforeStop asks once per turn, and only after code was edited, whether
// anything should be recorded. The turn flags, not stop_hook_active, make
// sure it asks at most once.
func (h *handler) beforeStop(s *session.State) *output {
	t := &s.Turn
	if !t.Edited || t.Prompted {
		return nil
	}
	t.Prompted = true
	reason := StopChecklist
	for _, root := range t.Roots {
		if inv := invocationFor(h.input.Cwd, root); inv.Rooted() {
			reason += fmt.Sprintf("\nRecords about code in %s belong to its corpus: run the commands as `%s ...`.", root, inv.Cmd())
		}
	}
	return &output{Decision: "block", Reason: reason}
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
	ds, res := pending(t)
	var lines []string
	for _, d := range ds {
		if s.Notified(d.Decision.ID, d.hash) {
			continue
		}
		s.Notify(d.Decision.ID, d.hash)
		lines = append(lines, d.line())
	}
	var b strings.Builder
	if len(lines) > 0 {
		fmt.Fprintf(&b, "Chroniclr: recorded decisions cover %s:\n%s\n", t.display(), strings.Join(capLines(lines, t.inv.Cmd("resolve", "--path", t.inv.Path(t.display()))), "\n"))
		fmt.Fprintf(&b, "Run `%s` to see why a decision was made, what was rejected and what would justify revisiting it.", t.inv.Cmd("explain", "<ID>"))
	}
	incomplete(&b, s, t.corpus.Root, res, t.inv)
	appendProblems(&b, s, t.corpus, t.inv)
	if b.Len() == 0 {
		return nil
	}
	return addContext("PostToolUse", b.String())
}

// beforeEdit refuses an edit until the agent has read the summaries of the
// binding decisions that cover the file. Progress is guaranteed: at most
// render.MaxRequired summaries are required for one edit, each at most
// render.SummaryBudget bytes, so a working agent can always read them all
// within its context and go on. Further binding decisions are named, not
// required.
//
// An edit is also refused once when the corpus could not be read completely
// and the agent has not been told: no listed decision is not the same as no
// decision. The next attempt goes ahead.
func (h *handler) beforeEdit(s *session.State, t fileTarget) *output {
	ds, res := pending(t)
	var binding []pendingDecision
	for _, d := range ds {
		if d.Decision.Force.MustExplain() {
			binding = append(binding, d)
		}
	}
	required, beyond := binding, []pendingDecision(nil)
	if len(binding) > render.MaxRequired {
		required, beyond = binding[:render.MaxRequired], binding[render.MaxRequired:]
	}
	var missing []pendingDecision
	for _, d := range required {
		if !s.Explained(d.Decision.ID, d.hash) {
			missing = append(missing, d)
			s.Notify(d.Decision.ID, d.hash)
		}
	}
	untold := s.Tell(t.corpus.Root, res.Unreadable)
	if len(missing) == 0 && len(untold) == 0 {
		return nil // leave the permission decision to Claude Code
	}
	var b strings.Builder
	if len(missing) > 0 {
		fmt.Fprintf(&b, "Chroniclr: this edit to %s falls under decisions you have not read in the current context:\n", t.display())
		for _, d := range missing {
			b.WriteString(d.line() + "\n")
		}
		fmt.Fprintf(&b, "Run `%s` for each one as a command of its own, with nothing piped or chained, and read it; then retry the edit. ", t.inv.Cmd("explain", "<ID>"))
		b.WriteString("You are asked to know these decisions, not to obey them blindly: if you conclude one no longer holds, say so and why.")
		if len(beyond) > 0 {
			fmt.Fprintf(&b, "\n%d more binding decision(s) cover this file. They are not required before this edit, but read the ones that bear on it: `%s`.", len(beyond), t.inv.Cmd("resolve", "--path", t.inv.Path(t.display())))
		}
	}
	if len(untold) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		describeIncomplete(&b, untold, t.inv)
		if len(missing) == 0 {
			b.WriteString(" You have now been told; retry the edit to go ahead.")
		}
	}
	return deny(b.String())
}

// incomplete tells the agent, once per problem, that the decisions listed
// for a file may not be all of them.
func incomplete(b *strings.Builder, s *session.State, root string, res query.Resolution, inv render.Invocation) {
	if untold := s.Tell(root, res.Unreadable); len(untold) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		describeIncomplete(b, untold, inv)
	}
}

func describeIncomplete(b *strings.Builder, ds []corpus.Diagnostic, inv render.Invocation) {
	fmt.Fprintf(b, "Chroniclr could not read %d decision or withdrawal file(s), so the decisions listed for this file may be incomplete or out of date:\n", len(ds))
	var lines []string
	for _, d := range ds {
		lines = append(lines, "- "+render.FirstLine(d.Message))
	}
	b.WriteString(strings.Join(capLines(lines, inv.Cmd("validate", "--page", "1")), "\n"))
	b.WriteString("\nFix or report the file(s) if you can; otherwise keep in mind that a decision may cover this code without being listed.")
}

// afterBash counts an explanation as received when the command's output is
// exactly its summary with the receipt.
func (h *handler) afterBash() (*output, error) {
	r, ok := render.ParseReceipt(h.input.bashStdout())
	if !ok {
		return nil, nil
	}
	return h.update(true, func(s *session.State) *output {
		s.Receive(r.DecisionID, r.ContentHash)
		return nil
	})
}

// appendProblems tells the agent about errors in a corpus it has not been
// told about in this context. A problem is told once; a new or larger one
// is told again.
func appendProblems(b *strings.Builder, s *session.State, c *corpus.Corpus, inv render.Invocation) {
	untold := s.Tell(c.Root, c.Errors())
	if len(untold) == 0 {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(b, "Chroniclr: the decision records have %d problem(s) you have not been told about:\n", len(untold))
	var lines []string
	for _, d := range untold {
		lines = append(lines, "- "+render.FirstLine(d.Message))
	}
	b.WriteString(strings.Join(capLines(lines, inv.Cmd("validate", "--page", "1")), "\n"))
	b.WriteString("\nDecisions involved say so when explained.")
}
