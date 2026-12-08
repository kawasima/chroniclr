package source

import (
	"testing"
	"time"
)

func TestNeed(t *testing.T) {
	t.Parallel()
	h := func(rev string) Head { return Head{ID: "X-" + rev, Revision: rev} }
	for _, c := range []struct {
		name     string
		revision string
		heads    []Head
		want     State
	}{
		{"never examined", "r1", nil, Unexamined},
		{"never examined, not observed", "", nil, Unexamined},
		{"examined at this revision", "r1", []Head{h("r1")}, Examined},
		{"examined at another", "r2", []Head{h("r1")}, Changed},
		{"back to an earlier revision after a later one", "r1", []Head{h("r2")}, Changed},
		{"not observed", "", []Head{h("r1")}, Unknown},
		{"parallel examinations", "r1", []Head{h("r1"), h("r1")}, Diverged},
	} {
		if got := Need(c.revision, c.heads); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestDue(t *testing.T) {
	t.Parallel()
	day := func(n int) time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n) }
	s := Schedule{SettleAfter: 7 * 24 * time.Hour, MaxDeferral: 30 * 24 * time.Hour}
	for _, c := range []struct {
		name               string
		st                 State
		changed, first, at time.Time
		urgent             bool
		due                bool
		dueAt              time.Time
	}{
		{"settled", Unexamined, day(0), day(0), day(7), false, true, day(7)},
		{"still under discussion", Changed, day(5), day(0), day(10), false, false, day(12)},
		// Comments every three days until day 24: settling alone would wait
		// until day 31, the deferral cap makes it due on day 30.
		{"never quiet", Changed, day(24), day(0), day(30), false, true, day(30)},
		{"never quiet, before the cap", Changed, day(24), day(0), day(29), false, false, day(30)},
		{"referred to by current work", Unexamined, day(10), day(10), day(10), true, true, day(10)},
		{"diverged", Diverged, day(10), day(10), day(10), false, true, day(10)},
		{"first seen now when not recorded", Unexamined, day(10), time.Time{}, day(10), false, false, day(17)},
		{"examined", Examined, day(0), day(0), day(60), false, false, time.Time{}},
		{"unknown", Unknown, day(0), day(0), day(60), true, false, time.Time{}},
	} {
		due, at := Due(c.st, c.changed, c.first, s, c.urgent, c.at)
		if due != c.due || !at.Equal(c.dueAt) {
			t.Errorf("%s: due %v at %s, want %v at %s", c.name, due, at, c.due, c.dueAt)
		}
	}
}
