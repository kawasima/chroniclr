// Package source is how Chroniclr observes and reads sources outside the
// corpus where decisions are made, such as issues and discussions. Every
// kind of source is reached through an Adapter, which does structural
// conversion only: whether a source holds a decision is the agent's
// judgement, never an adapter's. Chroniclr compares source IDs, scopes and
// revisions as strings and interprets none of them.
package source

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/digest"
)

// Protocol is the version of the adapter contract this package speaks.
const Protocol = 1

// ErrUnavailable is returned when an adapter cannot observe at all, such
// as when a tool it needs is missing or not logged in. What it would have
// observed is unknown, never absent.
var ErrUnavailable = errors.New("the source cannot be observed")

// Observation is what can be seen of a source without reading it whole.
// It is a fact about the source as one account saw it at one moment;
// whether the source may be imported is decided from it later, under the
// policy in force then.
type Observation struct {
	// Source is the source's identity, assigned by its adapter.
	Source string `json:"source"`
	// Scope is the unit import permission is granted on, such as a
	// repository, as its adapter names it.
	Scope string `json:"scope"`
	// Locator is where the source can be found now, for people.
	Locator string `json:"locator,omitempty"`
	// UpdatedAt is the adapter's hint that the source may have changed: it
	// moves whenever the content does, and may move for other reasons. An
	// adapter computes it by one function wherever it gives it, in list,
	// revision and read, so that two observations of one state agree.
	UpdatedAt time.Time `json:"updatedAt"`
	// CreatedAt is when the source was created.
	CreatedAt time.Time `json:"createdAt"`
}

// Item is one part of a source's content: its body, a comment, a reply or
// a review. ChangedAt is when its text last changed.
type Item struct {
	ID        string    `json:"id"`
	Author    string    `json:"author,omitempty"`
	URL       string    `json:"url,omitempty"`
	Text      string    `json:"text"`
	ChangedAt time.Time `json:"changedAt"`
}

// Snapshot is a source read whole at one revision. An adapter returns a
// snapshot only of one state of the source, or fails the read.
type Snapshot struct {
	Observation
	// Revision is Revise of Items, computed by Chroniclr.
	Revision string `json:"revision,omitempty"`
	Items    []Item `json:"items"`
	// References are the locators of other sources the content names.
	References []string `json:"references,omitempty"`
}

// Listing is one call of List: the sources observed and the cursor to list
// from next. Complete is false when the listing stopped part way, in which
// case the cursor must not be advanced.
type Listing struct {
	Observations []Observation `json:"observations"`
	Next         string        `json:"next"`
	Complete     bool          `json:"complete"`
}

// Resolution is what Revision found for one reference: the source it names
// now, or Missing when it names nothing the account can see.
type Resolution struct {
	Ref         string       `json:"ref"`
	Observation *Observation `json:"observation,omitempty"`
	Missing     bool         `json:"missing,omitempty"`
}

// Pattern finds locators of a kind of source in local text: every match of
// Regexp is the locator written by Locator, in the scope written by Scope.
// Both are templates: $1, $2... stand for the match's groups, ${origin}
// for the identity of the corpus the text was found in, such as
// github.com/owner/repo, and ${host} for its first name.
type Pattern struct {
	Regexp  string `json:"regexp"`
	Locator string `json:"locator"`
	Scope   string `json:"scope"`
}

// Description says which contract an adapter speaks, as which account it
// observes, how to find its locators in local text, and whether its scopes
// compare without case.
type Description struct {
	Protocol   int       `json:"protocol"`
	Account    string    `json:"account,omitempty"`
	Patterns   []Pattern `json:"patterns,omitempty"`
	FoldScopes bool      `json:"foldScopes,omitempty"`
}

// Adapter is the contract every kind of source implements, built in or
// external.
type Adapter interface {
	Describe(ctx context.Context) (Description, error)
	// List observes the sources of its listing target changed since
	// cursor, within scopes, grant patterns as path.Match reads them; an
	// empty cursor lists them all. It may list more than scopes admit.
	List(ctx context.Context, scopes []string, cursor string) (Listing, error)
	// Revision resolves each of refs, locators or source IDs, and observes
	// the source each names now, without reading its content. It answers
	// every ref, in any order.
	Revision(ctx context.Context, refs []string) ([]Resolution, error)
	// Read reads a source whole, refusing a read during which it saw the
	// source change.
	Read(ctx context.Context, source string) (Snapshot, error)
}

// Revise returns the revision of a source holding items: a hash of each
// item's ID, author and text, in ID order, so that neither the order an
// adapter returns items in nor anything else about them, such as
// reactions, labels or a URL that moved, makes another revision.
func Revise(items []Item) string {
	sorted := slices.Clone(items)
	slices.SortFunc(sorted, func(a, b Item) int { return strings.Compare(a.ID, b.ID) })
	fields := make([]string, 0, 3*len(sorted))
	for _, it := range sorted {
		fields = append(fields, it.ID, it.Author, it.Text)
	}
	sum := digest.Fields(fields...)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// LastChange returns when the content of items last changed, or the zero
// time when none says. It does not see what was removed.
func LastChange(items []Item) time.Time {
	var t time.Time
	for _, it := range items {
		if it.ChangedAt.After(t) {
			t = it.ChangedAt
		}
	}
	return t
}
