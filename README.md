# Chroniclr

Decision continuity for coding agents.

Coding agents inherit code, but not the reasoning behind it. Every new session risks repeating an approach that was already rejected, undoing a deliberate design choice, or keeping a decision whose original assumptions no longer hold.

Chroniclr records software design decisions together with the questions, options, criteria, assumptions and evidence that shaped them, and hands that context to the agent when it reads or edits code the decision covers. It is meant as a successor to Architecture Decision Records for a time when many decisions are made, and read, by agents.

The goal is not to make agents obey past decisions. It is to let them understand a decision, then keep it, work around it, or revise it for a stated reason.

Chroniclr is local-first and Git-native. Decisions are YAML files in your repository, reviewed in the same pull requests as the code. The engine is deterministic and calls no LLM; interpreting decisions is left to the agent that is already working on your code.

## How it works

A decision is recorded with the question it answers, the options that were considered, the criteria they were judged on, the arguments for and against each option, and the claims those arguments rest on. Each claim says whether it is a fact, an assumption, a requirement, a preference or an earlier decision, whether it has been verified, who asserted it, who wrote it down, and whether the text quotes, summarizes, infers from or observes its source. A decision also says what would justify revisiting it.

Each decision has a scope of file globs. With the Claude Code plugin installed:

- At session start the agent learns that the repository records decisions, and which required decisions cover the whole repository.
- When the agent reads a file, it gets a one-line notice for each decision covering that file, once per decision.
- When the agent edits a file covered by a `required` or `preferred` decision it has not read in its current context, the edit is refused with the decision IDs. The agent runs `chroniclr explain <ID>` and retries. What is enforced is knowing the decision, not obeying it. At most eight decisions must be read for one edit; further ones covering the file are named with the edit without stopping it.
- Files changed in other ways, by a shell command, a script or a code generator, are found from the Git working tree after each shell command, including one that failed, when a subagent stops and when a turn ends. When a file observed to change falls under a decision the agent has not read, it is told so with the command's output, and asked to read the decisions that bear on the change or that it cannot rule out; one it leaves unread stays unread, and comes up again when a file it covers changes again. A Bash command that names a file gets the same notice as reading it.
- Subagents are checked the same way, each in a context of its own.
- When a turn that changed code ends, the agent is asked once whether it settled a question, replaced a decision, learned something about one, built on one so that undoing it now costs more, which an annotation records by raising its force, rejected an option or relied on an unverified assumption, and to record it if so. Files observed to change under decisions that nobody working on them has read are named first. Changes the end of a turn could not check to the end, changes made after the question, and changes a background subagent makes after the turn ended are checked at the end of the next turn.

`chroniclr challenge <ID>` lists what a decision rests on that could be questioned: unverified or inferred claims and what depends on them, broader questions found later, the options that were turned down, the criteria and their weight at the time, and the decisions it is based on.

Records are never rewritten. Replacing a decision, withdrawing it, recording that a claim turned out to be false, or noting that a question was really part of a broader one each adds a new file. What applies now is derived from those files, and the reasoning a decision had when it was made stays separate from what was learned later.

This holds for records on the repository's default branch, which are published. A record added on a feature branch is a draft until it is merged; if the record itself was written wrong, and the corrected record records the same decision, it is removed and recorded again with the CLI. A decision that changes is superseded or withdrawn, merged or not. To keep published records unchanged, run [`scripts/check-published-records.sh`](scripts/check-published-records.sh) in CI with the default branch as it was before the change, and the states before and after the change; it fails when a published record file is modified, renamed or deleted, and when it cannot read a state it compares. Run `chroniclr validate` in CI as well, and make both checks required on the default branch. The `records` job in [`.github/workflows/ci.yml`](.github/workflows/ci.yml) shows how.

## Install

```sh
go install github.com/kawasima/chroniclr/cmd/chroniclr@latest
```

The hooks call `chroniclr` from `PATH`, and it runs Git 2.34 or later, the oldest version CI tests it with. Then, in Claude Code:

```
/plugin marketplace add kawasima/chroniclr
/plugin install chroniclr@chroniclr
```

The command and the plugin are one release: the plugin's skill and hook settings describe the command the hooks run. Update them together, the command first, with `go install` as above, then the plugin with `claude plugin marketplace update chroniclr` followed by `claude plugin update chroniclr@chroniclr`, and start a new session. Claude Code replaces an installed plugin only when its version changes, so the version, written once in `plugin/.claude-plugin/plugin.json` and built into the command, rises with every change to what is released. What is released is what the scope of the repository's release decision covers: every file except tests, CI, scripts and prose. [`scripts/release`](scripts/release/main.go) checks that, and that the version is `MAJOR.MINOR.PATCH` and never goes down, for each pull request; the default branch requires the check on a branch up to date with it, so two pull requests cannot merge the same version. At every session start and prompt, the command tells the agent and you if the plugin is another release. A command older than 0.2.0 cannot tell, so when you update to 0.2.0, update the command before the plugin. A record that uses a field added in a later release cannot be read by an earlier command, and while a record cannot be read nothing is recorded, so everyone working on a repository updates when one of them does: 0.3.0 added `consequences.reversal`.

