package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kawasima/chroniclr/internal/source"
)

// schema holds, for each type a query selects fields of in a fragment,
// the fields GitHub's GraphQL schema gives it that this adapter uses.
// GitHub refuses a query naming a field its type lacks, even in a
// fragment that cannot match.
var schema = map[string][]string{
	"Issue":             {"__typename", "id", "url", "createdAt", "updatedAt", "lastEditedAt", "repository", "title", "body", "author", "comments"},
	"PullRequest":       {"__typename", "id", "url", "createdAt", "updatedAt", "lastEditedAt", "repository", "title", "body", "author", "comments", "reviews"},
	"Discussion":        {"__typename", "id", "url", "createdAt", "updatedAt", "lastEditedAt", "repository", "title", "body", "author", "comments"},
	"PullRequestReview": {"id", "url", "body", "author", "createdAt", "lastEditedAt", "comments"},
	"DiscussionComment": {"id", "url", "body", "author", "createdAt", "lastEditedAt", "replies"},
}

var fragment = regexp.MustCompile(`\.\.\. on (\w+)\{`)

// checkFragments fails when a fragment of q selects, at its top, a field
// its type does not have.
func checkFragments(q string) error {
	for _, m := range fragment.FindAllStringSubmatchIndex(q, -1) {
		typ, depth, parens, word := q[m[2]:m[3]], 0, 0, ""
		fields := schema[typ]
		if fields == nil {
			return fmt.Errorf("a fragment on %s, which the test schema does not know", typ)
		}
		flush := func() error {
			name := word[strings.LastIndex(word, ":")+1:]
			word = ""
			if name != "" && !slices.Contains(fields, name) {
				return fmt.Errorf("%s has no field %s", typ, name)
			}
			return nil
		}
	scan:
		for _, c := range q[m[1]:] {
			switch {
			case c == '(':
				parens++
			case c == ')':
				parens--
			case parens > 0:
			case c == '{':
				if depth == 0 {
					if err := flush(); err != nil {
						return err
					}
				}
				depth++
			case c == '}':
				if depth == 0 {
					if err := flush(); err != nil {
						return err
					}
					break scan
				}
				depth--
			case depth > 0:
			case c == ' ':
				if err := flush(); err != nil {
					return err
				}
			default:
				word += string(c)
			}
		}
	}
	return nil
}

