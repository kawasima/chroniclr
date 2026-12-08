# Source adapter protocol

An adapter lets Chroniclr observe one kind of outside source, such as GitHub issues or Notion pages. The `github` kind is built in and runs `gh`. Any other kind `<kind>` is served by an executable named `chroniclr-source-<kind>` on `PATH`. A kind is a lowercase name of letters, digits and hyphens, at most 32 characters, starting with a letter; an executable found through a relative entry of `PATH` is not run.

Chroniclr runs the executable without a shell, once per call, with the operation as its only argument. It writes one JSON request on stdin and reads one JSON value from stdout. A call that runs longer than 60 seconds, prints more than 8 MiB, exits with a status other than 0, or prints anything other than exactly one value of the response's shape fails; a field the response does not define fails it too. What the adapter writes on stderr, up to 4096 bytes, is shown in the error. Protocol version 1 is described here.

Hooks never run an adapter. Only `chroniclr sources pending` and `chroniclr sources read` do, and neither runs the adapter of a kind the user's `imports.yaml` grants the corpus nothing of, not even to describe it.

## Operations

`describe` takes `{}` and returns:

```json
{"protocol": 1, "account": "<who the adapter observes as>", "foldScopes": false, "patterns": [{"regexp": "...", "locator": "...", "scope": "..."}]}
```

`account` names who the adapter observes as, in whatever realm that name holds: a login names an account only on its host, so the built-in GitHub adapter answers `<host>/<login>`. It is opaque to Chroniclr and keeps what was observed under different accounts apart. Chroniclr describes a kind once per command, and keeps everything that command lists, resolves and reads of the kind as that account's; the hooks, which run no adapter, use the account the kind was last described as. An adapter must observe only as the account it named: a ref it could see only with other credentials, such as one on another host, is answered `missing`. `foldScopes` says that the kind's scopes name the same thing whatever their case, as GitHub's repository names do; grants are then compared with scopes without case. Each pattern finds references to the kind's sources in local text: commit messages, the lines current work adds, and the text of sources. Every match of `regexp` (Go RE2 syntax) is a reference whose locator and scope are written by the `locator` and `scope` templates: `$1`, `$2`... stand for the match's groups, `${origin}` for the identity of the corpus the text was found in, such as `github.com/owner/repo`, and `${host}` for its first name. `${host}` may appear in `regexp` too. A pattern that uses `${origin}` or `${host}` finds nothing where the corpus's origin cannot be established. A match inside a longer match is part of it. In the text current work adds, only matches that cannot be read as anything else count: a pattern whose match could be a colour such as `#333` finds only in commit messages.

`list` takes `{"cursor": "<cursor>", "scopes": ["<pattern>"...]}` and returns the sources changed since the cursor, the empty cursor meaning all of them:

```json
{"observations": [<observation>...], "next": "<cursor>", "complete": true}
```

`scopes` are the grant patterns the corpus may import from for this kind, with the matching of Go's `path.Match`. A grant permits reading a scope; it does not ask that everything in it be listed. The adapter lists what it lists by its own choice, its listing target, within `scopes`: the built-in GitHub adapter lists its origin's issues, pull requests and discussions when one of `scopes` admits the origin, and nothing else. Sources outside the listing target are observed when an examination or a reference names them. An adapter may list more than `scopes` admit; Chroniclr keeps only those the corpus may import. Chroniclr keeps `next` only when `complete` is true; a listing that stops part way returns `false`, and the next call starts again from the cursor before it. A page that is not complete must give a cursor not given before in the same listing; one that gives none, or one already given, ends the listing as failed. Chroniclr keeps a cursor apart for each account and set of scopes, so a changed grant lists from the start, and lists from the start at least once every seven days, to learn what a listing no longer returns. Listings of one cursor are made one at a time, so each goes on from where the one before ended and none ending late replaces what a later one found.

`revision` takes `{"refs": ["<source ID or locator>"...]}` and answers each, once and in any order:

