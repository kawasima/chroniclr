package claudecode

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
		return h.update(false, beforeStop)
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
	t := fileTarget{corpus: c, rels: rels}
	return h.update(true, func(s *session.State) *output { return fn(s, t) })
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
			fmt.Fprintf(&b, "\nRequired decisions that apply to the whole repository:\n%s", strings.Join(repoWide, "\n"))
		}
		appendProblems(&b, s, c)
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

// afterEdit notes that this turn changed code in a repository with a corpus.
func (h *handler) afterEdit(s *session.State, t fileTarget) *output {
	if !t.inCorpusDir() {
		s.Turn.Edited = true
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
func beforeStop(s *session.State) *output {
	t := &s.Turn
	if !t.Edited || t.Prompted {
		return nil
	}
	t.Prompted = true
	return &output{Decision: "block", Reason: StopChecklist}
}

type pendingDecision struct {
	query.Match
	hash string
}

// pending returns the decisions covering the target, with the content hash
// the agent would receive from explain now.
func pending(t fileTarget) []pendingDecision {
	if t.inCorpusDir() {
		return nil
	}
	var out []pendingDecision
	for _, m := range query.Resolve(t.corpus, t.rels...) {
		e, err := query.Explain(t.corpus, m.Decision.ID)
		if err != nil {
			continue
		}
		out = append(out, pendingDecision{m, e.ContentHash()})
	}
	return out
}

func (p pendingDecision) line(s *session.State) string {
	var notes []string
	if n := len(p.Diagnostics); n > 0 {
		notes = append(notes, fmt.Sprintf("%d problem(s) reported; explain shows them", n))
	}
	if missing := s.MissingPages(p.Decision.ID, p.hash); len(missing) > 0 {
		notes = append(notes, fmt.Sprintf("page(s) %s not read yet: `chroniclr explain %s --page %d`", joinInts(missing), p.Decision.ID, missing[0]))
	}
	note := ""
	if len(notes) > 0 {
		note = " (" + strings.Join(notes, "; ") + ")"
	}
	return fmt.Sprintf("- %s [%s] %s%s", p.Decision.ID, p.Decision.Force, render.FirstLine(p.Decision.Statement), note)
}

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = fmt.Sprint(x)
	}
	return strings.Join(s, ", ")
}

func (h *handler) afterRead(s *session.State, t fileTarget) *output {
	var lines []string
	for _, d := range pending(t) {
		if s.Notified(d.Decision.ID, d.hash) {
			continue
		}
		s.Notify(d.Decision.ID, d.hash)
		lines = append(lines, d.line(s))
	}
	var b strings.Builder
	if len(lines) > 0 {
		fmt.Fprintf(&b, "Chroniclr: recorded decisions cover %s:\n%s\n", t.display(), strings.Join(lines, "\n"))
		b.WriteString("Run `chroniclr explain <ID>` to see why a decision was made, what was rejected and what would justify revisiting it.")
	}
	appendProblems(&b, s, t.corpus)
	if b.Len() == 0 {
		return nil
	}
	return addContext("PostToolUse", b.String())
}

func (h *handler) beforeEdit(s *session.State, t fileTarget) *output {
	var missing []pendingDecision
	for _, d := range pending(t) {
		if d.Decision.Force.MustExplain() && !s.Explained(d.Decision.ID, d.hash) {
			missing = append(missing, d)
			s.Notify(d.Decision.ID, d.hash)
		}
	}
	if len(missing) == 0 {
		return nil // leave the permission decision to Claude Code
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Chroniclr: this edit to %s falls under decisions you have not read in the current context:\n", t.display())
	for _, d := range missing {
		b.WriteString(d.line(s) + "\n")
	}
	b.WriteString("Run `chroniclr explain <ID>` for each one as a command of its own, with nothing piped or chained, and read every page it has; then retry the edit. ")
	b.WriteString("You are asked to know these decisions, not to obey them blindly: if you conclude one no longer holds, say so and why.")
	return deny(b.String())
}

// afterBash counts a page of an explanation as received when the command's
// output is exactly that page with its receipt.
func (h *handler) afterBash() (*output, error) {
	r, ok := render.ParseReceipt(h.input.bashStdout())
	if !ok {
		return nil, nil
	}
	return h.update(true, func(s *session.State) *output {
		s.Receive(r.DecisionID, r.ContentHash, r.Page, r.Pages)
		return nil
	})
}

// appendProblems tells the agent once per context about errors in a corpus.
func appendProblems(b *strings.Builder, s *session.State, c *corpus.Corpus) {
	errs := c.Errors()
	if len(errs) == 0 || !s.Warn(c.Root) {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(b, "Chroniclr: the decision records have %d problem(s), such as unreadable files or decisions that contradict each other. Decisions involved say so when explained; run `chroniclr validate` for the list.", len(errs))
}