// fakeGH answers GraphQL requests by the first route whose key the query
// holds, each route giving its responses in turn and repeating the last.
// It refuses a query whose fragments name fields their types lack.
type fakeGH struct {
	mu      sync.Mutex
	routes  [][2]any // key string, responses []string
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
		Query string `json:"query"`
	}
	json.Unmarshal(body, &req)
	f.queries = append(f.queries, req.Query)
	if err := checkFragments(req.Query); err != nil {
		return []byte(`{"errors":[{"message":"` + err.Error() + `"}]}`), nil
	}
	for i, r := range f.routes {
		key, rs := r[0].(string), r[1].([]string)
		if strings.Contains(req.Query, key) {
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

var ctx = context.Background()

const (
	t1 = `"2026-12-01T00:00:00Z"`
	t2 = `"2026-12-02T00:00:00Z"`
	t3 = `"2026-12-03T00:00:00Z"`
)

func metaJSON(typ, id, updated string) string {
	return `"__typename":"` + typ + `","id":"` + id + `","url":"https://github.com/Me/App/x","createdAt":` + t1 + `,"updatedAt":` + updated + `,"lastEditedAt":null,"repository":{"nameWithOwner":"Me/App"}`
}

// discussion is a discussion whose node was updated at t1 and whose last
// reply came at t3.
var discussion = metaJSON("Discussion", "D_1", t1) + `,"lastComments":{"nodes":[{"createdAt":` + t2 + `,"lastEditedAt":null,"replies":{"nodes":[{"createdAt":` + t3 + `,"lastEditedAt":null}]}}]}`

func TestRevisionResolvesLocatorsAndIDs(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("number:$n", `{"data":{"repository":{"issueOrPullRequest":{`+metaJSON("Issue", "I_1", t1)+`},"discussion":null}},"errors":[{"type":"NOT_FOUND"}]}`,
			`{"data":{"repository":{"issueOrPullRequest":null,"discussion":null}},"errors":[{"type":"NOT_FOUND"},{"type":"NOT_FOUND"}]}`).
		on("nodes(ids", `{"data":{"nodes":[{`+discussion+`},null]},"errors":[{"type":"NOT_FOUND","path":["nodes",1]}]}`)
	rs, err := adapter(f).Revision(ctx, []string{"github:github.com/me/app#12", "github:github.com/me/app#13", "github:github.com:D_1", "github:github.com:I_gone"})
	if err != nil || len(rs) != 4 {
		t.Fatalf("%+v %v", rs, err)
	}
	got := map[string]string{}
	for _, r := range rs {
		got[r.Ref] = "missing"
		if r.Observation != nil {
			got[r.Ref] = r.Observation.Source + " " + r.Observation.Scope
		}
	}
	want := map[string]string{
		"github:github.com/me/app#12": "github:github.com:I_1 github:github.com/me/app",
		"github:github.com/me/app#13": "missing",
		"github:github.com:D_1":       "github:github.com:D_1 github:github.com/me/app",
		"github:github.com:I_gone":    "missing",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s", k, got[k], v)
		}
	}
	if _, err := adapter(&fakeGH{}).Revision(ctx, []string{"notion:abc"}); err == nil {
		t.Fatal("accepted a reference of another kind")
	}
}

func TestTheHintIsTheSameWhereverItIsGiven(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("discussions(", `{"data":{"repository":{"hasDiscussionsEnabled":true,"discussions":{"pageInfo":{"hasNextPage":false},"nodes":[{`+discussion+`}]}}}}`).
		on("issues(", `{"data":{"repository":{"issues":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`).
		on("pullRequests(", `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`).
		on("nodes(ids", `{"data":{"nodes":[{`+discussion+`}]}}`).
		on("nComments", `{"data":{"node":{`+discussion+`,"title":"t","body":"b","author":null,"nComments":{"totalCount":0}}}}`).
		on("comments(first", `{"data":{"node":{"comments":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`)
	a := adapter(f)
	l, err := a.List(ctx, []string{"github:github.com/me/app"}, "")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := a.Revision(ctx, []string{"github:github.com:D_1"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.Read(ctx, "github:github.com:D_1")
	if err != nil {
		t.Fatal(err)
	}
	listed, resolved, read := l.Observations[0].UpdatedAt, rs[0].Observation.UpdatedAt, s.UpdatedAt
	if !listed.Equal(resolved) || !listed.Equal(read) || listed.Format("02") != "03" {
		t.Fatalf("listed %s, resolved %s, read %s", listed, resolved, read)
	}
}

func postJSON(id, body string) string {
	return `{"id":"` + id + `","url":"u","body":"` + body + `","author":{"login":"bob"},"createdAt":` + t1 + `,"lastEditedAt":null}`
}

func prHead(comments, reviews int) string {
	return fmt.Sprintf(`{"data":{"node":{%s,"title":"Use A","body":"Fixes #7","author":{"login":"alice"},"nComments":{"totalCount":%d},"nReviews":{"totalCount":%d}}}}`,
		metaJSON("PullRequest", "PR_1", t2), comments, reviews)
}

func TestReadReadsEveryPage(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("nComments", prHead(2, 1)).
		on("... on PullRequest{comments(", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"c1"},"nodes":[`+postJSON("C_1", "one")+`]}}}}`,
			`{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+postJSON("C_2", "see corp/lib#3")+`]}}}}`).
		on("... on PullRequest{reviews(", `{"data":{"node":{"reviews":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"R_1","url":"u","body":"ok","author":null,"createdAt":`+t1+`,"lastEditedAt":null,"comments":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"r1"},"nodes":[`+postJSON("RC_1", "nit")+`]}}]}}}}`).
		on("... on PullRequestReview{comments(", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+postJSON("RC_2", "nit 2")+`]}}}}`)
	s, err := adapter(f).Read(ctx, "github:github.com:PR_1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range s.Items {
		ids = append(ids, it.ID)
	}
	if want := []string{"title", "body", "comments:C_1", "comments:C_2", "reviews:R_1", "comments:RC_1", "comments:RC_2"}; !slices.Equal(ids, want) {
		t.Errorf("items %v", ids)
	}
	if want := []string{"github:github.com/me/app#7", "github:github.com/corp/lib#3"}; !slices.Equal(s.References, want) {
		t.Errorf("references %v", s.References)
	}
}

func TestAReadIsKeptOnlyWhenNothingMovedWhileReading(t *testing.T) {
	t.Parallel()
	comments := `{"data":{"node":{"comments":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`
	issue := func(n int) string {
		return fmt.Sprintf(`{"data":{"node":{%s,"title":"t","body":"b","author":null,"nComments":{"totalCount":%d}}}}`, metaJSON("Issue", "I_1", t1), n)
	}
	// A comment is deleted while it is read: the count moves, nothing else.
	f := (&fakeGH{}).on("nComments", issue(1), issue(0), issue(0), issue(0)).on("comments(first", comments)
	if _, err := adapter(f).Read(ctx, "github:github.com:I_1"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.queries); n != 6 {
		t.Errorf("%d queries: read once more", n)
	}
	// It keeps moving: no snapshot.
	f = (&fakeGH{}).on("nComments", issue(1), issue(2), issue(3), issue(4), issue(5), issue(6)).on("comments(first", comments)
	if _, err := adapter(f).Read(ctx, "github:github.com:I_1"); err == nil {
		t.Fatal("a source that kept changing was read")
	}
}

