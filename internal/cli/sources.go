package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/intake"
	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/source"
)

// work gathers what intake needs of the corpus the command works on,
// loaded with load (loadCorpus).
func work(env Env, load func(root string) *corpus.Corpus) (*intake.Work, error) {
	c, err := loadCorpus(env, load)
	if err != nil {
		return nil, err
	}
	return intake.Open(context.Background(), c, env.Now())
}

func runSources(env Env, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "pending":
			return runSourcesPending(env, args[1:])
		case "read":
			return runSourcesRead(env, reorder(args[1:]))
		}
	}
	return errors.New("usage: chroniclr sources pending [--json] | chroniclr sources read <source or locator> [--page N]")
}

func runSourcesPending(env Env, args []string) error {
	fl := newFlags("sources pending", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	offline := fl.Bool("offline", false, "survey the cache only; run no adapter")
	if err := fl.Parse(args); err != nil {
		return err
	}
	w, err := work(env, corpus.LoadCached)
	if err != nil {
		return err
	}
	if !w.InUse() {
		fmt.Fprintf(env.Stdout, "This corpus uses no outside source: %s names none.\n", render.Word(corpus.DirName+"/"+corpus.ConfigFile))
		return nil
	}
	a := w.Access()
	var problems []string
	for _, k := range w.Kinds() {
		if _, ok := a.Adapters[k]; !ok && len(a.Scopes(k)) > 0 {
			problems = append(problems, fmt.Sprintf("%s cannot be observed: no adapter (chroniclr-source-%s is not on PATH)", k, k))
		}
	}
	var current []source.Reference
	if *offline {
		var cached map[string]source.Description
		if cc, err := w.Store.Corpus(w.Identity); err == nil {
			cached = cc.Descriptions
		}
		if current, err = w.CurrentWork(cached); err != nil {
			problems = append(problems, fmt.Sprintf("current work could not be read: %v", err))
		}
	} else {
		var more []string
		current, more = w.Refresh(context.Background(), a)
		problems = append(problems, more...)
	}
	if w.Identity == "" {
		problems = append(problems, "the repository's origin cannot be established, so no source is permitted by default")
	}
	r := w.Survey(current)
	r.Problems = append(problems, r.Problems...)
	if *asJSON {
		return writeJSON(env.Stdout, r)
	}
	inv := invocationAt(env, w.Corpus.Root)
	_, err = io.WriteString(env.Stdout, pendingText(r, inv))
	return err
}

func pendingText(r intake.Report, inv render.Invocation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Sources: %d pending, %d unresolved, %d unknown, %d deferred, %d not authorized\n",
		r.Count(intake.Due), r.Count(intake.Unresolved), r.Count(intake.Unknown), r.Count(intake.Deferred), r.Count(intake.NotAuthorized))
	for _, st := range []intake.Status{intake.Due, intake.Unresolved, intake.Unknown, intake.Deferred, intake.NotAuthorized} {
		if r.Count(st) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n", strings.ToUpper(string(st[:1]))+string(st[1:]))
		for _, e := range r.Entries {
			if e.Status == st {
				b.WriteString("- " + entryLine(e) + "\n")
			}
		}
	}
	if len(r.Problems) > 0 {
		b.WriteString("\n## Incomplete\n\nThis answer is incomplete:\n\n")
		for _, p := range r.Problems {
			b.WriteString("- " + plain.OneLine(p) + "\n")
		}
	}
	if r.Count(intake.Due)+r.Count(intake.Unresolved)+r.Count(intake.Unknown) > 0 {
		fmt.Fprintf(&b, "\nRead each with `%s <source>`, record what came of it, then `%s` with the examination as JSON on stdin.\n",
			inv.Cmd("sources", "read"), inv.Cmd("examine"))
	}
	return b.String()
}

