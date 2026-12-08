package github

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kawasima/chroniclr/internal/source"
)

// fakeGH answers GraphQL requests by the first route whose key the query
// holds, each route giving its responses in turn and repeating the last.
type fakeGH struct {
	mu     sync.Mutex
	routes [][2]any // key string, responses []string
	asked  []string
	// queries are the queries asked, in turn.
	queries []string
}

func (f *fakeGH) on(key string, responses ...string) *fakeGH {
	f.routes = append(f.routes, [2]any{key, responses})
	return f
}

func (f *fakeGH) run(_ context.Context, host string, body []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	json.Unmarshal(body, &req)
	f.queries = append(f.queries, req.Query)
	for i, r := range f.routes {
		key, rs := r[0].(string), r[1].([]string)
		if strings.Contains(req.Query, key) {
			f.asked = append(f.asked, key)
			if len(rs) > 1 {
				f.routes[i][1] = rs[1:]
			}
			return []byte(rs[0]), nil
		}
	}
	return nil, errors.New("unexpected query " + req.Query)
}

func adapter(f *fakeGH) *Adapter {
	return &Adapter{Host: "github.com", Owner: "me", Repo: "app", Run: f.run}
}

const issueMeta = `{"__typename":"Issue","id":"I_1","url":"https://github.com/Me/App/issues/12","updatedAt":"2026-12-01T00:00:00Z","repository":{"nameWithOwner":"Me/App"}}`

func TestRevisionResolvesALocator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := (&fakeGH{}).on("issueOrPullRequest", `{"data":{"repository":{"issueOrPullRequest":`+issueMeta+`,"discussion":null}},"errors":[{"type":"NOT_FOUND"}]}`)
	o, err := adapter(f).Revision(ctx, "github:github.com/me/app#12")
	if err != nil || o.Source != "github:github.com:I_1" || o.Scope != "github:github.com/me/app" || o.Locator != "https://github.com/Me/App/issues/12" {
		t.Fatalf("%+v %v", o, err)
	}
	d := (&fakeGH{}).on("issueOrPullRequest", `{"data":{"repository":{"issueOrPullRequest":null,"discussion":{"__typename":"Discussion","id":"D_1","url":"u","updatedAt":"2026-12-01T00:00:00Z","repository":{"nameWithOwner":"me/app"}}}}}`)
	if o, err := adapter(d).Revision(ctx, "github:github.com/me/app#3"); err != nil || o.Source != "github:github.com:D_1" {
		t.Fatalf("a discussion: %+v %v", o, err)
	}
	if _, err := adapter(&fakeGH{}).Revision(ctx, "notion:abc"); err == nil {
		t.Fatal("accepted a reference of another kind")
	}
}

func TestReadReadsEveryPage(t *testing.T) {
	t.Parallel()
	head := `{"data":{"node":{"__typename":"PullRequest","id":"PR_1","url":"u","updatedAt":"2026-12-02T00:00:00Z","title":"Use A","body":"Fixes #7","author":{"login":"alice"},"createdAt":"2026-12-01T00:00:00Z","lastEditedAt":null,"repository":{"nameWithOwner":"me/app"}}}}`
	post := func(id, body string) string {
		return `{"id":"` + id + `","url":"u","body":"` + body + `","author":{"login":"bob"},"createdAt":"2026-12-01T00:00:00Z","lastEditedAt":null}`
	}
	f := (&fakeGH{}).
		on("title body", head).
		on("PullRequestReview", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+post("RC_2", "late")+`]}}}}`).
		on("... on PullRequest{comments(", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"c1"},"nodes":[`+post("IC_1", "first")+`]}}}}`,
			`{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+post("IC_2", "see other/lib#4")+`]}}}}`).
		on("... on PullRequest{reviews(", `{"data":{"node":{"reviews":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"PRR_1","url":"u","body":"LGTM","author":{"login":"carol"},"createdAt":"2026-12-01T00:00:00Z","lastEditedAt":null,`+
			`"comments":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"r1"},"nodes":[`+post("RC_1", "nit")+`]}}]}}}}`)
	s, err := adapter(f).Read(context.Background(), "github:github.com:PR_1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range s.Items {
		ids = append(ids, it.ID)
	}
	want := []string{"title", "body", "comments:IC_1", "comments:IC_2", "reviews:PRR_1", "comments:RC_1", "comments:RC_2"}
	if !slices.Equal(ids, want) {
		t.Errorf("items %v, want %v", ids, want)
	}
	if refs := []string{"github:github.com/me/app#7", "github:github.com/other/lib#4"}; !slices.Equal(s.References, refs) {
		t.Errorf("references %v, want %v", s.References, refs)
	}
}

