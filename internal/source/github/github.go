// Package github is the built-in adapter for GitHub issues, pull requests
// and discussions. It reaches GitHub only through the gh command, so it
// uses gh's login and needs no token of its own, and only through GraphQL,
// by node ID once a source is resolved: GitHub's REST API follows a moved
// repository silently, which would read a source before its new scope is
// checked. Source IDs are next-format node IDs (github:<host>:<id>), and
// scopes are github:<host>/<owner>/<repo>, lowercased.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
)

// Kind is the kind of source this adapter serves.
const Kind = "github"

// Runner runs one GraphQL request against host and returns the response
// body. The default runs gh.
type Runner func(ctx context.Context, host string, body []byte) ([]byte, error)

// Adapter serves the issues, pull requests and discussions of the GitHub
// host of one repository, its origin, and lists those of the origin. It
// observes as the account gh is logged in as on that host, and only there:
// another host has its own login, under which what it observes would be
// another account's.
type Adapter struct {
	Host, Owner, Repo string
	Run               Runner
}

// New returns the adapter for the corpus whose origin is origin, such as
// github.com/owner/repo.
func New(origin string) *Adapter {
	parts := strings.SplitN(origin, "/", 3)
	a := &Adapter{Run: runGH}
	if len(parts) == 3 {
		a.Host, a.Owner, a.Repo = parts[0], parts[1], parts[2]
	}
	return a
}

// runGH runs gh api graphql with the request on stdin, through
// source.Exec. gh prints the response even when GraphQL reports errors and
// exits with another status, so its output is kept whatever it exits
// with; gh exits with 4 when it is not logged in.
func runGH(ctx context.Context, host string, body []byte) ([]byte, error) {
	out, err := source.Exec(ctx, "gh", []string{"api", "graphql", "--hostname", host, "-H", "X-Github-Next-Global-ID: 1", "--input", "-"}, body)
	var exit *source.ExitError
	switch {
	case errors.As(err, &exit) && exit.Code == 4:
		return nil, fmt.Errorf("%w: gh is not logged in to %s", source.ErrUnavailable, host)
	case errors.As(err, &exit) && len(exit.Stdout) > 0:
		return exit.Stdout, nil
	}
	return out, err
}

// gqlError is an error GitHub's GraphQL answer holds. Its path, which
// mixes names and list indexes, is not read.
type gqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// query runs a GraphQL query and decodes its data into out. Any error
// fails it, even beside data: GitHub answers part of a query it could not
// answer whole, and a source read in part must not be taken for the whole.
func (a *Adapter) query(ctx context.Context, host, q string, vars map[string]any, out any) error {
	return a.ask(ctx, host, q, vars, out, false)
}

// lookup is query for a question whose answer may be that something is
// not there: errors of type NOT_FOUND leave what was not found null.
func (a *Adapter) lookup(ctx context.Context, host, q string, vars map[string]any, out any) error {
	return a.ask(ctx, host, q, vars, out, true)
}