// entryLine is an entry as one line.
func entryLine(e intake.Entry) string {
	s := plain.Line(e.Name())
	if e.Source != "" && e.Source != e.Name() {
		s += " (" + plain.Line(e.Source) + ")"
	}
	s += ": " + plain.Line(e.Reason)
	if !e.DueAt.IsZero() && e.Status == intake.Deferred {
		s += "; due " + e.DueAt.UTC().Format(time.RFC3339)
	}
	if e.Current {
		s += "; current work refers to it"
	}
	return s
}

func runSourcesRead(env Env, args []string) error {
	fl := newFlags("sources read", env.Stderr)
	revision := fl.String("revision", "", "show the snapshot kept at this revision instead of reading the source")
	page := pageFlags(fl, 1, "show this page of the source")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() != 1 {
		return errors.New("usage: chroniclr sources read <source or locator> [--page N]")
	}
	ref := fl.Arg(0)
	w, err := work(env, corpus.LoadCached)
	if err != nil {
		return err
	}
	kind := source.KindOf(ref)
	if _, ok := w.Config.Sources[kind]; !ok {
		return fmt.Errorf("%s is not a kind of source this corpus uses: %s names %s", render.Word(kind),
			render.Word(corpus.DirName+"/"+corpus.ConfigFile), cmpOr(strings.Join(w.Kinds(), ", "), "none"))
	}
	a := w.Access()
	var s source.Snapshot
	if *revision != "" {
		var ok bool
		if s, ok, err = w.Kept(a, ref, *revision); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("no snapshot of %s at %s is kept; read it again without --revision", ref, *revision)
		}
	} else {
		if s, err = w.Read(context.Background(), a, ref, source.Known{}); err != nil {
			return err
		}
	}
	inv := invocationAt(env, w.Corpus.Root)
	heading := "# Source " + plain.Line(s.Source)
	text, _, err := render.Page(heading, snapshotText(w.Corpus, a, s), page(), inv, "sources", "read", s.Source, "--revision", s.Revision)
	if err != nil {
		return err
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// snapshotText shows a snapshot whole, after what the corpus already holds
// of the source and what changed since its heads were examined.
func snapshotText(c *corpus.Corpus, a *source.Access, s source.Snapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Locator: %s\nScope: %s\nRevision: %s\n",
		plain.Line(s.Locator), plain.Line(s.Scope), plain.Line(s.Revision))
	if t := source.LastChange(s.Items); !t.IsZero() {
		fmt.Fprintf(&b, "Changed: %s\n", t.UTC().Format(time.RFC3339))
	}
	heads := intake.Heads(c, s.Source)
	if len(heads) == 0 {
		b.WriteString("Heads: none; the source was never examined, so previous is empty.\n")
	} else {
		var hs []string
		for _, h := range heads {
			hs = append(hs, h.ID)
		}
		fmt.Fprintf(&b, "Heads: %s; name them all in previous.\n", strings.Join(hs, ", "))
	}
	if rs := intake.RecordsOf(c, s.Source); len(rs) > 0 {
		fmt.Fprintf(&b, "Records earlier examinations named: %s\n", strings.Join(rs, ", "))
	}
	if len(s.References) > 0 {
		fmt.Fprintf(&b, "References: %s\n", plain.Line(strings.Join(s.References, ", ")))
	}
	for _, h := range heads {
		if h.Revision == s.Revision {
			fmt.Fprintf(&b, "Since %s: nothing changed.\n", h.ID)
			continue
		}
		old, ok, err := a.Kept(s.Source, h.Revision, "")
		if err != nil || !ok {
			fmt.Fprintf(&b, "Since %s: the snapshot it examined is not kept, so what changed cannot be shown.\n", h.ID)
			continue
		}
		fmt.Fprintf(&b, "Since %s: %s\n", h.ID, changes(old.Items, s.Items))
	}
	for _, it := range s.Items {
		fmt.Fprintf(&b, "\n## %s", plain.Line(it.ID))
		if it.Author != "" {
			fmt.Fprintf(&b, " by %s", plain.Line(it.Author))
		}
		if !it.ChangedAt.IsZero() {
			fmt.Fprintf(&b, ", %s", it.ChangedAt.UTC().Format(time.RFC3339))
		}
		if it.URL != "" {
			fmt.Fprintf(&b, " (%s)", plain.Line(it.URL))
		}
		b.WriteString("\n\n" + plain.Text(it.Text) + "\n")
	}
	return b.String()
}

