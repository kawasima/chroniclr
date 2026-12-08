# Source adapter protocol

An adapter lets Chroniclr observe one kind of outside source, such as GitHub issues or Notion pages. The `github` kind is built in and runs `gh`. Any other kind `<kind>` is served by an executable named `chroniclr-source-<kind>` on `PATH`. A kind is a lowercase name of letters, digits and hyphens, at most 32 characters, starting with a letter; an executable found through a relative entry of `PATH` is not run.

Chroniclr runs the executable without a shell, once per call, with the operation as its only argument. It writes one JSON request on stdin and reads one JSON value from stdout. A call that runs longer than 60 seconds, prints more than 8 MiB, exits with a status other than 0, or prints anything other than exactly one value of the response's shape fails; a field the response does not define fails it too. What the adapter writes on stderr, up to 4096 bytes, is shown in the error. Protocol version 1 is described here.

Hooks never run an adapter. Only `chroniclr sources pending` and `chroniclr sources read` do.

## Operations

`describe` takes `{}` and returns:

```json
{"protocol": 1, "account": "<who the adapter observes as>", "patterns": [{"regexp": "...", "locator": "...", "scope": "..."}]}
```

`account` keeps the catalogs of different accounts apart. Each pattern finds references to the kind's sources in local text: commit messages, the lines current work adds, and the text of sources. Every match of `regexp` (Go RE2 syntax) is a reference whose locator and scope are written by the `locator` and `scope` templates: `$1`, `$2`... stand for the match's groups, `${origin}` for the identity of the corpus the text was found in, such as `github.com/owner/repo`, and `${host}` for its first name. `${host}` may appear in `regexp` too. A pattern that uses `${origin}` or `${host}` finds nothing where the corpus's origin cannot be established. A match inside a longer match is part of it.

`list` takes `{"cursor": "<cursor>"}` and returns the sources changed since the cursor, the empty cursor meaning all of them:

```json
{"observations": [<observation>...], "next": "<cursor>", "complete": true}
```

The adapter decides which sources it lists, from its own configuration. Chroniclr keeps those the corpus may import, and keeps `next` only when `complete` is true; a listing that stops part way returns `false`, and the next call starts again from the cursor before it. A page that is not complete must move the cursor on; one that does not ends the listing as failed.

`revision` takes `{"source": "<source ID or locator>"}` and returns the observation of that source as it is now: which source a locator names, its current scope and when its content last changed. It reads nothing more than that.

`read` takes `{"source": "<source ID>"}` and returns the source whole:

```json
{"source": "...", "scope": "...", "locator": "...", "revision": "...", "changedAt": "...", "items": [{"id": "...", "author": "...", "url": "...", "text": "...", "changedAt": "..."}], "references": ["<locator>"]}
```

An observation is `{"source", "scope", "locator", "revision", "changedAt"}`. `source` is the source's identity: stable for as long as the source exists, whatever moves or renames happen to it, and starting with `<kind>:`. `scope` is the unit import permission is granted on, such as a repository, and also starts with `<kind>:`. `locator` is where people find the source now. `changedAt` is when its content last changed as far as the adapter can tell, in RFC 3339. `revision` may be left out everywhere: Chroniclr computes a snapshot's revision itself from its items, and replaces any the adapter gives.

## What Chroniclr does with the answers

Every call goes through one access layer. A locator whose scope is known from its pattern is checked before the adapter is asked; the scope the adapter reports is checked again before anything of the source is read or shown, so a source that moved out of a permitted scope is not read. A corpus may import from `github:<origin>`, the GitHub issues, pull requests and discussions of its own origin, by default; anything else, every external kind included, needs a grant in the user's `imports.yaml` (see the README), since what an adapter calls a scope is its own to say. A reference whose scope no pattern gave, such as one an examination lists, is resolved with `revision` to learn its scope, and its content is read only if that scope is permitted; a refusal is remembered and not asked again until the policy changes. Sources a listing returns in scopes the corpus may not import are left out and reported, with their scopes.

The revision of a snapshot is a SHA-256 over each item's `id`, `author` and `text`, in the order of their IDs. Reactions, labels, URLs and the order items come in make no revision of their own, and an item edited back to an earlier text gives back the earlier revision. An item's ID must be unique within the source.

Snapshots are kept in the user's cache, `$CHRONICLR_CACHE_DIR` or `chroniclr/sources` under the user's cache directory, with the scope they were read in, and are shown to another corpus only if it may import that scope. `chroniclr examine` takes only a revision a read kept, so what is recorded as examined is what the agent read.