In the repository you want to record decisions for:

```sh
chroniclr init
```

This creates `.chroniclr/`. Commit it. `.chroniclr/.local/` holds the write lock and is ignored by Git. Hook state is kept per session in the user cache directory, or in `$CHRONICLR_STATE_DIR` if set, which must be an absolute path. The hooks keep the records they found valid in a cache per repository, in the user cache directory or in `$CHRONICLR_RECORD_CACHE_DIR` if set, which must be an absolute path; it can be removed at any time.

## Example

Record the question, then the decision. IDs, timestamps and who recorded what are filled in by Chroniclr from the environment, never taken from the input.

```sh
chroniclr question record <<'JSON'
{"text": "How should syntax tree nodes represent whether their references are resolved?"}
JSON
# Recorded Q-2H8M1C0Q4V7A (...)

chroniclr record <<'JSON'
{
  "question": "Q-2H8M1C0Q4V7A",
  "statement": "Keep separate types for pre-analysis and post-analysis nodes.",
  "rationale": "Post-analysis code must never see an unresolved reference, and two types let the compiler enforce that.",
  "force": "preferred",
  "scope": {"include": ["src/ast/**"]},
  "criteria": [{"id": "K1", "text": "Invalid states must be unrepresentable", "priority": "must"}],
  "options": [
    {"id": "O1", "text": "Two record types", "chosen": true},
    {"id": "O2", "text": "One type with an analyzed flag", "chosen": false,
     "rejectedBecause": "It was implemented and let analyzed nodes keep unresolved references."}
  ],
  "arguments": [{"option": "O2", "criterion": "K1", "stance": "con", "text": "The flag and the references can disagree.", "claims": ["C1"]}],
  "claims": [{"id": "C1", "text": "The single-type version produced analyzed nodes with unresolved references.",
              "kind": "fact", "status": "confirmed",
              "provenance": {"source": "git:4f2a91c", "assertedBy": "human:maintainer", "extraction": "summary"}}],
  "reconsiderWhen": [{"text": "A single type can statically guarantee both phases' invariants."}]
}
JSON
```

See [`spec/examples/`](spec/examples/) for complete records, including an annotation and a reframing. This repository records its own design decisions in [`.chroniclr/`](.chroniclr/).

## Commands

| Command | What it does |
| --- | --- |
| `init` | Create `.chroniclr/` |
| `question record` | Record a question (JSON on stdin) |
| `record` | Record a decision (JSON on stdin) |
| `supersede <ID>...` | Record a decision that replaces the given ones; several IDs merge a fork. Without `force` or `question` in the input, it keeps the strongest force of those it replaces and the question they share |
| `withdraw <ID> --reason ...` | Take a decision out of effect without replacing it |
| `annotate` | Add later-found context, or confirm or refute a claim (JSON on stdin) |
| `reframe` | Relate two questions, for example a broader question found later (JSON on stdin) |
| `sources pending [--offline] [--json]` | Bring the catalogs of outside sources up to date and list those that need examining: pending, deferred, unknown, unresolved or not authorized. It says when its answer is incomplete; `--offline` runs no adapter |
| `sources read <source or locator> [--page N]` | Read a source whole, with its heads, the records earlier examinations named, its references and what changed since it was last examined |
| `examine` | Record that a source was examined at a revision read here (JSON on stdin); `previous` must name the source's current heads |
| `resolve --path <file>` | List the decisions in effect for a file, and say if some records could not be read |
| `explain <ID> [--section S [--of H] [--page N]]` | Show a summary of a decision; `--section` prints one part in full, as the summary names them, and `--of`, given in the summary's command for the sections, refuses a section of something other than what the summary showed |
| `challenge <ID>` | Show what a decision rests on that could be questioned |
| `validate [--page N]` | Check every record and the links between them, and report conflicts, forks and cycles |
| `render [--out dir]` | Write decisions as Markdown for people |
| `hook` | Handle a Claude Code hook event (used by the plugin) |
| `version` | Print the release the command was built from |

Decision IDs can be abbreviated to any unique prefix. Most commands accept `--json`, and long output is paged with `--page`; each page names the command for the next one, which fails if records changed in between. `--root <repository>` before the command works on that repository's corpus instead of the one above the working directory; paths given to it are still relative to the working directory.

A decision needs `statement`, `rationale`, `scope` and `reconsiderWhen`, and a `required` or `preferred` decision also needs a `question`. Commands that write records hold a lock on the corpus and refuse a record that would add a problem, such as a second current answer to a question.

## Outside sources

Decisions also live in GitHub issues, pull requests and discussions, and in other places people keep deciding. Chroniclr finds the ones the corpus has not yet examined, and the agent reads them and records what came of each as an examination (`X-` records): the questions, decisions or annotations it drew, or why there was nothing to draw. People do not have to label, close or hand over a thread for it to be found.

Name the kinds of source a corpus uses in `.chroniclr/config.yaml`:

```yaml
schemaVersion: 1
sources:
  github:
    settleAfter: 7d   # a thread is examined once it has been quiet this long
    maxDeferral: 30d  # however active, it waits at most this long
```

The `github` kind runs [`gh`](https://cli.github.com/) with its login, on the host of the repository's `origin` remote, and lists the issues, pull requests and discussions of that repository. It observes only on that host, as `<host>/<login>`: a reference to another host's issue is reported as names nothing the adapter can see, and a grant of a repository on another host lets nothing of it be imported. Another kind `<kind>` runs `chroniclr-source-<kind>` on `PATH`; [`spec/source-protocol.md`](spec/source-protocol.md) defines what it answers. Hooks never run an adapter: `chroniclr sources pending` lists and reads, and the hooks tell from what it kept, with the account each kind was observed as, at the start of a session and at the end of a turn whose work refers to a source that needs examining or that the corpus may not import.

A corpus may import the GitHub issues, pull requests and discussions of its own origin repository without asking. The origin is the URL the repository's own configuration gives its `origin` remote; a URL your own Git settings give it, or rewrite it to with `insteadOf`, does not change it. Anything else, another repository, another host or another kind of source, needs a grant in your own `imports.yaml`, under `$CHRONICLR_CONFIG_DIR` or `chroniclr/` in your configuration directory; nothing in a repository can grant it:

```yaml
imports:
  - into: github.com/acme/app
    from: [github:github.com/acme/*, notion:workspace/engineering]
```

`from` holds scopes, each starting with its kind and a colon, where `*` matches within one path segment. A kind that no grant names, `github` apart, is never run for the corpus, and `sources pending` says so. A reference to a source the corpus may not import is reported as not authorized and never read. When a reference does not show its scope, as those an examination lists, Chroniclr asks the adapter where it is, without reading it; a source refused is not asked about again until `imports.yaml` permits its scope.

In the files of the working tree, only references written whole count, such as `owner/repo#12` or a URL: in code, `#12` is as often a colour or an anchor. Commit messages count in full. A reference in the files counts when the repository holds it in more files than it did where the branch left the canonical one, whether or not the files were added to Git, so moving or rewording a line that holds one adds nothing. The files are read as Git would store them now, with no textconv; a file larger than 1 MiB, or holding a NUL byte, is not searched, on the side where it is so.

Migrating ADR files is a one-time job and needs none of this: have the agent record each ADR as a question and a decision, then delete the files.

## Limits

- Only the edit tools are refused before a change. A shell command's changes are found after it runs, and the end of a turn asks once; an agent that goes on without reading is not stopped again.
- Changes outside the edit tools are found only in a Git working tree, nested repositories and submodules included, and only in repositories the session met: the working directory's, and those of files it read, edited or named in a command. Working trees are compared between commands, so a file changed and restored within one command is not seen. A change made by someone else during the turn is counted as the turn's, and an agent is told of changes it may not have made. Files listed in `.gitignore` are not seen. A background shell command that is still running when the turn ends is observed only by the next hook that compares, and a change it makes between turns with no hook in between is taken for the user's.
- At the end of a turn, a decision read by any agent working in it counts as read, since a shell command's change cannot be traced to the agent that made it.
- The hooks guide an agent working in good faith. They are not a security boundary: an agent that can write any file in the repository can also edit `.chroniclr/`. Use review, protected branches and CI for enforcement.
- Scopes are file globs. Symbols, endpoints and database objects cannot be targeted yet.
- An adapter shows what a service shows now. A comment added and deleted between two observations is not seen, and what can be observed depends on the service's API and the account's access. What is guaranteed is that a source observed correctly is never treated as examined without an examination, and that a source that could not be observed is never treated as up to date.
- A deleted comment does not change when a source was last updated, so it is found only when the source is read again: a source is read again once its last read is a week old, at most 20 at each `sources pending`, and the time the change was found stands for when it was made. A source no listing returns any more is found missing within a week, by the full listing made at least once a week.
- What was observed is a cache on your machine, kept apart by account. Losing it costs calls to the services, not knowledge: the examinations in the corpus say which sources to observe again, but `maxDeferral` counts from when a survey first found a source needing examination, which the cache alone keeps, so losing it starts that count again.
- GitHub does not count a new reply as a change of its discussion, so `sources pending` lists every discussion each time, and dates it from its last 50 comments and their last 20 replies; a reply further back is seen only when the discussion is read again. An edit to an older comment made and undone while a source is being read is not seen.
- The permission to import keeps Chroniclr from carrying content across sources you did not approve. It does not control where a corpus is pushed or copied afterwards, and it is no boundary against an agent with its own access to the services.

## Specification

The record formats are defined by JSON Schemas in [`spec/`](spec/), and their meaning in [`spec/semantics.md`](spec/semantics.md). Chroniclr validates every record against these schemas when it loads or writes it, and a test checks that the Go types hold every field the schemas allow. It checks the JSON Schema keywords these schemas use with code of its own and refuses a schema that uses any other; a test compares its findings with a complete JSON Schema implementation.

## License

Apache License 2.0. See [LICENSE](LICENSE).