// changes says which items were added, changed and removed from old to now.
func changes(old, now []source.Item) string {
	before := map[string]source.Item{}
	for _, it := range old {
		before[it.ID] = it
	}
	var added, changed, removed []string
	for _, it := range now {
		o, ok := before[it.ID]
		switch {
		case !ok:
			added = append(added, it.ID)
		case o.Text != it.Text || o.Author != it.Author:
			changed = append(changed, it.ID)
		}
		delete(before, it.ID)
	}
	for id := range before {
		removed = append(removed, id)
	}
	slices.Sort(removed)
	var parts []string
	for _, p := range []struct {
		what string
		ids  []string
	}{{"added", added}, {"changed", changed}, {"removed", removed}} {
		if len(p.ids) > 0 {
			parts = append(parts, p.what+" "+plain.Line(strings.Join(p.ids, ", ")))
		}
	}
	if len(parts) == 0 {
		return "nothing changed."
	}
	return strings.Join(parts, "; ") + "."
}

// runExamine records an examination read as JSON from stdin: the agent's
// statement that it examined the source at that revision. It reads no
// source; it checks only that a snapshot of that revision was read on this
// machine and may be imported, so that what is recorded names content
// that existed and that the agent could have read.
func runExamine(env Env, args []string) error {
	fl := newFlags("examine", env.Stderr)
	asJSON := fl.Bool("json", false, "print the result as JSON")
	if err := fl.Parse(args); err != nil {
		return err
	}
	w, err := work(env, corpus.Load)
	if err != nil {
		return err
	}
	m, err := readObject(env)
	if err != nil {
		return err
	}
	if err := forbid(m, "id", "recorded"); err != nil {
		return err
	}
	src, _ := m["source"].(string)
	rev, _ := m["revision"].(string)
	snap, ok, err := w.Kept(w.Access(), src, rev)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no snapshot of %s at revision %s was read here: read it with `%s` and examine the revision it shows",
			plain.Line(src), plain.Line(rev), invocationAt(env, w.Corpus.Root).Cmd("sources", "read", src))
	}
	if _, given := m["locator"]; !given && snap.Locator != "" {
		m["locator"] = snap.Locator
	}
	if _, given := m["references"]; !given && len(snap.References) > 0 {
		refs := make([]any, len(snap.References))
		for i, r := range snap.References {
			refs[i] = r
		}
		m["references"] = refs
	}
	if err := setRecorded(m, recorded(env, w.Corpus.Root)); err != nil {
		return err
	}
	return publish(env, w.Corpus.Root, decision.KindExamination, *asJSON, func(c *corpus.Corpus, id string) (corpus.Record, error) {
		x := &decision.Examination{}
		if err := decodeInput(decision.KindExamination, m, id, x); err != nil {
			return nil, err
		}
		for _, r := range x.Records {
			if !c.Has(r) {
				return nil, fmt.Errorf("%s names %s, which the corpus does not hold: record it first", id, r)
			}
		}
		var heads []string
		for _, h := range intake.Heads(c, x.Source) {
			heads = append(heads, h.ID)
		}
		got := slices.Sorted(slices.Values(x.Previous))
		if !slices.Equal(got, heads) {
			return nil, fmt.Errorf("previous must name the heads of %s, which are %s, not %s",
				plain.Line(x.Source), cmpOr(strings.Join(heads, ", "), "none"), cmpOr(strings.Join(got, ", "), "none"))
		}
		return x, nil
	})
}
