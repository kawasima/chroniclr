// Package github is the built-in adapter for GitHub issues, pull requests
// and discussions. It reaches GitHub only through the gh command, so it
// uses gh's login and needs no token of its own, and only through GraphQL,
// by node ID once a source is resolved: GitHub's REST API follows a moved
// repository silently, which would read a source before its new scope is
// checked. Source IDs are next-format node IDs (github:<host>:<id>), and
// scopes are github:<host>/<owner>/<repo>, lowercased.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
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

// Adapter serves the issues, pull requests and discussions of GitHub; it
// lists those of one repository, its origin.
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

// runGH runs gh api graphql with the request on stdin. gh prints the
// response even when GraphQL reports errors beside data, so its output is
// kept whatever it exits with; a missing gh or one not logged in cannot
// observe at all.
func runGH(ctx context.Context, host string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "graphql", "--hostname", host, "-H", "X-Github-Next-Global-ID: 1", "--input", "-")
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%w: gh is not installed", source.ErrUnavailable)
	case errors.As(err, &exit) && exit.ExitCode() == 4:
		return nil, fmt.Errorf("%w: gh is not logged in to %s", source.ErrUnavailable, host)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("gh did not answer in time: %w", ctx.Err())
	case err != nil && stdout.Len() == 0:
		return nil, fmt.Errorf("gh: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

type gqlError struct {
	Type    string   `json:"type"`
	Path    []string `json:"path"`
	Message string   `json:"message"`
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

func (a *Adapter) Describe(ctx context.Context) (source.Description, error) {
	var v struct {
		Viewer struct{ Login string } `json:"viewer"`
	}
	if err := a.query(ctx, a.Host, `query{viewer{login}}`, nil, &v); err != nil {
		return source.Description{}, err
	}
	return source.Description{Protocol: source.Protocol, Account: v.Viewer.Login, Patterns: Patterns}, nil
}

// Patterns find GitHub locators in text: a URL of an issue, a pull
// request or a discussion on the corpus's host, owner/repo#N, and #N of
// the corpus's own repository.
var Patterns = []source.Pattern{
	{Regexp: `https?://${host}/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(?:issues|pull|discussions)/([0-9]+)`,
		Locator: "github:${host}/$1#$2", Scope: "github:${host}/$1"},
	// An owner is letters, digits and hyphens, so a path such as ../x#4
	// is none.
	{Regexp: `(?:^|[^\w./#-])([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+)#([0-9]+)\b`,
		Locator: "github:${host}/$1#$2", Scope: "github:${host}/$1"},
	{Regexp: `(?:^|[^\w/&#])#([0-9]+)\b`,
		Locator: "github:${origin}#$1", Scope: "github:${origin}"},
}

// locator reads github:<host>/<owner>/<repo>#<n>.
var locator = regexp.MustCompile(`^github:([^/:#]+)/([^/#]+)/([^/#]+)#([0-9]+)$`)

// id reads github:<host>:<node id>.
var id = regexp.MustCompile(`^github:([^/:#]+):([A-Za-z0-9_=-]+)$`)

type meta struct {
	Typename   string    `json:"__typename"`
	ID         string    `json:"id"`
	URL        string    `json:"url"`
	UpdatedAt  time.Time `json:"updatedAt"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

const metaFields = `__typename id url updatedAt repository{nameWithOwner}`

func (a *Adapter) observation(host string, m meta) source.Observation {
	return source.Observation{
		Source:    "github:" + host + ":" + m.ID,
		Scope:     "github:" + strings.ToLower(host+"/"+m.Repository.NameWithOwner),
		Locator:   m.URL,
		ChangedAt: m.UpdatedAt,
	}
}

func (a *Adapter) Revision(ctx context.Context, ref string) (source.Observation, error) {
	if m := locator.FindStringSubmatch(ref); m != nil {
		n, _ := strconv.Atoi(m[4])
		var v struct {
			Repository *struct {
				IssueOrPullRequest *meta `json:"issueOrPullRequest"`
				Discussion         *meta `json:"discussion"`
			} `json:"repository"`
		}
		q := `query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){` +
			`issueOrPullRequest(number:$n){... on Issue{` + metaFields + `} ... on PullRequest{` + metaFields + `}} ` +
			`discussion(number:$n){` + metaFields + `}}}`
		if err := a.lookup(ctx, m[1], q, map[string]any{"o": m[2], "r": m[3], "n": n}, &v); err != nil {
			return source.Observation{}, err
		}
		switch {
		case v.Repository == nil:
			return source.Observation{}, fmt.Errorf("no repository %s/%s on %s", m[2], m[3], m[1])
		case v.Repository.IssueOrPullRequest != nil:
			return a.observation(m[1], *v.Repository.IssueOrPullRequest), nil
		case v.Repository.Discussion != nil:
			return a.observation(m[1], *v.Repository.Discussion), nil
		}
		return source.Observation{}, fmt.Errorf("nothing numbered %s in %s/%s", m[4], m[2], m[3])
	}
	host, node, err := parseID(ref)
	if err != nil {
		return source.Observation{}, err
	}
	var v struct {
		Node *meta `json:"node"`
	}
	q := `query($id:ID!){node(id:$id){... on Issue{` + metaFields + `} ... on PullRequest{` + metaFields + `} ... on Discussion{` + metaFields + `}}}`
	if err := a.lookup(ctx, host, q, map[string]any{"id": node}, &v); err != nil {
		return source.Observation{}, err
	}
	if v.Node == nil || v.Node.ID == "" {
		return source.Observation{}, fmt.Errorf("no issue, pull request or discussion %s", ref)
	}
	return a.observation(host, *v.Node), nil
}

func parseID(ref string) (host, node string, err error) {
	m := id.FindStringSubmatch(ref)
	if m == nil {
		return "", "", fmt.Errorf("%q is neither a GitHub source ID nor a GitHub locator", ref)
	}
	return m[1], m[2], nil
}