func TestAListThatGaveFewerPostsThanItCountsFails(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("nComments", fmt.Sprintf(`{"data":{"node":{%s,"title":"t","body":"b","author":null,"nComments":{"totalCount":2}}}}`, metaJSON("Issue", "I_1", t1))).
		on("comments(first", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+postJSON("C_1", "one")+`]}}}}`)
	if _, err := adapter(f).Read(ctx, "github:github.com:I_1"); err == nil || !strings.Contains(err.Error(), "1 of 2") {
		t.Fatalf("err %v", err)
	}
}

func TestLaterRepliesAreAskedOfTheirOwnType(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("nComments", `{"data":{"node":{`+discussion+`,"title":"t","body":"b","author":null,"nComments":{"totalCount":1}}}}`).
		on("... on DiscussionComment{replies(", `{"data":{"node":{"replies":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[`+postJSON("DR_2", "x")+`]}}}}`).
		on("... on Discussion{comments(", `{"data":{"node":{"comments":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"id":"DC_1","url":"u","body":"x","author":null,"createdAt":`+t1+`,"lastEditedAt":null,"replies":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"r"},"nodes":[`+postJSON("DR_1", "x")+`]}}]}}}}`)
	if _, err := adapter(f).Read(ctx, "github:github.com:D_1"); err != nil {
		t.Fatal(err)
	}
}

func TestEveryQueryAsksFieldsItsTypesHave(t *testing.T) {
	t.Parallel()
	queries := []string{
		`query{node(id:$id){` + onEach(metaOf) + `}}`,
		`... on DiscussionComment{` + listOf("replies", "") + `}`,
		`... on PullRequestReview{` + listOf("comments", "") + `}`,
	}
	for _, q := range queries {
		if err := checkFragments(q); err != nil {
			t.Error(err)
		}
	}
	// The check finds what it is for.
	if err := checkFragments(`... on PullRequestReview{replies(first:1){nodes{id}}}`); err == nil {
		t.Error("the check let a field of another type through")
	}
}

func TestAReadWithErrorsBesideItsDataFails(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("nComments", fmt.Sprintf(`{"data":{"node":{%s,"title":"t","body":"b","author":null,"nComments":{"totalCount":2}}}}`, metaJSON("Issue", "I_1", t1))).
		on("comments(", `{"data":{"node":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[null]}}},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible"}]}`)
	if _, err := adapter(f).Read(ctx, "github:github.com:I_1"); err == nil {
		t.Fatal("a read GitHub answered only in part was taken whole")
	}
}

