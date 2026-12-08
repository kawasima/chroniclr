package source

import "time"

// State is whether a source needs examining, derived from what was
// observed of it and the heads of its examinations; it is never stored.
type State string

const (
	// Unknown: the source's current revision could not be observed.
	Unknown State = "unknown"
	// Unexamined: the source has no examination.
	Unexamined State = "unexamined"
	// Changed: its one head examined another revision than the current.
	Changed State = "changed"
	// Diverged: it has several heads, from parallel examinations.
	Diverged State = "diverged"
	// Examined: its one head examined the current revision.
	Examined State = "examined"
)

// Head is a head examination of a source and the revision it examined.
type Head struct {
	ID       string
	Revision string
}

// Need derives whether a source needs examining. revision is the source's
// current revision, empty when it could not be observed; a source never
// observed at all is unknown too, unless it has no examination, since
// then it needs examining whatever it holds. A source that could not be
// observed is never examined.
func Need(revision string, heads []Head) State {
	switch {
	case len(heads) == 0:
		return Unexamined
	case len(heads) > 1:
		return Diverged
	case revision == "":
		return Unknown
	case heads[0].Revision != revision:
		return Changed
	}
	return Examined
}

// Schedule says when a source that needs examining is due.
type Schedule struct {
	// SettleAfter is how long its content must stay unchanged.
	SettleAfter time.Duration
	// MaxDeferral is how long it may wait however active it stays,
	// counted from when it was first seen needing examination.
	MaxDeferral time.Duration
}

// DefaultSchedule is the schedule of a kind the configuration leaves out.
var DefaultSchedule = Schedule{SettleAfter: 7 * 24 * time.Hour, MaxDeferral: 30 * 24 * time.Hour}

// Due says whether a source in state st is due for examination at now,
// and from when. A source the current work refers to (urgent) and a
// diverged one are due at once; one examined or unknown is never due.
// Otherwise it is due SettleAfter after its content last changed, or
// MaxDeferral after it was first seen needing examination, whichever is
// earlier. Scheduling only orders the work: a deferred source still needs
// examining.
func Due(st State, changedAt, firstSeen time.Time, s Schedule, urgent bool, now time.Time) (bool, time.Time) {
	switch {
	case st == Examined || st == Unknown:
		return false, time.Time{}
	case urgent || st == Diverged:
		return true, now
	}
	if firstSeen.IsZero() {
		firstSeen = now
	}
	at := changedAt.Add(s.SettleAfter)
	if cap := firstSeen.Add(s.MaxDeferral); cap.Before(at) {
		at = cap
	}
	return !now.Before(at), at
}