func TestReadAgainWhenTheSourceChangesMeanwhile(t *testing.T) {
	t.Parallel()
	at := func(t string) string {
		return `{"data":{"node":{"__typename":"Issue","id":"I_1","url":"u","updatedAt":"` + t + `","title":"x","body":"y","createdAt":"2026-12-01T00:00:00Z","repository":{"nameWithOwner":"me/app"}}}}`
	}
	comments := `{"data":{"node":{"comments":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`
	f := (&fakeGH{}).on("title body", at("2026-12-01T00:00:00Z"), at("2026-12-02T00:00:00Z"), at("2026-12-02T00:00:00Z")).on("comments(", comments)
	if _, err := adapter(f).Read(context.Background(), "github:github.com:I_1"); err != nil {
		t.Fatalf("read again: %v", err)
	}
	moving := (&fakeGH{}).on("title body", at("2026-12-01T00:00:00Z"), at("2026-12-02T00:00:00Z"), at("2026-12-03T00:00:00Z"),
		at("2026-12-04T00:00:00Z"), at("2026-12-05T00:00:00Z"), at("2026-12-06T00:00:00Z")).on("comments(", comments)
	if _, err := adapter(moving).Read(context.Background(), "github:github.com:I_1"); err == nil || !strings.Contains(err.Error(), "kept changing") {
		t.Fatalf("a source that keeps changing: %v", err)
	}
}

func TestPatternsFindGitHubLocators(t *testing.T) {
	t.Parallel()
	d := map[string]source.Description{Kind: {Patterns: Patterns}}
	text := "Closes #12, see Corp/Lib#3 and https://github.com/me/app/discussions/9, not https://gitlab.com/me/app/issues/1 or &#38; or a/b#c or ../x#4 or .a/b#5."
	var got []string
	for _, r := range source.Find(text, "github.com/me/app", d) {
		got = append(got, r.Locator+" "+r.Scope)
	}
	want := []string{
		"github:github.com/me/app#12 github:github.com/me/app",
		"github:github.com/Corp/Lib#3 github:github.com/Corp/Lib",
		"github:github.com/me/app#9 github:github.com/me/app",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestListStopsAtTheCursorAndDatesDiscussionsByReplies(t *testing.T) {
	t.Parallel()
	meta := func(id, at string) string {
		return `{"__typename":"Issue","id":"` + id + `","url":"u","updatedAt":"` + at + `","repository":{"nameWithOwner":"me/app"}}`
	}
	f := (&fakeGH{}).
		on("issues(first", `{"data":{"repository":{"issues":{"pageInfo":{"hasNextPage":true,"endCursor":"x"},"nodes":[`+meta("I_2", "2026-12-05T00:00:00Z")+`,`+meta("I_1", "2026-11-01T00:00:00Z")+`]}}}}`).
		on("pullRequests(first", `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`).
		on("discussions(first", `{"data":{"repository":{"hasDiscussionsEnabled":true,"discussions":{"pageInfo":{"hasNextPage":false},"nodes":[`+
			`{"__typename":"Discussion","id":"D_1","url":"u","updatedAt":"2026-11-01T00:00:00Z","repository":{"nameWithOwner":"me/app"},`+
			`"comments":{"nodes":[{"createdAt":"2026-11-02T00:00:00Z","replies":{"nodes":[{"createdAt":"2026-12-07T00:00:00Z"}]}}]}}]}}}}`)
	l, err := adapter(f).List(context.Background(), `{"since":"2026-12-01T00:00:00Z"}`)
	if err != nil || !l.Complete || len(l.Observations) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	if d := l.Observations[1]; d.Source != "github:github.com:D_1" || d.ChangedAt.Format("2006-01-02") != "2026-12-07" {
		t.Errorf("discussion %+v", d)
	}
	if l.Next != `{"since":"2026-12-05T00:00:00Z"}` {
		t.Errorf("next %s", l.Next)
	}
}

func TestWithoutGhNothingCanBeObserved(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := runGH(context.Background(), "github.com", []byte("{}")); !errors.Is(err, source.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestLaterRepliesAreAskedOfTheirOwnType(t *testing.T) {
	t.Parallel()
	head := `{"data":{"node":{"__typename":"Discussion","id":"D_1","url":"u","updatedAt":"2026-12-02T00:00:00Z","title":"t","body":"b","createdAt":"2026-12-01T00:00:00Z","repository":{"nameWithOwner":"me/app"}}}}`
	post := func(id string) string {
		return `{"id":"` + id + `","url":"u","body":"x","createdAt":"2026-12-01T00:00:00Z"}`
	}
	f := (&fakeGH{}).
		on("title body", head).
		on("... on DiscussionComment{replies(", `{"data":{"node":{"replies":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+post("DR_2")+`]}}}}`).
		on("... on Discussion{comments(", `{"data":{"node":{"comments":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{`+post("DC_1")[1:len(post("DC_1"))-1]+
			`,"replies":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"r"},"nodes":[`+post("DR_1")+`]}}]}}}}`)
	if _, err := adapter(f).Read(context.Background(), "github:github.com:D_1"); err != nil {
		t.Fatal(err)
	}
	for _, q := range f.queries {
		if strings.Contains(q, "PullRequestReview{replies") || strings.Contains(q, "DiscussionComment{comments") {
			t.Errorf("a field asked of a type that has none: %s", q)
		}
	}
}

func TestAReadWithErrorsBesideItsDataFails(t *testing.T) {
	t.Parallel()
	head := `{"data":{"node":{"__typename":"Issue","id":"I_1","url":"u","updatedAt":"2026-12-02T00:00:00Z","title":"t","body":"b","createdAt":"2026-12-01T00:00:00Z","repository":{"nameWithOwner":"me/app"}}}}`
	f := (&fakeGH{}).on("title body", head).
		on("comments(", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[null]}}},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible"}]}`)
	if _, err := adapter(f).Read(context.Background(), "github:github.com:I_1"); err == nil {
		t.Fatal("a read GitHub answered only in part was taken whole")
	}
}
