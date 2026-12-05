package claudecode

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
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
	root, err := corpus.FindRoot(input.Cwd)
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
	case "PostToolUse":
		switch {
		case in.ToolName == "Read":
			return h.afterRead()
		case in.ToolName == "Bash":
			h.afterBash()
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
	n := len(h.corpus.Decisions)
	if n == 0 && len(h.corpus.Problems) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "This repository records design decisions with Chroniclr (%d decisions). ", n)
	b.WriteString("When a decision covers code you work on, you will be told; run `chroniclr explain <ID>` to read its context before changing that code.")
	h.appendProblems(&b)
	return addContext("SessionStart", b.String())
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
	b.WriteString("Run `chroniclr explain <ID>` for each one, then retry the edit. ")
	b.WriteString("You are asked to know these decisions, not to obey them blindly: if you conclude one no longer holds, say so and why.")
	return deny(b.String())
}

func (h *handler) afterBash() {
	for _, r := range render.ParseReceipts(h.input.bashStdout()) {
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
