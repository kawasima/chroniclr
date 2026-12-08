package github

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
)

// cursor is where a listing of the origin goes on from: issues and pull
// requests updated since Since. Discussions are listed whole each time,
// with the time their content last changed found from their comments and
// replies: GitHub does not update a discussion for a new reply.
type cursor struct {
	Since time.Time `json:"since"`
}

// discussionsPage bounds the discussions asked for at once, with their
// last comments and replies, within GitHub's limit on nodes per query.
const discussionsPage = 50

func (a *Adapter) List(ctx context.Context, from string) (source.Listing, error) {
	var c cursor
	if from != "" {
		if err := json.Unmarshal([]byte(from), &c); err != nil {
			return source.Listing{}, fmt.Errorf("unusable cursor %q: %v", from, err)
		}
	}
	var out []source.Observation
	next := c.Since
	for _, field := range []string{"issues", "pullRequests"} {
		obs, err := a.listUpdated(ctx, field, c.Since)
		if err != nil {
			return source.Listing{}, err
		}
		for _, o := range obs {
			if o.ChangedAt.After(next) {
				next = o.ChangedAt
			}
		}
		out = append(out, obs...)
	}
	ds, err := a.listDiscussions(ctx)
	if err != nil {
		return source.Listing{}, err
	}
	out = append(out, ds...)
	raw, _ := json.Marshal(cursor{Since: next})
	return source.Listing{Observations: out, Next: string(raw), Complete: true}, nil
}

// listUpdated lists the issues or pull requests updated at or after since,
// newest first, stopping at the first older one.
func (a *Adapter) listUpdated(ctx context.Context, field string, since time.Time) ([]source.Observation, error) {
	q := `query($o:String!,$r:String!,$after:String){repository(owner:$o,name:$r){` + field +
		`(first:100,after:$after,orderBy:{field:UPDATED_AT,direction:DESC}){pageInfo{hasNextPage endCursor} nodes{` + metaFields + `}}}}`
	var out []source.Observation
	var after any
	for {
		var v struct {
			Repository map[string]*struct {
				PageInfo pageInfo `json:"pageInfo"`
				Nodes    []meta   `json:"nodes"`
			} `json:"repository"`
		}
		if err := a.query(ctx, a.Host, q, map[string]any{"o": a.Owner, "r": a.Repo, "after": after}, &v); err != nil {
			return nil, err
		}
		l := v.Repository[field]
		if l == nil {
			return nil, fmt.Errorf("no %s in %s/%s on %s", field, a.Owner, a.Repo, a.Host)
		}
		for _, m := range l.Nodes {
			if m.UpdatedAt.Before(since) {
				return out, nil
			}
			out = append(out, a.observation(a.Host, m))
		}
		if !l.PageInfo.HasNextPage {
			return out, nil
		}
		after = l.PageInfo.EndCursor
	}
}

func (a *Adapter) listDiscussions(ctx context.Context) ([]source.Observation, error) {
	q := `query($o:String!,$r:String!,$after:String){repository(owner:$o,name:$r){hasDiscussionsEnabled discussions(first:` +
		fmt.Sprint(discussionsPage) + `,after:$after){pageInfo{hasNextPage endCursor} nodes{` + metaFields +
		` lastEditedAt comments(last:50){nodes{createdAt lastEditedAt replies(last:20){nodes{createdAt lastEditedAt}}}}}}}}`
	type stamp struct {
		CreatedAt    time.Time  `json:"createdAt"`
		LastEditedAt *time.Time `json:"lastEditedAt"`
	}
	latest := func(t time.Time, s stamp) time.Time {
		u := s.CreatedAt
		if s.LastEditedAt != nil && s.LastEditedAt.After(u) {
			u = *s.LastEditedAt
		}
		if u.After(t) {
			return u
		}
		return t
	}
	var out []source.Observation
	var after any
	for {
		var v struct {
			Repository *struct {
				Enabled     bool `json:"hasDiscussionsEnabled"`
				Discussions *struct {
					PageInfo pageInfo `json:"pageInfo"`
					Nodes    []struct {
						meta
						LastEditedAt *time.Time `json:"lastEditedAt"`
						Comments     struct {
							Nodes []struct {
								stamp
								Replies struct {
									Nodes []stamp `json:"nodes"`
								} `json:"replies"`
							} `json:"nodes"`
						} `json:"comments"`
					} `json:"nodes"`
				} `json:"discussions"`
			} `json:"repository"`
		}
		if err := a.query(ctx, a.Host, q, map[string]any{"o": a.Owner, "r": a.Repo, "after": after}, &v); err != nil {
			return nil, err
		}
		if v.Repository == nil {
			return nil, fmt.Errorf("no repository %s/%s on %s", a.Owner, a.Repo, a.Host)
		}
		if !v.Repository.Enabled || v.Repository.Discussions == nil {
			return out, nil
		}
		for _, d := range v.Repository.Discussions.Nodes {
			o := a.observation(a.Host, d.meta)
			t := time.Time{}
			if d.LastEditedAt != nil {
				t = *d.LastEditedAt
			}
			for _, c := range d.Comments.Nodes {
				t = latest(t, c.stamp)
				for _, r := range c.Replies.Nodes {
					t = latest(t, r)
				}
			}
			if t.After(o.ChangedAt) {
				o.ChangedAt = t
			}
			out = append(out, o)
		}
		if !v.Repository.Discussions.PageInfo.HasNextPage {
			return out, nil
		}
		after = v.Repository.Discussions.PageInfo.EndCursor
	}
}
