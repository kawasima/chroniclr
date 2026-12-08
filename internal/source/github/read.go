package github

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
)

// page is the size of every list asked for.
const page = 100

// readAttempts bounds how often a source whose fingerprint moved while it
// was read is read again.
const readAttempts = 3

type author struct {
	Login string `json:"login"`
}

type post struct {
	ID           string     `json:"id"`
	URL          string     `json:"url"`
	Body         string     `json:"body"`
	Author       *author    `json:"author"`
	CreatedAt    time.Time  `json:"createdAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
}

func (p post) item(id string) source.Item {
	it := source.Item{ID: id, URL: p.URL, Text: p.Body, ChangedAt: p.CreatedAt}
	if p.Author != nil {
		it.Author = p.Author.Login
	}
	if p.LastEditedAt != nil {
		it.ChangedAt = *p.LastEditedAt
	}
	return it
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// list is a connection of posts, each of which may hold a connection of
// its own (a review's comments, a comment's replies).
type list struct {
	TotalCount int      `json:"totalCount"`
	PageInfo   pageInfo `json:"pageInfo"`
	Nodes      []struct {
		post
		Comments *list `json:"comments"`
		Replies  *list `json:"replies"`
	} `json:"nodes"`
}

const postFields = `id url body author{login} createdAt lastEditedAt`

func listOf(field, inner string) string {
	return field + `(first:` + fmt.Sprint(page) + `,after:$after){totalCount pageInfo{hasNextPage endCursor} nodes{` + postFields + inner + `}}`
}

// nested names, for each type, the lists a source holds and the list each
// of their posts holds.
var nested = map[string][][2]string{
	"Issue":       {{"comments", ""}},
	"PullRequest": {{"comments", ""}, {"reviews", "comments"}},
	"Discussion":  {{"comments", "replies"}},
}

// head is what a source holds apart from its lists, with how many posts
// each of its lists holds. Its fields are spelled out where meta and post
// share a name, which embedding both would leave ambiguous.
type head struct {
	meta
	Title     string  `json:"title"`
	Body      string  `json:"body"`
	Author    *author `json:"author"`
	NComments *struct {
		TotalCount int `json:"totalCount"`
	} `json:"nComments"`
	NReviews *struct {
		TotalCount int `json:"totalCount"`
	} `json:"nReviews"`
}

func (h head) post() post {
	return post{ID: h.ID, URL: h.URL, Body: h.Body, Author: h.Author, CreatedAt: h.CreatedAt, LastEditedAt: h.LastEditedAt}
}

// fingerprint is what a read compares before and after: the node and the
// repository it is in, its title and body, the change hint and how many
// posts each list holds. GitHub reads no source at one moment, so a read
// is kept only when nothing it can see moved while it read; a source moved
// to another repository while it was read, whose scope the content would
// be kept under, is read again and checked against the policy again.
func (h head) fingerprint() string {
	sum := sha256.Sum256([]byte(h.Title + "\x00" + h.Body))
	f := fmt.Sprintf("%s %s %x %s", h.ID, strings.ToLower(h.Repository.NameWithOwner), sum, h.hint().UTC().Format(time.RFC3339Nano))
	if h.NComments != nil {
		f += fmt.Sprintf(" comments:%d", h.NComments.TotalCount)
	}
	if h.NReviews != nil {
		f += fmt.Sprintf(" reviews:%d", h.NReviews.TotalCount)
	}
	return f
}

// Read reads a source whole: its title, body and every list, checking
// that each list gave as many posts as GitHub counts, and keeps the read
// only when its fingerprint is the same before and after.
func (a *Adapter) Read(ctx context.Context, src string) (source.Snapshot, error) {
	host, node, err := parseID(src)
	if err != nil {
		return source.Snapshot{}, err
	}
	if !a.served(host) {
		return source.Snapshot{}, fmt.Errorf("%w: %s is on another host than %s, which this adapter observes", source.ErrMissing, src, a.Host)
	}
	for range readAttempts {
		before, err := a.head(ctx, host, node)
		if err != nil {
			return source.Snapshot{}, err
		}
		title := source.Item{ID: "title", Text: before.Title, ChangedAt: before.CreatedAt}
		if before.LastEditedAt != nil {
			title.ChangedAt = *before.LastEditedAt
		}
		items := []source.Item{title, before.post().item("body")}
		for _, l := range nested[before.Typename] {
			posts, err := a.all(ctx, host, node, before.Typename, l[0], l[1])
			if err != nil {
				return source.Snapshot{}, err
			}
			items = append(items, posts...)
		}
		after, err := a.head(ctx, host, node)
		if err != nil {
			return source.Snapshot{}, err
		}
		if after.fingerprint() != before.fingerprint() {
			continue
		}
		s := source.Snapshot{Observation: a.observation(host, after.meta), Items: items}
		origin := host + "/" + strings.ToLower(after.Repository.NameWithOwner)
		for _, it := range items {
			for _, r := range source.Find(it.Text, origin, map[string]source.Description{Kind: {Patterns: Patterns}}) {
				s.References = appendNew(s.References, r.Locator)
			}
		}
		return s, nil
	}
	return source.Snapshot{}, fmt.Errorf("%s kept changing while it was read", src)
}

func appendNew(xs []string, x string) []string {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}

func (a *Adapter) head(ctx context.Context, host, node string) (head, error) {
	var v struct {
		Node *head `json:"node"`
	}
	fields := func(typ string) string {
		f := metaOf(typ) + ` title body author{login} nComments:comments{totalCount}`
		if typ == "PullRequest" {
			f += ` nReviews:reviews{totalCount}`
		}
		return f
	}
	q := `query($id:ID!){node(id:$id){` + onEach(fields) + `}}`
	if err := a.query(ctx, host, q, map[string]any{"id": node}, &v); err != nil {
		return head{}, err
	}
	if v.Node == nil || v.Node.ID == "" {
		return head{}, fmt.Errorf("no issue, pull request or discussion github:%s:%s", host, node)
	}
	return *v.Node, nil
}

// all reads every post of the list field of the node of type typ, and of
// the list inner of each of them, page by page, and fails when a list
// gave another number of posts than GitHub counts in it.
func (a *Adapter) all(ctx context.Context, host, node, typ, field, inner string) ([]source.Item, error) {
	innerQ := ""
	if inner != "" {
		innerQ = " id " + listOf(inner, "")
		innerQ = strings.Replace(innerQ, ",after:$after", "", 1)
	}
	q := `query($id:ID!,$after:String){node(id:$id){... on ` + typ + `{` + listOf(field, innerQ) + `}}}`
	var out []source.Item
	var after any
	var pager source.Pager
	got := 0
	for {
		var v struct {
			Node map[string]*list `json:"node"`
		}
		if err := a.query(ctx, host, q, map[string]any{"id": node, "after": after}, &v); err != nil {
			return nil, err
		}
		l := v.Node[field]
		if l == nil {
			return nil, fmt.Errorf("github:%s:%s has no %s", host, node, field)
		}
		for _, n := range l.Nodes {
			got++
			out = append(out, n.post.item(field+":"+n.ID))
			child := n.Comments
			if inner == "replies" {
				child = n.Replies
			}
			if inner == "" || child == nil {
				continue
			}
			children := 0
			for _, c := range child.Nodes {
				children++
				out = append(out, c.post.item(inner+":"+c.ID))
			}
			if child.PageInfo.HasNextPage {
				rest, err := a.rest(ctx, host, n.ID, inner, child.PageInfo.EndCursor)
				if err != nil {
					return nil, err
				}
				children += len(rest)
				out = append(out, rest...)
			}
			if children != child.TotalCount {
				return nil, fmt.Errorf("%s:%s of github:%s:%s gave %d of %d %s while it was read", field, n.ID, host, node, children, child.TotalCount, inner)
			}
		}
		more, err := pager.More(l.PageInfo.HasNextPage, l.PageInfo.EndCursor)
		if err != nil {
			return nil, err
		}
		if !more {
			if got != l.TotalCount {
				return nil, fmt.Errorf("github:%s:%s gave %d of %d %s while it was read", host, node, got, l.TotalCount, field)
			}
			return out, nil
		}
		after = l.PageInfo.EndCursor
	}
}

// owners names the type of post that holds each nested list.
var owners = map[string]string{"comments": "PullRequestReview", "replies": "DiscussionComment"}

// rest reads the posts of the list field of a post from after on. The
// list is asked of the one type of post that has it: GitHub refuses a
// query naming a field a type lacks, even in a fragment that cannot match.
func (a *Adapter) rest(ctx context.Context, host, parent, field, after string) ([]source.Item, error) {
	q := `query($id:ID!,$after:String){node(id:$id){... on ` + owners[field] + `{` + listOf(field, "") + `}}}`
	var out []source.Item
	var pager source.Pager
	pager.More(true, after)
	for {
		var v struct {
			Node map[string]*list `json:"node"`
		}
		if err := a.query(ctx, host, q, map[string]any{"id": parent, "after": after}, &v); err != nil {
			return nil, err
		}
		l := v.Node[field]
		if l == nil {
			return nil, fmt.Errorf("github:%s:%s has no %s", host, parent, field)
		}
		for _, n := range l.Nodes {
			out = append(out, n.post.item(field+":"+n.ID))
		}
		more, err := pager.More(l.PageInfo.HasNextPage, l.PageInfo.EndCursor)
		if err != nil || !more {
			return out, err
		}
		after = l.PageInfo.EndCursor
	}
}
