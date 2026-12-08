# Source adapter protocol

An adapter lets Chroniclr observe one kind of outside source, such as GitHub issues or Notion pages. The `github` kind is built in and runs `gh`. Any other kind `<kind>` is served by an executable named `chroniclr-source-<kind>` on `PATH`. A kind is a lowercase name of letters, digits and hyphens, at most 32 characters, starting with a letter; an executable found through a relative entry of `PATH` is not run.

Chroniclr runs the executable without a shell, once per call, with the operation as its only argument. It writes one JSON request on stdin and reads one JSON value from stdout. A call that runs longer than 60 seconds, prints more than 8 MiB, exits with a status other than 0, or prints anything other than exactly one value of the response's shape fails; a field the response does not define fails it too. What the adapter writes on stderr, up to 4096 bytes, is shown in the error. Protocol version 1 is described here.

Hooks never run an adapter. Only `chroniclr sources pending` and `chroniclr sources read` do, and neither runs the adapter of a kind the user's `imports.yaml` grants the corpus nothing of, not even to describe it.

## Operations

`describe` takes `{}` and returns:

```json
{"protocol": 1, "account": "<who the adapter observes as>", "foldScopes": false, "patterns": [{"regexp": "...", "locator": "...", "scope": "..."}]}
```

`account` keeps what was observed under different accounts apart. `foldScopes` says that the kind's scopes name the same thing whatever their case, as GitHub's repository names do; grants are then compared with scopes without case. Each pattern finds references to the kind's sources in local text: commit messages, the lines current work adds, and the text of sources. Every match of `regexp` (Go RE2 syntax) is a reference whose locator and scope are written by the `locator` and `scope` templates: `$1`, `$2`... stand for the match's groups, `${origin}` for the identity of the corpus the text was found in, such as `github.com/owner/repo`, and `${host}` for its first name. `${host}` may appear in `regexp` too. A pattern that uses `${origin}` or `${host}` finds nothing where the corpus's origin cannot be established. A match inside a longer match is part of it. In the text current work adds, only matches that cannot be read as anything else count: a pattern whose match could be a colour such as `#333` finds only in commit messages.

`list` takes `{"cursor": "<cursor>", "scopes": ["<pattern>"...]}` and returns the sources changed since the cursor, the empty cursor meaning all of them:

```json
{"observations": [<observation>...], "next": "<cursor>", "complete": true}
```

`scopes` are the grant patterns the corpus may import from for this kind, with the matching of Go's `path.Match`. The adapter lists every source whose scope one of them matches, and may list more; Chroniclr keeps only those the corpus may import. Chroniclr keeps `next` only when `complete` is true; a listing that stops part way returns `false`, and the next call starts again from the cursor before it. A page that is not complete must give a cursor not given before in the same listing; one that gives none, or one already given, ends the listing as failed. Chroniclr keeps a cursor apart for each account and set of scopes, so a changed grant lists from the start, and lists from the start at least once every seven days, to learn what a listing no longer returns.

`revision` takes `{"refs": ["<source ID or locator>"...]}` and answers each, once and in any order:

```json
{"results": [{"ref": "...", "observation": <observation>}, {"ref": "...", "missing": true}]}
```

An observation says which source a locator names and what the adapter can tell of it now without reading it. `missing` says the ref names nothing the account can see: deleted, or out of its reach. An error is for a call that could not be answered at all.

`read` takes `{"source": "<source ID>"}` and returns the source whole:

```json
{"source": "...", "scope": "...", "locator": "...", "updatedAt": "...", "createdAt": "...", "items": [{"id": "...", "author": "...", "url": "...", "text": "...", "changedAt": "..."}], "references": ["<locator>"]}
```

An observation is `{"source", "scope", "locator", "updatedAt", "createdAt"}`. `source` is the source's identity: stable for as long as the source exists, whatever moves or renames happen to it, and starting with `<kind>:`. `scope` is the unit import permission is granted on, such as a repository, and also starts with `<kind>:`. `locator` is where people find the source now. `updatedAt` is the adapter's sign that the source may have changed: it must move when the content does, may move for other reasons, such as a reaction, and must be computed the same way by `list`, `revision` and `read`, so that the same source unchanged gives the same time from each. `createdAt` is when the source was created. Both are RFC 3339 and required. An item's `changedAt` is when that item was created or last edited.

A read must be consistent: the items are the source's content at one moment, not parts taken at different times. How to ensure it is the adapter's: the built-in GitHub adapter compares the source's `updatedAt` and the count of each list of comments, reviews and replies before and after reading, reads again if they differ, at most three times, and fails a read whose lists hold fewer or more than they count. An edit to an older comment made and undone during a read is not seen.

## What Chroniclr does with the answers

Every call goes through one access layer, which holds built-in and external adapters to the same checks: every `source` and `scope` starts with the adapter's kind, IDs, scopes, locators and references are one word each, both times are given, item IDs are unique and not empty, a read returns the source asked for, and each ref of `revision` is answered once. A locator whose scope is known from its pattern is checked before the adapter is asked. Before a source is read, the scope it is in now is checked: as `revision` reports it, or as the listing or `revision` of the same run did a moment before, which spares asking again. The scope of what `read` returns is checked once more before anything of it is kept or shown, so a source that moved out of a permitted scope is not read, or, when it moved in the moment between, read and dropped. A corpus may import from `github:<origin>`, the GitHub issues, pull requests and discussions of its own origin, by default; anything else, every external kind included, needs a grant in the user's `imports.yaml` (see the README), since what an adapter calls a scope is its own to say. A reference whose scope no pattern gave, such as one an examination lists, is resolved with `revision` to learn its scope, and its content is read only if that scope is permitted. Whether a source is permitted is decided from the scope it was last observed in and the policy as it is now, so a grant takes effect without another listing, and a source refused under the policy as it is is not asked about again.

The revision of a snapshot is a SHA-256 over each item's `id`, `author` and `text`, in the order of their IDs, computed by Chroniclr. Reactions, labels, URLs and the order items come in make no revision of their own, and an item edited back to an earlier text gives back the earlier revision.

Snapshots are kept in the user's cache, `$CHRONICLR_CACHE_DIR` or `chroniclr/sources` under the user's cache directory, and are shown to a corpus only if it may import both the scope they were read in and the scope the source was last observed in. `chroniclr examine` takes only a revision a read on this machine kept and permitted. An examination is the agent's statement that it read that revision and what came of it; Chroniclr checks that the revision was read, not that the agent read it.
