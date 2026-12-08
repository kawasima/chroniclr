package corpus

import (
	"slices"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

// examination is a fixture: id examined source at rev, taking previous
// into account. at is its recorded time, so a case can put it out of order.
func examination(id, source, rev, at string, previous ...string) *decision.Examination {
	return &decision.Examination{ID: id, Source: source, Revision: rev, Previous: previous,
		Reason: "nothing to record", Recorded: decision.Recorded{At: at, By: "human"}}
}

// projected builds a corpus in memory from xs and projects it: heads and
// diagnostics depend on record contents only, so no files are needed.
func projected(xs ...*decision.Examination) *Corpus {
	c := empty("")
	for _, x := range xs {
		c.Examinations[x.ID] = x
	}
	c.project()
	return c
}

const (
	s1 = "github:github.com:I_1"
	s2 = "github:github.com:I_2"
	t0 = "2026-12-01T00:00:00Z"
	t1 = "2026-12-02T00:00:00Z"
	t2 = "2026-12-03T00:00:00Z"
)

func TestExaminationHeads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		xs    []*decision.Examination
		heads map[string][]string
		codes []string
	}{
		{"one", []*decision.Examination{examination("X-0000000000A1", s1, "r1", t0)},
			map[string][]string{s1: {"X-0000000000A1"}}, nil},
		{"a chain ends in its last", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0),
			examination("X-0000000000A2", s1, "r2", t1, "X-0000000000A1")},
			map[string][]string{s1: {"X-0000000000A2"}}, nil},
		{"parallel examinations are both heads", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0),
			examination("X-0000000000A2", s1, "r2", t1, "X-0000000000A1"),
			examination("X-0000000000A3", s1, "r2", t1, "X-0000000000A1")},
			map[string][]string{s1: {"X-0000000000A2", "X-0000000000A3"}}, nil},
		{"one that names both joins them", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0),
			examination("X-0000000000A2", s1, "r2", t1, "X-0000000000A1"),
			examination("X-0000000000A3", s1, "r2", t1, "X-0000000000A1"),
			examination("X-0000000000A4", s1, "r2", t2, "X-0000000000A2", "X-0000000000A3")},
			map[string][]string{s1: {"X-0000000000A4"}}, nil},
		{"neither IDs nor recorded times order them", []*decision.Examination{
			examination("X-0000000000A1", s1, "r2", t0, "X-0000000000A9"),
			examination("X-0000000000A9", s1, "r1", t2)},
			map[string][]string{s1: {"X-0000000000A1"}}, nil},
		{"sources are apart", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0),
			examination("X-0000000000A2", s2, "r1", t0)},
			map[string][]string{s1: {"X-0000000000A1"}, s2: {"X-0000000000A2"}}, nil},
		{"another source's examination is no edge", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0),
			examination("X-0000000000A2", s2, "r1", t1, "X-0000000000A1")},
			map[string][]string{s1: {"X-0000000000A1"}, s2: {"X-0000000000A2"}}, []string{"examination-source-mismatch"}},
		{"a cycle leaves its members heads", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0, "X-0000000000A2"),
			examination("X-0000000000A2", s1, "r2", t1, "X-0000000000A1")},
			map[string][]string{s1: {"X-0000000000A1", "X-0000000000A2"}}, []string{"examination-cycle"}},
		{"a missing previous is reported", []*decision.Examination{
			examination("X-0000000000A1", s1, "r1", t0, "X-0000000000ZZ")},
			map[string][]string{s1: {"X-0000000000A1"}}, []string{"missing-reference"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := projected(c.xs...)
			for s, want := range c.heads {
				if h := got.ExaminationHeads(s); !slices.Equal(h, want) {
					t.Errorf("heads of %s = %v, want %v", s, h, want)
				}
			}
			if cs := codes(got.Errors()); !slices.Equal(cs, c.codes) {
				t.Errorf("errors %v, want %v", cs, c.codes)
			}
		})
	}
}

func TestAnExaminationNamesRecordsThatExist(t *testing.T) {
	t.Parallel()
	x := examination("X-0000000000A1", s1, "r1", t0)
	x.Reason, x.Records = "", []string{"D-0000000000D1", "Q-0000000000Q1"}
	c := projected(x)
	c.Decisions["D-0000000000D1"] = sampleDecision("D-0000000000D1", "src/**")
	c.project()
	if ds := c.Errors(); len(ds) != 1 || ds[0].Code != "missing-reference" || !slices.Equal(ds[0].Violations, []string{key("missing-reference", x.ID, "records", "Q-0000000000Q1")}) {
		t.Fatalf("errors %+v, want one missing Q-0000000000Q1", ds)
	}
}
