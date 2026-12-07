package claudecode

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
)

// The hooks are checked against what they promise, over random sequences
// of what agents and the user do, rather than case by case:
//
//   - changes: the changes not settled are exactly those observed since
//     they were last settled.
//   - reach: a shell command tells the agent every required decision
//     covering a change that it has not read and was not told in this
//     window, or at least one of them when they do not all fit; the end
//     of a turn that asks does the same for those nobody read.
//   - once: no check tells an agent the same decision twice in a window.
//   - settle: a tree is settled only when it was observed, while every
//     record can be read, and only when each required decision covering
//     its changes was read or named at the end of a turn, and each binding
//     one beyond them reached the main agent.
//   - ask: the first end of a turn asks while code changes are kept.
//   - problems: each agent working on changes is told once each time a
//     record breaks; a record fixed and broken again breaks again.
//   - unobserved: every shell command and end of a turn says that work
//     goes unobserved while an observation fails, and that it went
//     unobserved after a tree was recorded afresh following a failure,
//     until an end of a turn that settles the tree.
//
// The agents reach the repository by any path that leads to it: as it is,
// through a link to it or to a directory in it, or in another case where
// the file system takes the two for one; they work from outside it, in it
// or through such a link; and a link they went through may later lead to
// another repository. Every promise holds of the repository whatever path
// reached it, and the other repository's changes are never its own.
//
// Observation itself can fail: Git cannot read a broken index. A tree that
// could not be recorded is recorded at the next observation that can, and
// compared from then on; so is one recorded afresh at a prompt.
//
// A window runs from one settling of the tree to the next. The model below
// keeps what the test did; it shares nothing with the hooks' state but the
// corpus resolution.
//
// By default it makes one short run, to keep the package's tests fast;
// CHRONICLR_MODEL_RUNS=<runs>x<steps> makes more and longer ones, as CI
// does on every system, which reach the sequences some defects need.
func TestHooksKeepTheirPromisesOverRandomWork(t *testing.T) {
	t.Parallel()
	runs, steps := 1, 30
	if v := os.Getenv("CHRONICLR_MODEL_RUNS"); v != "" {
		if _, err := fmt.Sscanf(v, "%dx%d", &runs, &steps); err != nil {
			t.Fatalf("CHRONICLR_MODEL_RUNS=%q: %v", v, err)
		}
	}
	for seed := range runs {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			runModel(t, rand.New(rand.NewSource(int64(seed))), steps)
		})
	}
}

var decisionIDs = regexp.MustCompile(`D-[0-9A-Z]{12}`)

const (
	// brokenRecord is a record file that cannot be read when present.
	brokenRecord = ".chroniclr/decisions/D-0000000000X1.yaml"
	// unloadable, when present, is a file where the directory of
	// withdrawals belongs: no withdrawal is known, so neither is whether a
	// decision found is in effect.
	unloadable = ".chroniclr/withdrawals"
)

var modelFiles = []string{"src/ast/Node.java", "src/util/Strings.java", "src/hot0/A.java", "src/hot1/A.java", "src/hot2/A.java"}

// hotDecisions writes, for each of three directories, more binding
// decisions than one edit requires, with statements long enough that the
// required reading of all three does not fit in one notice.
func hotDecisions(t *testing.T, root string) {
	for g := range 3 {
		for i := range render.MaxRequired + 1 {
			id := fmt.Sprintf("D-%06d%06d", g+1, i)
			q := fmt.Sprintf("Q-%06d%06d", g+1, i)
			mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
			d := newDecision(id, decision.ForceRequired, fmt.Sprintf("src/hot%d/**", g))
			d.Question, d.Statement = q, "statement "+id+" "+strings.Repeat("with words that take room ", 10)
			mustCreate(t, root, id, d)
		}
	}
}

