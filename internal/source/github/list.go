package github

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
)

// cursor is where a listing of the origin goes on from: issues and pull
// requests updated since Since. Discussions are listed whole each time:
// their hint moves for replies, which GitHub orders them by nothing.
type cursor struct {
	Since time.Time `json:"since"`
}

// discussionsPage bounds the discussions asked for at once, with their
// last comments and replies, within GitHub's limit on nodes per query.
const discussionsPage = 50

// List lists the origin's issues, pull requests and discussions, if one of
// scopes admits the origin; it lists nothing else.
func (a *Adapter) List(ctx context.Context, scopes []string, from string) (source.Listing, error) {
	if !a.admitted(scopes) {
		return source.Listing{Next: from, Complete: true}, nil
	}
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
			if o.UpdatedAt.After(next) {
				next = o.UpdatedAt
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

// admitted reports whether one of scopes admits the origin, comparing
// without case as GitHub does.
func (a *Adapter) admitted(scopes []string) bool {
	origin := strings.ToLower("github:" + a.Host + "/" + a.Owner + "/" + a.Repo)
	for _, s := range scopes {
		if ok, _ := path.Match(strings.ToLower(s), origin); ok {
			return true
		}
	}
	return false
}

// listUpdated lists the issues or pull requests updated at or after since,
// newest first, stopping at the first older one.
func (a *Adapter) listUpdated(ctx context.Context, field string, since time.Time) ([]source.Observation, error) {
	typ := map[string]string{"issues": "Issue", "pullRequests": "PullRequest"}[field]
	q := `query($o:String!,$r:String!,$after:String){repository(owner:$o,name:$r){` + field +
		`(first:100,after:$after,orderBy:{field:UPDATED_AT,direction:DESC}){pageInfo{hasNextPage endCursor} nodes{` + metaOf(typ) + `}}}}`
	var out []source.Observation
	var after any
	var pager source.Pager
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
		more, err := pager.More(l.PageInfo.HasNextPage, l.PageInfo.EndCursor)
		if err != nil || !more {
			return out, err
		}
		after = l.PageInfo.EndCursor
	}
}

func (a *Adapter) listDiscussions(ctx context.Context) ([]source.Observation, error) {
	q := `query($o:String!,$r:String!,$after:String){repository(owner:$o,name:$r){hasDiscussionsEnabled discussions(first:` +
		fmt.Sprint(discussionsPage) + `,after:$after){pageInfo{hasNextPage endCursor} nodes{` + metaOf("Discussion") + `}}}}`
	var out []source.Observation
	var after any
	var pager source.Pager
	for {
		var v struct {
			Repository *struct {
				Enabled     bool `json:"hasDiscussionsEnabled"`
				Discussions *struct {
					PageInfo pageInfo `json:"pageInfo"`
					Nodes    []meta   `json:"nodes"`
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
			out = append(out, a.observation(a.Host, d))
		}
		more, err := pager.More(v.Repository.Discussions.PageInfo.HasNextPage, v.Repository.Discussions.PageInfo.EndCursor)
		if err != nil || !more {
			return out, err
		}
		after = v.Repository.Discussions.PageInfo.EndCursor
	}
}
