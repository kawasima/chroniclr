package claudecode

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
)

var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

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
	root, err := findRoot(&input)
	if err != nil {
		return nil // not a Chroniclr repository
	}
	c, err := corpus.Load(root)
	if err != nil {
		return err
	}
	h := &handler{input: &input, corpus: c}
	var result *output
	err = session.Update(root, input.SessionID, func(s *session.State) error {
		h.state = s
		result = h.dispatch()
		return nil
	})
	if err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	return json.NewEncoder(out).Encode(result)
}

// findRoot locates the corpus for the file a tool acts on, falling back to
// the working directory, so an agent that changed directory is still covered.
func findRoot(in *Input) (string, error) {
	if p := in.filePath(); p != "" {
		if !filepath.IsAbs(p) {
			p = filepath.Join(in.Cwd, p)
		}
		if root, err := corpus.FindRoot(nearestDir(filepath.Dir(p))); err == nil {
			return root, nil
		}
	}
	return corpus.FindRoot(in.Cwd)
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

type handler struct {
	input  *Input
	corpus *corpus.Corpus
	state  *session.State
}

func (h *handler) dispatch() *output {
	in := h.input
	switch in.HookEventName {
	case "SessionStart":
		return h.sessionStart()
	case "UserPromptSubmit":
		h.state.Turn = session.Turn{}
	case "Stop":
		return h.beforeStop()
	case "PostToolUse":
		switch {
		case in.ToolName == "Read":
			return h.afterRead()
		case in.ToolName == "Bash":
			h.afterBash()
		case editTools[in.ToolName]:
			h.afterEdit()
		}
	case "PreToolUse":
		if editTools[in.ToolName] {
			return h.beforeEdit()
		}
	}
	return nil
}

func (h *handler) sessionStart() *output {
	if h.input.Source == "compact" || h.input.Source == "clear" {
		h.state.NextEpoch()
	}
	var b strings.Builder
	current := 0
	var repoWide []string
	for _, id := range sortedDecisionIDs(h.corpus) {
		d := h.corpus.Decisions[id]
		if h.corpus.Status(id).Lifecycle != corpus.Current {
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
	h.appendProblems(&b)
	return addContext("SessionStart", b.String())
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

// afterEdit notes that this turn changed code in the repository.
func (h *handler) afterEdit() {
	path := h.input.filePath()
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(h.input.Cwd, path)
	}
	if rel, ok := corpus.RelPath(h.corpus.Root, path); ok && !strings.HasPrefix(rel, corpus.DirName+"/") {
		h.state.Turn.Edited = true
	}
}

// StopChecklist is returned once per turn in which code was edited.
const StopChecklist = `Before you finish, check whether this turn produced design knowledge that later sessions will need. Chroniclr keeps it; the code alone will not.
- Did you settle a question the code will not explain by itself? Record it with ` + "`chroniclr record`" + ` (and ` + "`chroniclr question record`" + ` for a new question).
- Did you replace or drop a recorded decision? Use ` + "`chroniclr supersede <ID>`" + ` or ` + "`chroniclr withdraw <ID>`" + `.
- Did you reject an option worth remembering? Put it in the decision's options with rejectedBecause.
- Did you go ahead on an assumption you have not verified? Record it as a claim with "assumed": true and verifyBy.
If none applies, say so in one line and stop. Do not invent a decision to satisfy this check.`

// beforeStop asks once per turn, and only after code was edited, whether
// anything should be recorded. The turn flags, not stop_hook_active, make
// sure it asks at most once.
func (h *handler) beforeStop() *output {
	t := &h.state.Turn
	if !t.Edited || t.Prompted {
		return nil
	}
	t.Prompted = true
	return &output{Decision: "block", Reason: StopChecklist}
}

// pending returns the decisions covering the tool's file, with the content
// hash the agent would receive from explain now.
func (h *handler) pending() (string, []pendingDecision) {
	path := h.input.filePath()
	if path == "" {
		return "", nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(h.input.Cwd, path)
	}
	rel, ok := corpus.RelPath(h.corpus.Root, path)
	if !ok || strings.HasPrefix(rel, corpus.DirName+"/") {
		return "", nil
	}
	var out []pendingDecision
	for _, m := range query.Resolve(h.corpus, rel) {
		e, err := query.Explain(h.corpus, m.Decision.ID)
		if err != nil {
			continue
		}
		out = append(out, pendingDecision{m, e.ContentHash(), len(e.Status.Warnings) > 0})
	}
	return rel, out
}

type pendingDecision struct {
	query.Match
	hash     string
	warnings bool
}

func (p pendingDecision) line() string {
	note := ""
	if p.warnings {
		note = " (has warnings; explain shows them)"
	}
	return fmt.Sprintf("- %s [%s] %s%s", p.Decision.ID, p.Decision.Force, render.FirstLine(p.Decision.Statement), note)
}

func (h *handler) afterRead() *output {
	rel, ds := h.pending()
	var lines []string
	for _, d := range ds {
		if h.state.Notified(d.Decision.ID, d.hash) {
			continue
		}
		h.state.Mark(d.Decision.ID, d.hash, session.Notified)
		lines = append(lines, d.line())
	}
	var b strings.Builder
	if len(lines) > 0 {
		fmt.Fprintf(&b, "Chroniclr: recorded decisions cover %s:\n%s\n", rel, strings.Join(lines, "\n"))
		b.WriteString("Run `chroniclr explain <ID>` to see why a decision was made, what was rejected and what would justify revisiting it.")
	}
	h.appendProblems(&b)
	if b.Len() == 0 {
		return nil
	}
	return addContext("PostToolUse", b.String())
}

func (h *handler) beforeEdit() *output {
	rel, ds := h.pending()
	var missing []pendingDecision
	for _, d := range ds {
		if d.Decision.Force.MustExplain() && !h.state.Explained(d.Decision.ID, d.hash) {
			missing = append(missing, d)
			h.state.Mark(d.Decision.ID, d.hash, session.Notified)
		}
	}
	if len(missing) == 0 {
		return nil // leave the permission decision to Claude Code
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Chroniclr: this edit to %s falls under decisions you have not read in the current context:\n", rel)
	for _, d := range missing {
		b.WriteString(d.line() + "\n")
	}
	b.WriteString("Run `chroniclr explain <ID>` for each one, as a command of its own with nothing piped or chained, then retry the edit. ")
	b.WriteString("You are asked to know these decisions, not to obey them blindly: if you conclude one no longer holds, say so and why.")
	return deny(b.String())
}

func (h *handler) afterBash() {
	if r, ok := render.ParseReceipt(h.input.bashStdout()); ok {
		h.state.Mark(r.DecisionID, r.ContentHash, session.Explained)
	}
}

// appendProblems warns about unreadable corpus files once per context epoch.
func (h *handler) appendProblems(b *strings.Builder) {
	if len(h.corpus.Problems) == 0 || h.state.ProblemsWarned {
		return
	}
	h.state.ProblemsWarned = true
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(b, "Chroniclr: %d record file(s) could not be loaded and are ignored; run `chroniclr validate` for details.", len(h.corpus.Problems))
}