```json
{"results": [{"ref": "...", "observation": <observation>}, {"ref": "...", "missing": true}]}
```

An observation says which source a locator names and what the adapter can tell of it now without reading it. `missing` says the ref names nothing the account can see: deleted, or out of its reach. An error is for a call that could not be answered at all; every ref of that call is then kept as an attempt that failed, so a source whose observation failed is not known to be as it was.

`read` takes `{"source": "<source ID>"}` and returns the source whole:

```json
{"source": "...", "scope": "...", "locator": "...", "updatedAt": "...", "createdAt": "...", "items": [{"id": "...", "author": "...", "url": "...", "text": "...", "changedAt": "..."}], "references": ["<locator>"]}
```

An observation is `{"source", "scope", "locator", "updatedAt", "createdAt"}`. `source` is the source's identity: stable for as long as the source exists, whatever moves or renames happen to it, and starting with `<kind>:`. `scope` is the unit import permission is granted on, such as a repository, and also starts with `<kind>:`. `locator` is where people find the source now. `updatedAt` is the adapter's sign that the source may have changed: it must move when the content does, may move for other reasons, such as a reaction, and must be computed the same way by `list`, `revision` and `read`, so that the same source unchanged gives the same time from each. `createdAt` is when the source was created. Both are RFC 3339 and required. An item's `changedAt` is when that item was created or last edited.

A read must be whole and must not knowingly mix states: the adapter reads every item each of the source's lists counts, and refuses a read during which something it can see of the source changed. It does not promise the content at one moment, which few services can give: a change it cannot see while it reads may be read in part. What the built-in GitHub adapter checks, before and after reading, is the node, the repository it is in, its title and body, `updatedAt`, and the count of each list of comments and reviews; it reads again if any differs, at most three times, and fails a read whose lists hold fewer or more than they count. A source moved to another repository while it was read is therefore read again in its new scope, which is checked against the policy again. It does not see a change to a reply that leaves every count and the source's `updatedAt` as they were, such as an edit to a reply outside the last 50 comments of a discussion, nor an edit made and undone during a read.

## What Chroniclr does with the answers

Every call goes through one access layer, which holds built-in and external adapters to the same checks: every `source` and `scope` starts with the adapter's kind, IDs, scopes, locators and references are one word each, both times are given, item IDs are unique and not empty, a read returns the source asked for, and each ref of `revision` is answered once. A locator whose scope is known from its pattern is checked before the adapter is asked. Before a source is read, the scope it is in now is checked: as `revision` reports it, or as the listing or `revision` of the same run did a moment before, which spares asking again. The scope of what `read` returns is checked once more before anything of it is kept or shown, so a source that moved out of a permitted scope is not read, or, when it moved in the moment between, read and dropped. A corpus may import from `github:<origin>`, the GitHub issues, pull requests and discussions of its own origin, by default; anything else, every external kind included, needs a grant in the user's `imports.yaml` (see the README), since what an adapter calls a scope is its own to say. A reference whose scope no pattern gave, such as one an examination lists, is resolved with `revision` to learn its scope, and its content is read only if that scope is permitted. Whether a source is permitted is decided from the scope it was last observed in and the policy as it is now, so a grant takes effect without another listing, and a source refused under the policy as it is is not asked about again.

The revision of a snapshot is a SHA-256 over each item's `id`, `author` and `text`, in the order of their IDs, computed by Chroniclr. Reactions, labels, URLs and the order items come in make no revision of their own, and an item edited back to an earlier text gives back the earlier revision.

Snapshots are kept in the user's cache, `$CHRONICLR_CACHE_DIR` or `chroniclr/sources` under the user's cache directory, and are shown to a corpus only if it may import both the scope they were read in and the scope the source was last observed in. `chroniclr examine` takes only a revision a read on this machine kept and permitted. An examination is the agent's statement that it read that revision and what came of it; Chroniclr checks that the revision was read, not that the agent read it.
