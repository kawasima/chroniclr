// Package sourcetest provides an adapter that serves sources held in
// memory, so that what Chroniclr does with sources can be tested without
// any service.
package sourcetest

import (
	"context"
	"fmt"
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
	// Calls counts each operation called.
	Calls map[string]int
}

// New returns a fake with no sources.
func New() *Fake {
	return &Fake{sources: map[string]source.Snapshot{}, locators: map[string]string{}, FailAt: -1, Calls: map[string]int{}}
}

// Put makes the fake hold a source in scope with items, findable by each
// locator, changed at changed.
func (f *Fake) Put(id, scope string, changed time.Time, items []source.Item, locators ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	loc := ""
	if len(locators) > 0 {
		loc = locators[0]
	}
	f.sources[id] = source.Snapshot{Observation: source.Observation{Source: id, Scope: scope, Locator: loc, ChangedAt: changed}, Items: items}
	for _, l := range locators {
		f.locators[l] = id
	}
}

func (f *Fake) call(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls[op]++
	if f.Unavailable {
		return source.ErrUnavailable
	}
	return nil
}

func (f *Fake) Describe(context.Context) (source.Description, error) {
	if err := f.call("describe"); err != nil {
		return source.Description{}, err
	}
	return source.Description{Protocol: source.Protocol, Account: f.Account, Patterns: f.Patterns}, nil
}

func (f *Fake) List(_ context.Context, cursor string) (source.Listing, error) {
	if err := f.call("list"); err != nil {
		return source.Listing{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.sources))
	for id := range f.sources {
		ids = append(ids, id)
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

func (f *Fake) Revision(_ context.Context, ref string) (source.Observation, error) {
	if err := f.call("revision"); err != nil {
		return source.Observation{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.locators[ref]; ok {
		ref = id
	}
	s, ok := f.sources[ref]
	if !ok {
		return source.Observation{}, fmt.Errorf("no source %s", ref)
	}
	return s.Observation, nil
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