func TestListListsTheOriginOnlyWhenAScopeAdmitsIt(t *testing.T) {
	t.Parallel()
	f := &fakeGH{}
	l, err := adapter(f).List(ctx, []string{"github:github.com/corp/*"}, "")
	if err != nil || len(l.Observations) != 0 || !l.Complete || len(f.queries) != 0 {
		t.Fatalf("%+v %v %d", l, err, len(f.queries))
	}
	f = (&fakeGH{}).
		on("issues(", `{"data":{"repository":{"issues":{"pageInfo":{"hasNextPage":false},"nodes":[{`+metaJSON("Issue", "I_2", t3)+`},{`+metaJSON("Issue", "I_1", t1)+`}]}}}}`).
		on("pullRequests(", `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`).
		on("discussions(", `{"data":{"repository":{"hasDiscussionsEnabled":false,"discussions":null}}}`)
	l, err = adapter(f).List(ctx, []string{"github:github.com/ME/*"}, `{"since":"2026-12-02T00:00:00Z"}`)
	if err != nil || len(l.Observations) != 1 || l.Observations[0].Source != "github:github.com:I_2" || !strings.Contains(l.Next, "2026-12-03") {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestAListingThatRepeatsAPageStops(t *testing.T) {
	t.Parallel()
	page := `{"data":{"repository":{"issues":{"pageInfo":{"hasNextPage":true,"endCursor":"same"},"nodes":[{` + metaJSON("Issue", "I_1", t3) + `}]}}}}`
	f := (&fakeGH{}).on("issues(", page)
	if _, err := adapter(f).List(ctx, []string{"github:github.com/me/app"}, ""); err == nil {
		t.Fatal("a listing repeating its cursor went on")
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

func TestWithoutGhNothingCanBeObserved(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := runGH(context.Background(), "github.com", []byte("{}")); !errors.Is(err, source.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestTheAccountIsTheLoginOnTheOriginsHostAndOnlyThere(t *testing.T) {
	t.Parallel()
	viewer := `{"data":{"viewer":{"login":"me"}}}`
	for host, want := range map[string]string{"github.com": "github.com/me", "GHE.example": "ghe.example/me"} {
		a := adapter((&fakeGH{}).on("viewer", viewer))
		a.Host = host
		if d, err := a.Describe(ctx); err != nil || d.Account != want {
			t.Errorf("%s: %q %v", host, d.Account, err)
		}
	}
	// What is on another host is another login's: not asked about.
	f := &fakeGH{}
	rs, err := adapter(f).Revision(ctx, []string{"github:ghe.example/me/app#1", "github:ghe.example:I_1"})
	if err != nil || len(rs) != 2 || !rs[0].Missing || !rs[1].Missing || len(f.queries) != 0 {
		t.Fatalf("%+v %v %d", rs, err, len(f.queries))
	}
	if _, err := adapter(f).Read(ctx, "github:ghe.example:I_1"); err == nil || len(f.queries) != 0 {
		t.Fatalf("read another host: %v", err)
	}
}

func TestASourceIsNamedTheSameWhateverTheCaseOfItsHost(t *testing.T) {
	t.Parallel()
	f := (&fakeGH{}).
		on("number:$n", `{"data":{"repository":{"issueOrPullRequest":{`+metaJSON("Issue", "I_1", t1)+`},"discussion":null}},"errors":[{"type":"NOT_FOUND"}]}`).
		on("nodes(ids", `{"data":{"nodes":[{`+discussion+`}]}}`)
	rs, err := adapter(f).Revision(ctx, []string{"github:GitHub.com/me/app#12", "github:GITHUB.COM:D_1"})
	if err != nil || len(rs) != 2 {
		t.Fatalf("%+v %v", rs, err)
	}
	for _, r := range rs {
		if r.Observation == nil || !strings.HasPrefix(r.Observation.Source, "github:github.com:") {
			t.Errorf("%s: %+v", r.Ref, r.Observation)
		}
	}
}

func TestTheScopeOfEveryLocatorIsKnownFromItAlone(t *testing.T) {
	t.Parallel()
	d := map[string]source.Description{Kind: {Patterns: Patterns}}
	for _, text := range []string{"https://github.com/Corp/Lib/issues/3", "see corp/lib#3", "fixes #3"} {
		for _, r := range source.Find(text, "github.com/corp/lib", d) {
			if got := source.ScopeOf(r.Locator, "github.com/corp/lib", d); got != r.Scope {
				t.Errorf("%s: %q, want %q", r.Locator, got, r.Scope)
			}
		}
	}
	// Every locator the adapter resolves, whatever the case of its host.
	for _, l := range []string{"github:GITHUB.COM/corp/secret#3", "github:GitHub.com/Corp/Secret#3"} {
		if !locator.MatchString(l) || source.ScopeOf(l, "github.com/corp/lib", d) == "" {
			t.Errorf("%s: resolved, but its scope is not known before", l)
		}
	}
	// What no pattern reads whole is not resolved either.
	odd := "github:github.com/corp/secret#3/x"
	f := &fakeGH{}
	rs, err := adapter(f).Revision(ctx, []string{odd})
	if source.ScopeOf(odd, "github.com/corp/lib", d) != "" || err != nil || len(rs) != 1 || !rs[0].Missing || len(f.queries) != 0 {
		t.Errorf("%+v %v %d", rs, err, len(f.queries))
	}
}

func TestASourceMovedWhileItIsReadIsReadAgain(t *testing.T) {
	t.Parallel()
	comments := `{"data":{"node":{"comments":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`
	issue := func(repo, body string) string {
		m := strings.Replace(metaJSON("Issue", "I_1", t1), `"nameWithOwner":"Me/App"`, `"nameWithOwner":"`+repo+`"`, 1)
		return fmt.Sprintf(`{"data":{"node":{%s,"title":"t","body":%q,"author":null,"nComments":{"totalCount":0}}}}`, m, body)
	}
	// Moved to another repository while it was read, with nothing else
	// GitHub shows changing; then its body is edited.
	f := (&fakeGH{}).on("nComments", issue("Me/App", "b"), issue("Corp/Lib", "b"), issue("Corp/Lib", "b"), issue("Corp/Lib", "c"), issue("Corp/Lib", "c")).on("comments(first", comments)
	s, err := adapter(f).Read(ctx, "github:github.com:I_1")
	if err != nil {
		t.Fatal(err)
	}
	if s.Scope != "github:github.com/corp/lib" || s.Items[1].Text != "c" {
		t.Fatalf("%s %q", s.Scope, s.Items[1].Text)
	}
	if n := len(f.queries); n != 9 {
		t.Errorf("%d queries, want three reads", n)
	}
}