type model struct {
	t        *testing.T
	root     string            // the repository
	cwd      string            // where the agents work
	inside   bool              // whether cwd leads to the repository
	ways     []string          // paths that lead to root now, as agents write them
	alias    string            // a link to root, or to another repository later; "" if none
	content  map[string]string // what each file holds now; "" is absent
	observed map[string]string // what it held at the last observation
	changed  map[string]bool   // observed to change and not settled
	// Readings of agents with a context, and what each agent that ended
	// since the changes were last settled held when it ended.
	live, window map[string]map[string]bool
	toldShell    map[string]map[string]bool // per agent, in the window
	namedAtStop  map[string]bool            // in the window
	knownMain    map[string]bool            // every ID shown or named to the main agent
	prompted     bool
	writes       int
	corpus       *corpus.Corpus // as recorded; the test changes no decision
	// Git's index: broken or not, its bytes, and whether the tree is
	// recorded.
	gitBroken, met bool
	index          []byte
	// Whether the last attempt to observe failed, and whether work went
	// unobserved since the tree was last settled.
	failed, gap bool
	// Breakings of the record: which one this is, whether a hook has read
	// the records since it was fixed, and the breaking each agent was told.
	breaking   int
	fixSeen    bool
	toldBroken map[string]int
}

func runModel(t *testing.T, r *rand.Rand, steps int) {
	root := gitFixture(t)
	hotDecisions(t, root)
	c := corpus.Load(root)
	m := &model{t: t, root: root,
		content: map[string]string{"src/ast/Node.java": head["src/ast/Node.java"], "src/util/Strings.java": head["src/util/Strings.java"]},
		changed: map[string]bool{}, live: map[string]map[string]bool{}, window: map[string]map[string]bool{},
		toldShell: map[string]map[string]bool{}, namedAtStop: map[string]bool{}, knownMain: map[string]bool{},
		corpus: c, met: true, toldBroken: map[string]int{},
	}
	var err error
	if m.index, err = os.ReadFile(filepath.Join(root, ".git", "index")); err != nil {
		t.Fatal(err)
	}
	m.rebase()
	m.ways = waysTo(t, root, &m.alias)
	// The agents work from outside the repository, which they reach with
	// --root, as a background subagent may in another repository, or in it
	// by any path that leads there.
	m.cwd = canonicalTemp(t)
	if r.Intn(2) == 0 {
		m.cwd, m.inside = m.ways[r.Intn(len(m.ways))], true
	}
	fire(t, m.cwd, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	prompt(t, m.cwd)
	preShell(t, m.cwd, nil, "cat "+m.spell(r, "src/util/Strings.java"))
	agents := []string{"", "s1", "s2"}
	files := append(modelFiles, brokenRecord, unloadable)
	all, _ := m.coverage(true)
	ids := sortedKeys(all)
	log := []string{"working in " + m.cwd + ", the repository at " + root}
	defer func() {
		if t.Failed() {
			t.Logf("events:\n%s", strings.Join(log, "\n"))
		}
	}()
	for range steps {
		agent := agents[r.Intn(len(agents))]
		switch k := r.Intn(10); {
		case k < 3:
			f := files[r.Intn(len(files))]
			text := []string{"", "class X {}\n", "a", "b"}[r.Intn(4)]
			if f == brokenRecord && text != "" {
				text = ": : :"
			}
			if f == unloadable && text != "" {
				text = "not a directory"
			}
			log = append(log, fmt.Sprintf("write %s %q", f, text))
			m.write(f, text)
		case k < 5:
			// A command naming a file by a path that leads to it.
			command := "cat " + m.spell(r, modelFiles[r.Intn(len(modelFiles))])
			if m.alias != "" && r.Intn(8) == 0 {
				other := gitFixture(t)
				os.Remove(m.alias)
				os.Symlink(other, m.alias)
				m.ways = slices.DeleteFunc(m.ways, func(w string) bool { return strings.HasPrefix(w, m.alias) })
				command = "cat " + filepath.Join(m.alias, "src/util/Strings.java")
				log = append(log, "the link to the repository now leads to another")
			}
			log = append(log, "shell by "+agentName(agent)+": "+command)
			preShell(t, m.cwd, map[string]any{"agent_id": agent}, command)
			m.shellCommand(agent, "", command)
		case k < 6:
			// Mostly a decision that bears on the changes, as agents read.
			id := ids[r.Intn(len(ids))]
			if covering, _ := m.coverage(false); len(covering) > 0 && r.Intn(4) > 0 {
				keys := sortedKeys(covering)
				id = keys[r.Intn(len(keys))]
			}
			log = append(log, "explain "+id+" by "+agentName(agent))
			m.shell(agent, id)
		case k < 7:
			if agent == "" {
				continue
			}
			log = append(log, "end of "+agent)
			fire(t, m.cwd, map[string]any{"hook_event_name": "SubagentStop", "agent_id": agent})
			m.observe()
			for id := range m.live[agent] {
				add(m.window, agent, id)
			}
			delete(m.live, agent)
			delete(m.toldShell, agent)
			delete(m.toldBroken, agent)
		case k < 8:
			log = append(log, "stop")
			m.stop()
		case k < 9:
			log = append(log, "prompt")
			_, raw := fire(t, m.cwd, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"})
			m.heard("", raw, false)
			m.met = !m.gitBroken
			if m.met {
				m.rebase()
			} else {
				m.failed = true
			}
			m.prompted = false
		case k < 10 && r.Intn(3) == 0:
			m.gitBroken = !m.gitBroken
			index := m.index
			if m.gitBroken {
				index = []byte("not an index")
			}
			log = append(log, fmt.Sprintf("git index broken: %v", m.gitBroken))
			if err := os.WriteFile(filepath.Join(root, ".git", "index"), index, 0o644); err != nil {
				t.Fatal(err)
			}
		default:
			log = append(log, "compaction of "+agentName(agent))
			o, _ := fire(t, m.cwd, map[string]any{"hook_event_name": "SessionStart", "source": "compact", "agent_id": agent})
			delete(m.live, agent)
			delete(m.toldShell, agent)
			delete(m.toldBroken, agent)
			m.heard(agent, o.HookSpecificOutput.AdditionalContext, true)
			if agent == "" {
				m.namedAtStop, m.knownMain = map[string]bool{}, map[string]bool{}
			}
		}
		m.checkChanges()
		if t.Failed() {
			return
		}
	}
}

// write writes text to rel, or removes it for "". A file that holds what
// HEAD holds is clean, and a file that is absent is absent, however they
// got there; any other write is a new version, even of the same bytes,
// since its change time moves.
func (m *model) write(rel, text string) {
	m.writes++
	if text == "" && m.content[rel] == "" {
		return // already absent
	}
	if rel == brokenRecord && m.content[rel] == "" && m.fixSeen {
		m.breaking++
		m.fixSeen = false
	}
	if text == "" {
		os.Remove(filepath.Join(m.root, rel))
	} else {
		write(m.t, m.root, rel, text)
	}
	if text == head[rel] || text == "" { // absent is one state, however it came about
		m.content[rel] = text
	} else {
		m.content[rel] = fmt.Sprintf("%s#%d", text, m.writes)
	}
}

// head is what HEAD holds; "" is absent.
var head = map[string]string{"src/ast/Node.java": "class X {}\n", "src/util/Strings.java": "class X {}\n"}

// rebase is a prompt recording the trees again. After a failure, what
// changed until then is not known.
func (m *model) rebase() {
	m.gap = m.gap || m.failed
	m.failed = false
	m.observed = map[string]string{}
	for f, c := range m.content {
		m.observed[f] = c
	}
}

// observe is an observation of the tree, and reports whether it compared.
func (m *model) observe() bool {
	switch {
	case m.gitBroken:
		m.failed = true
		return false
	case !m.met:
		m.met = true
		m.rebase()
		return false
	}
	for f, c := range m.content {
		if c != m.observed[f] {
			m.changed[f] = true
		}
		m.observed[f] = c
	}
	m.failed = false
	return true
}

// unobserved checks that out says work goes or went unobserved exactly
// when it does.
func (m *model) unobserved(out string) {
	if told, want := strings.Contains(out, UnobservedHeading), m.failed || m.gap; told != want {
		m.t.Errorf("unobserved: told %v, want %v (failed %v, gap %v):\n%s", told, want, m.failed, m.gap, out)
	}
}

// codeChanged reports whether changes to code are kept.
func (m *model) codeChanged() bool {
	for f := range m.changed {
		if !corpus.InCorpusDir(f) {
			return true
		}
	}
	return false
}

// incomplete reports whether the decisions found may not be all of them.
func (m *model) incomplete() bool {
	return m.content[brokenRecord] != "" || m.content[unloadable] != ""
}

// problems checks what an agent was told of a broken record. A hook that
// checks changes reads the records, and so sees them fixed.
func (m *model) problems(agent, out string) {
	if len(m.changed) > 0 && m.content[brokenRecord] == "" {
		m.fixSeen = true
	}
	// The promise is checked for the broken file; the directory of
	// withdrawals may be told with it.
	told := strings.Contains(out, brokenRecord+" could not be read")
	switch {
	case told && m.toldBroken[agent] == m.breaking+1:
		m.t.Errorf("problems: %s was told again of a breaking it knows:\n%s", agentName(agent), out)
	case !told && m.content[brokenRecord] != "" && m.codeChanged() && m.toldBroken[agent] != m.breaking+1 && len(out)+600 < newNotice().limit:
		m.t.Errorf("problems: %s was not told the record broke:\n%s", agentName(agent), out)
	}
	if told {
		m.toldBroken[agent] = m.breaking + 1
	}
}

// heard keeps that agent was told the record broke, by a hook that tells
// the problems of the corpus the agents work in, at the start of a context
// or at a prompt, which promises nothing of it. Working in the repository,
// the start of a context reads its records (loads), and so sees them
// fixed.
func (m *model) heard(agent, out string, loads bool) {
	if loads && m.inside && m.content[brokenRecord] == "" {
		m.fixSeen = true
	}
	if strings.Contains(out, brokenRecord+" could not be read") {
		m.toldBroken[agent] = m.breaking + 1
	}
}

// coverage returns the required decisions covering the changed files, or
// every file, and the binding ones beyond them.
func (m *model) coverage(every bool) (required, beyond map[string]bool) {
	required, beyond = map[string]bool{}, map[string]bool{}
	for _, f := range modelFiles {
		if !every && !m.changed[f] {
			continue
		}
		ds, _ := pending(fileTarget{corpus: m.corpus, rels: []string{f}}, map[string]string{})
		req, more := requiredReading(ds, render.MaxRequired)
		for _, d := range req {
			required[d.Decision.ID] = true
		}
		for _, d := range more {
			beyond[d.Decision.ID] = true
		}
	}
	return required, beyond
}

func (m *model) readByAnyone(id string) bool {
	for _, read := range []map[string]map[string]bool{m.live, m.window} {
		for _, ids := range read {
			if ids[id] {
				return true
			}
		}
	}
	return false
}

// section returns the IDs listed under heading, up to its instructions.
func section(out, heading string) []string {
	i := strings.Index(out, heading)
	if i < 0 {
		return nil
	}
	s := out[i:]
	if j := strings.Index(s, "\nRun `"); j >= 0 {
		s = s[:j]
	}
	seen := map[string]bool{}
	for _, id := range decisionIDs.FindAllString(s, -1) { // a line can name an ID twice
		seen[id] = true
	}
	return sortedKeys(seen)
}

// cut reports whether the list under heading was cut short, in any of
// the ways notice.list says so.
func cut(out, heading string) bool {
	i := strings.Index(out, heading)
	return i >= 0 && strings.Contains(out[i:], "\n- … and ")
}

func add(m map[string]map[string]bool, k, v string) {
	if m[k] == nil {
		m[k] = map[string]bool{}
	}
	m[k][v] = true
}

// waysTo returns the paths that lead to root: root itself and, where the
// system has them, a link to it, a link to a directory in it followed by
// the rest of the path, and root in another case. alias is set to the
// link to root.
func waysTo(t *testing.T, root string, alias *string) []string {
	ways := []string{root}
	if runtime.GOOS != "windows" { // links need a privilege there
		links := canonicalTemp(t)
		*alias = filepath.Join(links, "repo")
		if os.Symlink(root, *alias) == nil {
			ways = append(ways, *alias)
		}
		if into := filepath.Join(links, "src"); os.Symlink(filepath.Join(root, "src"), into) == nil {
			ways = append(ways, into+string(filepath.Separator)+"..")
		}
	}
	upper := filepath.Join(strings.ToUpper(filepath.Dir(root)), filepath.Base(root))
	if a, err := os.Stat(root); err == nil {
		if b, err := os.Stat(upper); err == nil && os.SameFile(a, b) && upper != root {
			ways = append(ways, upper)
		}
	}
	return ways
}

// spell returns a path that leads to rel in the repository, by any way
// there is.
func (m *model) spell(r *rand.Rand, rel string) string {
	return filepath.Join(m.ways[r.Intn(len(m.ways))], rel)
}

func (m *model) shell(agent, explain string) {
	m.shellCommand(agent, explain, "chroniclr explain x")
}

func (m *model) shellCommand(agent, explain, command string) {
	stdout := ""
	if explain != "" {
		stdout = summary(m.t, m.root, explain)
		add(m.live, agent, explain)
	}
	out := shell(m.t, m.cwd, map[string]any{"agent_id": agent}, command, stdout)
	m.observe()
	m.unobserved(out)
	m.problems(agent, out)
	if agent == "" {
		for _, id := range decisionIDs.FindAllString(out, -1) {
			m.knownMain[id] = true
		}
	}
	told := section(out, ShellChangeHeading)
	for _, id := range told {
		if m.toldShell[agent][id] {
			m.t.Errorf("once: %s was told %s again:\n%s", agentName(agent), id, out)
		}
		add(m.toldShell, agent, id)
	}
	if m.incomplete() {
		return // what was found may be incomplete
	}
	required, _ := m.coverage(false)
	var left []string
	for id := range required {
		if !m.live[agent][id] && !m.toldShell[agent][id] {
			left = append(left, id)
		}
	}
	if len(left) > 0 && (len(told) == 0 || !cut(out, ShellChangeHeading)) {
		m.t.Errorf("reach: %s was not told %v:\n%s", agentName(agent), left, out)
	}
}

func (m *model) stop() {
	o := stop(m.t, m.cwd)
	observed := m.observe()
	m.unobserved(o.Reason + o.SystemMessage)
	if m.prompted {
		if o.Decision != "" {
			m.t.Errorf("asked twice: %+v", o)
		}
		return
	}
	if m.codeChanged() && o.Decision != "block" {
		m.t.Errorf("ask: code changes are kept, but the end of the turn did not ask")
	}
	m.prompted = o.Decision == "block"
	if m.prompted {
		m.problems("", o.Reason)
	}
	for _, id := range decisionIDs.FindAllString(o.Reason, -1) {
		m.knownMain[id] = true
	}
	named := section(o.Reason, StopChangeHeading)
	for _, id := range named {
		if m.namedAtStop[id] {
			m.t.Errorf("once: the end of a turn named %s again:\n%s", id, o.Reason)
		}
		m.namedAtStop[id] = true
	}
	required, beyond := m.coverage(false)
	if !m.incomplete() && m.prompted {
		var left []string
		for id := range required {
			if !m.readByAnyone(id) && !m.namedAtStop[id] {
				left = append(left, id)
			}
		}
		if len(left) > 0 && (len(named) == 0 || !cut(o.Reason, StopChangeHeading)) {
			m.t.Errorf("reach: the end of a turn did not name %v:\n%s", left, o.Reason)
		}
	}
	if len(m.changed) == 0 && observed {
		m.gap = false // settled with nothing to check
	}
	if len(m.changed) == 0 || len(m.stateChanged()) > 0 {
		return
	}
	// Settled.
	if !observed {
		m.t.Errorf("settle: settled a tree that was not observed")
	}
	if m.incomplete() && len(required)+len(beyond) > 0 {
		m.t.Errorf("settle: settled changes to code while the records could not all be read")
	}
	for id := range required {
		if !m.readByAnyone(id) && !m.namedAtStop[id] {
			m.t.Errorf("settle: settled with %s neither read nor named", id)
		}
	}
	for id := range beyond {
		if !m.knownMain[id] {
			m.t.Errorf("settle: settled with %s beyond the required ones untold", id)
		}
	}
	m.changed, m.gap = map[string]bool{}, false
	m.window, m.toldShell, m.namedAtStop = map[string]map[string]bool{}, map[string]map[string]bool{}, map[string]bool{}
}

func (m *model) stateChanged() []string {
	var out []string
	session.Update(sessionID(m.t), false, func(s *session.State) error {
		out = s.Work.Changed(s.Root(m.root))
		return nil
	})
	return out
}

func (m *model) checkChanges() {
	if got, want := m.stateChanged(), sortedKeys(m.changed); strings.Join(got, ",") != strings.Join(want, ",") {
		m.t.Errorf("changes: kept %v, observed %v", got, want)
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func agentName(a string) string {
	if a == "" {
		return "the main agent"
	}
	return a
}