func (a *Adapter) ask(ctx context.Context, host, q string, vars map[string]any, out any, notFound bool) error {
	body, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	raw, err := a.Run(ctx, host, body)
	if err != nil {
		return err
	}
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []gqlError      `json:"errors"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("GitHub answered with invalid JSON: %v", err)
	}
	for _, e := range resp.Errors {
		if !notFound || e.Type != "NOT_FOUND" {
			return fmt.Errorf("GitHub: %s", e.Message)
		}
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return errors.New("GitHub answered with no data")
	}
	return json.Unmarshal(resp.Data, out)
}

// Describe names the account as host/login: a login names an account only
// on its host.
func (a *Adapter) Describe(ctx context.Context) (source.Description, error) {
	var v struct {
		Viewer struct{ Login string } `json:"viewer"`
	}
	if err := a.query(ctx, a.Host, `query{viewer{login}}`, nil, &v); err != nil {
		return source.Description{}, err
	}
	return source.Description{Protocol: source.Protocol, Account: strings.ToLower(a.Host) + "/" + v.Viewer.Login, Patterns: Patterns, FoldScopes: true}, nil
}

// served reports whether host is the one this adapter observes.
func (a *Adapter) served(host string) bool { return a.Host != "" && strings.EqualFold(host, a.Host) }

// repository is an owner/name as GitHub allows them.
const repository = `[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+`

// Patterns find GitHub locators in text: a locator written as it is, a
// URL of an issue, a pull request or a discussion on the corpus's host,
// owner/repo#N, and #N of the corpus's own repository. The first reads
// every locator Revision resolves, its host in any case as GitHub takes
// it, so the scope of any locator this adapter would resolve is known
// from the locator alone.
var Patterns = []source.Pattern{
	{Regexp: `github:(?i:${host})/(` + repository + `)#([0-9]+)\b`,
		Locator: "github:${host}/$1#$2", Scope: "github:${host}/$1"},
	{Regexp: `https?://${host}/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(?:issues|pull|discussions)/([0-9]+)`,
		Locator: "github:${host}/$1#$2", Scope: "github:${host}/$1"},
	// An owner is letters, digits and hyphens, so a path such as ../x#4
	// is none.
	{Regexp: `(?:^|[^\w./#-])([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+)#([0-9]+)\b`,
		Locator: "github:${host}/$1#$2", Scope: "github:${host}/$1"},
	{Regexp: `(?:^|[^\w/&#])#([0-9]+)\b`,
		Locator: "github:${origin}#$1", Scope: "github:${origin}"},
}

// locator reads github:<host>/<owner>/<repo>#<n>, in the form the first
// of Patterns reads on the host this adapter serves.
var locator = regexp.MustCompile(`^github:([^/:#]+)/(` + repository + `)#([0-9]+)$`)

// id reads github:<host>:<node id>.
var id = regexp.MustCompile(`^github:([^/:#]+):([A-Za-z0-9_=-]+)$`)

