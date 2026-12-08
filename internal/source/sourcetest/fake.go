// Package sourcetest provides an adapter that serves sources held in
// memory, so that what Chroniclr does with sources can be tested without
// any service.
package sourcetest

import (
	"context"
	"fmt"
	"path"
	"sort"
	"sync"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
)

// Fake is an in-memory adapter. Its sources are listed in ID order, Page
// at a time, the cursor being the index of the next one; FailAt makes the
// listing fail when it reaches that index.
type Fake struct {
	mu          sync.Mutex
	sources     map[string]source.Snapshot
	locators    map[string]string
	Account     string
	Patterns    []source.Pattern
	Page        int
	FailAt      int
	Unavailable bool
	// Failing makes every call of an operation (describe, list, revision,
	// read) fail with its error.
	Failing map[string]error
	// Calls counts each operation called.
	Calls map[string]int
	// Scopes are the scopes the last listing was asked for.
	Scopes []string
	// Asked holds every ref Revision was asked about, in turn.
	Asked []string
	// Unlisted holds sources no listing returns, though they can be
	// resolved and read, as GitHub lists only the origin.
	Unlisted map[string]bool
}

// New returns a fake with no sources.
func New() *Fake {
	return &Fake{sources: map[string]source.Snapshot{}, locators: map[string]string{}, FailAt: -1, Calls: map[string]int{}, Unlisted: map[string]bool{}}
}

// Put makes the fake hold a source in scope with items, findable by each
// locator, with updated as its change hint. A source put again keeps when
// it was created.
func (f *Fake) Put(id, scope string, updated time.Time, items []source.Item, locators ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	loc := ""
	if len(locators) > 0 {
		loc = locators[0]
	}
	created := updated
	if old, ok := f.sources[id]; ok {
		created = old.CreatedAt
	}
	f.sources[id] = source.Snapshot{Observation: source.Observation{Source: id, Scope: scope, Locator: loc, UpdatedAt: updated, CreatedAt: created}, Items: items}
	for _, l := range locators {
		f.locators[l] = id
	}
}

// Remove makes a source one the account can no longer see.
func (f *Fake) Remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sources, id)
}

func matches(scopes []string, scope string) bool {
	for _, p := range scopes {
		if ok, _ := path.Match(p, scope); ok {
			return true
		}
	}
	return false
}

func (f *Fake) call(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls[op]++
	if f.Unavailable {
		return source.ErrUnavailable
	}
	return f.Failing[op]
}

func (f *Fake) Describe(context.Context) (source.Description, error) {
	if err := f.call("describe"); err != nil {
		return source.Description{}, err
	}
	return source.Description{Protocol: source.Protocol, Account: f.Account, Patterns: f.Patterns}, nil
}

func (f *Fake) List(_ context.Context, scopes []string, cursor string) (source.Listing, error) {
	f.mu.Lock()
	f.Scopes = scopes
	f.mu.Unlock()
	if err := f.call("list"); err != nil {
		return source.Listing{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.sources))
	for id, s := range f.sources {
		if !f.Unlisted[id] && matches(scopes, s.Scope) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	at := 0
	if cursor != "" {
		fmt.Sscan(cursor, &at)
	}
	page := f.Page
	if page <= 0 {
		page = len(ids) + 1
	}
	var l source.Listing
	for i := at; i < len(ids) && i < at+page; i++ {
		if i == f.FailAt {
			return source.Listing{}, fmt.Errorf("listing failed at %d", i)
		}
		l.Observations = append(l.Observations, f.sources[ids[i]].Observation)
	}
	next := min(at+page, len(ids))
	l.Next, l.Complete = fmt.Sprint(next), next >= len(ids)
	return l, nil
}

func (f *Fake) Revision(_ context.Context, refs []string) ([]source.Resolution, error) {
	if err := f.call("revision"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []source.Resolution
	f.Asked = append(f.Asked, refs...)
	for _, ref := range refs {
		r := source.Resolution{Ref: ref}
		id := ref
		if to, ok := f.locators[ref]; ok {
			id = to
		}
		if s, ok := f.sources[id]; ok {
			o := s.Observation
			r.Observation = &o
		} else {
			r.Missing = true
		}
		out = append(out, r)
	}
	return out, nil
}

func (f *Fake) Read(_ context.Context, id string) (source.Snapshot, error) {
	if err := f.call("read"); err != nil {
		return source.Snapshot{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sources[id]
	if !ok {
		return source.Snapshot{}, fmt.Errorf("no source %s", id)
	}
	return s, nil
}