// meta is what is observed of a source without reading it: its identity,
// scope, creation and the fields its change hint is computed from.
type meta struct {
	Typename     string     `json:"__typename"`
	ID           string     `json:"id"`
	URL          string     `json:"url"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
	Repository   struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	// LastComments are a discussion's latest comments with their latest
	// replies; GitHub does not move a discussion's updatedAt for a reply.
	LastComments *struct {
		Nodes []struct {
			stamp
			Replies struct {
				Nodes []stamp `json:"nodes"`
			} `json:"replies"`
		} `json:"nodes"`
	} `json:"lastComments"`
}

type stamp struct {
	CreatedAt    time.Time  `json:"createdAt"`
	LastEditedAt *time.Time `json:"lastEditedAt"`
}

func (s stamp) latest() time.Time {
	if s.LastEditedAt != nil && s.LastEditedAt.After(s.CreatedAt) {
		return *s.LastEditedAt
	}
	return s.CreatedAt
}

// hintWindow bounds the comments and replies a discussion's hint looks at.
const hintComments, hintReplies = 50, 20

// metaOf is the selection of meta for a type, the one place what the
// change hint is computed from is asked for: listings, resolutions and
// reads all use it, so they agree on the hint of one state.
func metaOf(typ string) string {
	f := `__typename id url createdAt updatedAt lastEditedAt repository{nameWithOwner}`
	if typ == "Discussion" {
		f += fmt.Sprintf(` lastComments:comments(last:%d){nodes{createdAt lastEditedAt replies(last:%d){nodes{createdAt lastEditedAt}}}}`, hintComments, hintReplies)
	}
	return f
}

// onEach selects, for a node that may be any of the source types, fields
// for each type.
func onEach(fields func(typ string) string) string {
	var b strings.Builder
	for _, typ := range types {
		b.WriteString(`... on ` + typ + `{` + fields(typ) + `} `)
	}
	return b.String()
}

// types are the types of node this adapter serves.
var types = []string{"Issue", "PullRequest", "Discussion"}

// hint is the change hint of a source, computed by this one function: the
// latest of its updatedAt, the last edit of its body, and, for a
// discussion, the latest comments and replies.
func (m meta) hint() time.Time {
	t := m.UpdatedAt
	later := func(u time.Time) {
		if u.After(t) {
			t = u
		}
	}
	if m.LastEditedAt != nil {
		later(*m.LastEditedAt)
	}
	if m.LastComments != nil {
		for _, c := range m.LastComments.Nodes {
			later(c.latest())
			for _, r := range c.Replies.Nodes {
				later(r.latest())
			}
		}
	}
	return t
}

func (a *Adapter) observation(host string, m meta) source.Observation {
	return source.Observation{
		Source:    "github:" + strings.ToLower(host) + ":" + m.ID,
		Scope:     "github:" + strings.ToLower(host+"/"+m.Repository.NameWithOwner),
		Locator:   m.URL,
		UpdatedAt: m.hint(),
		CreatedAt: m.CreatedAt,
	}
}

// Revision resolves locators one query each, and source IDs in one query.
// What is on another host than the origin's is answered as missing: this
// account cannot see it.
func (a *Adapter) Revision(ctx context.Context, refs []string) ([]source.Resolution, error) {
	var out []source.Resolution
	byHost := map[string][]string{}
	for _, ref := range refs {
		if m := locator.FindStringSubmatch(ref); m != nil {
			if !a.served(m[1]) {
				out = append(out, source.Resolution{Ref: ref, Missing: true})
				continue
			}
			r, err := a.byNumber(ctx, ref, m)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
			continue
		}
		if !strings.HasPrefix(ref, Kind+":") {
			return nil, fmt.Errorf("%q is not a GitHub reference", ref)
		}
		// A ref in neither form names nothing this adapter can see.
		host, _, err := parseID(ref)
		if err != nil || !a.served(host) {
			out = append(out, source.Resolution{Ref: ref, Missing: true})
			continue
		}
		byHost[host] = append(byHost[host], ref)
	}
	for host, ids := range byHost {
		nodes := make([]string, len(ids))
		for i, ref := range ids {
			_, nodes[i], _ = parseID(ref)
		}
		var v struct {
			Nodes []*meta `json:"nodes"`
		}
		q := `query($ids:[ID!]!){nodes(ids:$ids){` + onEach(metaOf) + `}}`
		if err := a.lookup(ctx, host, q, map[string]any{"ids": nodes}, &v); err != nil {
			return nil, err
		}
		if len(v.Nodes) != len(ids) {
			return nil, fmt.Errorf("GitHub answered %d nodes for %d IDs", len(v.Nodes), len(ids))
		}
		for i, n := range v.Nodes {
			r := source.Resolution{Ref: ids[i]}
			if n == nil || n.ID == "" {
				r.Missing = true
			} else {
				o := a.observation(host, *n)
				r.Observation = &o
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// byNumber resolves a locator github:<host>/<owner>/<repo>#<n>.
func (a *Adapter) byNumber(ctx context.Context, ref string, m []string) (source.Resolution, error) {
	n, _ := strconv.Atoi(m[3])
	owner, name, _ := strings.Cut(m[2], "/")
	var v struct {
		Repository *struct {
			IssueOrPullRequest *meta `json:"issueOrPullRequest"`
			Discussion         *meta `json:"discussion"`
		} `json:"repository"`
	}
	q := `query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){` +
		`issueOrPullRequest(number:$n){... on Issue{` + metaOf("Issue") + `} ... on PullRequest{` + metaOf("PullRequest") + `}} ` +
		`discussion(number:$n){` + metaOf("Discussion") + `}}}`
	if err := a.lookup(ctx, m[1], q, map[string]any{"o": owner, "r": name, "n": n}, &v); err != nil {
		return source.Resolution{}, err
	}
	r := source.Resolution{Ref: ref}
	var found *meta
	if v.Repository != nil {
		found = cmpOr(v.Repository.IssueOrPullRequest, v.Repository.Discussion)
	}
	if found == nil {
		r.Missing = true
		return r, nil
	}
	o := a.observation(m[1], *found)
	r.Observation = &o
	return r, nil
}

func cmpOr(a, b *meta) *meta {
	if a != nil {
		return a
	}
	return b
}

func parseID(ref string) (host, node string, err error) {
	m := id.FindStringSubmatch(ref)
	if m == nil {
		return "", "", fmt.Errorf("%q is neither a GitHub source ID nor a GitHub locator", ref)
	}
	return m[1], m[2], nil
}
