# Chroniclr semantics

This document defines what Chroniclr records mean and how the current state is derived from them. The JSON Schemas in this directory define the shape of each record; this document defines everything a schema cannot.

## Records

The corpus is the `.chroniclr/` directory at the repository root. It holds five kinds of record, one YAML file each:

| Kind | Directory | ID prefix | Meaning |
| --- | --- | --- | --- |
| Question | `questions/` | `Q-` | A problem that is decided, possibly more than once over time |
| Decision | `decisions/` | `D-` | A snapshot of one answer to a question and of the deliberation behind it |
| Withdrawal | `withdrawals/` | `W-` | Takes a decision out of effect without replacing it |
| Annotation | `annotations/` | `A-` | Knowledge found after a decision: later context, or a verdict on one of its claims |
| Reframing | `reframings/` | `R-` | A relation between two questions, typically that one is broader than the other |

A file is named after the ID of the record it holds (`D-7K3F9Q2M8X4C.yaml`). An ID is its kind letter, a hyphen and 12 characters of Crockford Base32 (60 random bits). IDs carry no order and no meaning. Tools may accept any unique prefix of an ID that has at least two characters after the hyphen as input, but records always store full IDs.

Criteria (`K1`), options (`O1`) and claims (`C1`) inside a decision have IDs that are unique within that decision. From outside, a claim is addressed as the pair of decision ID and claim ID. Because decisions never change, the pair is stable.

## File format

Records are YAML restricted to the JSON data model. The same rules apply to JSON given to the CLI as input:

- one document per file
- mapping keys are strings, and a key appears once per mapping
- no anchors, aliases, merge keys or explicit tags
- no fields other than those the schema defines

Comments are allowed and carry no meaning. Values are interpreted by YAML 1.2 core rules; quote strings that would otherwise read as numbers or booleans. Keys match field names exactly, including case, and `null` is not a value: leave the field out instead.

Writers produce the same bytes for the same record: fields in schema order, two-space indentation, no line folding, block scalars for text with line breaks.

## Invariants

Immutability. A tool never changes or deletes an existing record file. Every operation creates exactly one new file.

Published records are immutable. The canonical branch is the repository's default branch, the one its remote names as `HEAD` (for Chroniclr itself, `develop`); it is not configured anywhere else, so every check and every agent finds the same branch. A record is published once it is on the canonical branch. From then on it is never changed, renamed or removed, on that branch or on any branch that contains it, and a change to the decision is a new record: a supersession, a withdrawal, an annotation or a reframing. A record that a branch added and that is not on the canonical branch is a draft. A record that is wrong, such as one with a wrong source, a misattributed claim or a criterion written down incorrectly, is not a decision that changed. Until it is merged, a draft that is wrong in this way is removed, and the corrected record is written again with the CLI, because the correction is part of writing the record, not a change to the decision it records. A decision that changes is recorded as a change, published or not: a design adopted and then abandoned on the same branch is superseded, so the reasons it failed stay in the corpus. A draft's content is never edited by hand: the CLI is the only writer of a record's content, so the checks made when a record is written, the fields it fills in and the bytes it writes hold for drafts too. Records that refer to a removed draft are drafts as well (a published record cannot refer to a record that was not on the canonical branch when it was merged), and they are removed and written again in the same way. Git keeps the history of writing records; the corpus keeps the history of the decisions. Whether a record is published is not a field of the record and plays no part in the derived state.

Publication plays no part in a record's lifecycle or force: a draft decision is current, superseded or withdrawn by the same rules as any other, and binds work on the branch that has it and on branches built on that branch. Publication decides only whether a wrong record may be corrected by writing it again, and only a record whose corrected form records the same decision, with the same chosen option and a statement that says the same thing, is wrong in this sense; that a record is a draft never makes a change to its decision a correction. What is not guaranteed for a draft is a stable ID: until it is published, a correction may remove it and write it again under a new ID, which records on a branch built on it must follow.

Whether a record is published can be established only from the canonical branch as the remote has it now: a local copy of it may be stale, since what a fetch updates depends on local configuration. A branch that cannot be fetched, resolved or read settles nothing, and a record whose status cannot be established is treated as published. The same holds for the check in CI, which fails rather than passes when it cannot read a state it compares.

Atomic creation. A record becomes visible under its final name only when it is complete, and creating a record whose file already exists fails without touching that file.

Referential integrity. Every ID a record refers to names an existing record of the expected kind, and every claim, option and criterion an annotation or argument refers to exists in its decision.

Deterministic projection. The derived state depends only on the contents of the records, never on file system order, file times or the time of evaluation.

Explicit conflict. Contradictions are reported, never resolved implicitly. In particular, no rule prefers a record because it is newer.

Writes are serialized. A tool that creates a record holds an exclusive lock on `.chroniclr/.local/write.lock` while it loads the corpus, checks the new record against it and creates the file, so two writers cannot both pass a check that only one of them could pass. A record is refused if it makes an error appear or grow (see Validation). Errors that are already there do not block records that leave them as they are or make them smaller, so an inconsistency left by a merge can be repaired one record at a time. While any record file cannot be read, nothing is written: the unreadable file might hold the competing answer or the decision the new record refers to, so the check cannot be made.

The CLI upholds immutability and atomic creation, for drafts as for published records: it has no command that edits or deletes a record. Nothing stops a person or an agent from editing the files directly, so CI checks two things. Validity is a property of one state: the corpus after the change must pass `validate`. Immutability is a property of a change between two states: comparing the state before the change with the state after it, no record file that is published may be modified, renamed or deleted. Published means present on the canonical branch before the change, so for a push to the canonical branch it is the state before the push. The two states are compared directly, not from their merge base, so a rewritten history that drops a published record is caught as well. `scripts/check-published-records.sh` does this, and this repository's `.github/workflows/ci.yml` runs it. CI detects a violation; to keep one from being merged, make the check required on the canonical branch and refuse force pushes to it.

## Decisions

`statement` is what was chosen and `rationale` why, in a few sentences. Both are required, as are `scope` and `reconsiderWhen`. A `required` or `preferred` decision must name its `question`. `context` is a narrative of how the decision came about. The deliberation is recorded in structure:

- `criteria` are the axes the options were judged on, with the `priority` each had at the time. A change in priorities can change the right answer even when facts and options are unchanged, which is why the weights are part of the record.
- `options` are the answers considered. Every option states `chosen`, and exactly one is `true`. A rejected option may say why in `rejectedBecause`.
- `arguments` are reasons for (`pro`) or against (`con`) an option, optionally with respect to a criterion, resting on claims.
- `claims` are the statements the arguments rest on. See below.
- `consequences` are what the decision was expected to bring, including trade-offs that were accepted knowingly.
- `reconsiderWhen` states what would justify revisiting the decision, with at least one condition. It is what keeps a recorded decision revisable rather than fixed.
- `relations` link to other decisions: `based_on` (this decision takes the other as part of its grounds), `refines` (this decision makes the other more specific), `requires` (this decision only holds while the other is in effect) and `conflicts_with` (the two cannot both be in effect). `based_on` and `refines` together must not form a cycle. `requires` may be mutual.

A decision answers at most one question. A decision without a question is allowed; it answers a question that was never written down.

### Force

`force` says how a decision binds later work inside its `scope`:

| Force | Meaning | Hook behavior |
| --- | --- | --- |
| `required` | Must hold inside the scope. Departing from it means revisiting the decision itself, with the person you work for. | An edit in scope is refused until the agent has read the decision in its current context. |
| `preferred` | The default inside the scope. Departing from it needs a stated reason. | Same as `required`. |
| `precedent` | A past choice, recorded for reference. It binds nothing. | A notice only. |

`precedent` is the default for a new decision, so recording many small decisions does not constrain unrelated work. A decision that supersedes others defaults to the strongest force among them instead, because they already bound the scope: required, then preferred, then precedent. The default is resolved when the decision is written and stored in it, so a successor's force never depends on what happens to its predecessors later. Likewise a successor without a `question` answers the question its predecessors share. Either can be given explicitly; `supersede` then says what the successor gives up: the predecessors it is weaker than, and the questions they answered that it does not. What hooks enforce is reading a decision, never obeying it.

### Scope

`scope.include` and `scope.exclude` are glob patterns over repository-relative paths with `/` separators, in doublestar syntax (`**` matches any number of directories). A backslash only escapes a character of that syntax, so `app/\[id\]/page.tsx` names the file `app/[id]/page.tsx`; any other backslash, as in a path written with Windows separators, is refused. A path is in scope if it matches an include pattern and no exclude pattern. A file reached by several spellings, through a symbolic link or in another case on a case-insensitive file system, is one file: an exclude pattern that matches any of them leaves it out. Files under `.chroniclr/` are never in scope.

Paths are matched in their clean form, such as `src/ast/Node.java`, so a pattern with an empty, `.` or `..` segment could never match and is refused: write `src/**`, not `./src/**`, `/src/**` or `src/`. A file is matched under every name it is reached by: the path as written, the path with symbolic links resolved, and both with each name below the repository root as its directory stores it, which differs from the name written on a file system that ignores case or Unicode normalization. Stored names are read from the directories, not inferred from the platform or by folding case, and a file not yet created keeps, below the last directory that exists, the names written. So on such a file system `SRC/Ast/Node.java` is in every scope that holds `src/ast/Node.java`, while a pattern that names only `SRC/Ast` matches only when the file is reached by that spelling. A symbolic link whose target is not there yet is followed to that target, where writing through it creates the file. When a stored name cannot be found, as in a directory that can be searched but not listed, or among hard links reached by another spelling, the file is checked under the names that were found and the check is reported as incomplete, by the hook as a check it could not finish and by `resolve` as an incomplete result; what does not depend on the names, such as a context reset, the working tree being watched or an edit being counted as one, holds all the same. Patterns and paths are compared in Unicode NFC, so `café/**` holds a file whose name is stored decomposed, whichever form either is written in, and a glob is read after both are normalized; case and compatibility forms, such as a fullwidth letter, are not folded. Normalization is only how names are compared: files are opened and repositories identified by their names as they are.

## Claims

A claim is one statement that can be checked, confirmed or refuted on its own. A sentence that mixes an observation with a norm ("pre-analysis data may hold unresolved references; post-analysis data must not") is two claims.

- `kind`: `fact`, `assumption`, `requirement`, `preference` or `decision`. Who said something and whether it is true are separate questions: a maintainer's statement of fact is a `fact` that may still be wrong, while a maintainer's ruling is a `requirement` or `decision` whose force does not depend on being true.
- `status`: `unverified`, `confirmed` or `refuted`, as known when the decision was recorded.
- `assumed`: the decision went ahead treating the claim as true without having verified it. Not knowing (status `unverified`) and choosing to proceed anyway (`assumed: true`) are recorded separately. An assumed claim has status `unverified` and a `verifyBy`.
- `verifyBy`: what would settle the claim.
- `provenance.source`: where the claim comes from, such as `code:path`, `git:<commit>`, `github:issue:123#comment-456` or a URL. It is required unless `extraction` is `inference`: a quote, a summary and an observation are of something, and the record says of what.
- `provenance.revision`: the version of the source that was read, such as `git:<commit>`. Code, configuration and documents change, so a claim about them without a revision cannot be checked later against what the recorder saw.
- `provenance.excerpt`: the words of the source that the claim rests on.
- `provenance.assertedBy`: who made the claim. It is established by the source, not by who posted or supplied the source: when the source does not show who made a claim, the recorder records that the source says it, as its own observation. `provenance.recordedBy`: who wrote it into the corpus. The recorder is filled in by the tool from the environment and cannot be supplied as input.
- `provenance.extraction`: `quote` (verbatim), `summary` (the recorder's paraphrase), `inference` (the recorder's conclusion, not stated by the source) or `observation` (read directly from code, configuration or measurement). An observation and an interpretation of it are separate claims: that `pom.xml` sets release 8 is an observation; that Java 8 compatibility is required is an inference from it.

Actors are written `human`, `human:<name>`, `agent` or `agent:<name>`.

## Annotations

An annotation adds knowledge found after a decision was made, without changing the decision.

- With `target.claim` and `status`, it is a later verdict on that claim.
- Otherwise it is later-found context about the decision.

Reasons found later are not reasons the decision had. They are shown apart from the decision's own deliberation.

Verdicts are not merged and not ordered. A claim's status in the decision and every later verdict count equally: if any of them confirms the claim and any refutes it, all remain and the decision is reported as having conflicting verdicts. A claim recorded as refuted and later confirmed is such a conflict, not an update.

## Lifecycle

A decision's lifecycle is derived:

1. `withdrawn` if any withdrawal names it;
2. otherwise `superseded` if any decision lists it in `supersedes`;
3. otherwise `current`.

Only a supersession between decisions outside a common cycle counts. If decisions supersede each other in a cycle, none of them is superseded by another member of the cycle: they stay current and the cycle is reported as an error, so no decision disappears from what applies to the code because of it.

A superseded decision stays superseded when its successor is withdrawn. Returning to an earlier answer is a new decision that says so.

A decision may supersede several decisions. That is how a fork is merged: when parallel branches each supersede the same decision, the predecessor has two current successors (the current decisions reached by following supersession forward, past superseded and withdrawn ones), which `validate` reports until one decision supersedes both.

Only current decisions apply to code. Superseded and withdrawn decisions remain readable as history.

A refuted claim, or conflicting verdicts on a claim, produce a warning on the decision. They never change its lifecycle or its force: whether the decision still stands is for a person or an agent to judge, and to record.

## Questions and reframings

A question holds only the problem's identity and background. The options and criteria considered belong to each decision, because they can change between decisions on the same question, and changing a question must not change what an earlier decision meant.

A question with no current decision is an open question. That is a normal state, not an error.

A reframing relates `from` to `to` with `relation`: `broader` means `to` is broader than `from`, `narrower` the opposite, `related` neither. The `broader` and `narrower` reframings together form a hierarchy: the parent of a question is the broader one, whichever way the reframing was written. Ancestors and descendants follow the hierarchy transitively. `related` is never followed further: a question related to a related question is not related, and a question that is both related and an ancestor is listed as an ancestor. A cycle in the hierarchy is an error. Reframing adds structure; it changes no question and no decision, and it does not withdraw decisions on the narrower question. Recording when and why a problem was seen differently is part of the context later readers need.

## Validation

Loading a corpus computes the lifecycle of every decision together with a list of diagnostics. Each diagnostic has a severity, a code, the records it concerns and a message. `validate` prints them all, or one page of them with `--page`, and fails if any is an error; `resolve`, `explain`, `challenge` and the hooks show the ones that concern the decisions they show.

Long output of `validate`, `resolve`, `explain --section` and `challenge` is paged. It is rebuilt from the corpus for each page, and a record added in between moves the page boundaries, so a page that is not the last names the next with `--of <digest>`, the digest of the output it was cut from; when the output no longer has that digest the command fails and says to start again from page 1, instead of skipping or repeating records. The summary and the sections of `explain` are cut from the same blocks, so they share one digest, of every block in full as rendered: the section's heading names it, the summary gives the command for the sections with `--of <digest>`, and a section or page asked for with a digest that no longer holds fails and says to read the summary again. It changes with anything explain shows: a record about the decision, a record file that became readable or unreadable, or the directory it is asked from. It is not the receipt's content hash, which covers only what was recorded about the decision and decides what must be read again before an edit.

| Code | Severity | Meaning |
| --- | --- | --- |
| `unreadable` | error | The file is outside the YAML subset, fails the schema, or breaks a rule within the record, such as exactly one chosen option or an argument naming a claim the decision does not have; or the directory of a kind of record cannot be listed, so none of its records are known. |
| `missing-reference` | error | A record names a question, decision or claim that does not exist. |
| `supersedes-cycle` | error | Decisions supersede each other in a cycle. |
| `derivation-cycle` | error | `based_on` and `refines` form a cycle. |
| `question-cycle` | error | The question hierarchy has a cycle. |
| `scope-in-corpus` | error | A current decision's scope includes a pattern under `.chroniclr/`, where no scope applies. |
| `statement-too-long` | error | A current decision's statement takes more than 2048 bytes as shown, more than every summary can show whole with the rest of what an edit requires. |
| `fork` | error | A decision has more than one current successor. |
| `competing-answers` | error | More than one current decision answers the same question. |
| `conflict` | error | Two current decisions `conflicts_with` each other. |
| `requirement-lapsed` | warning | A current decision `requires` one that is no longer current. |
| `foundation-changed` | warning | A current decision is `based_on` or `refines` one that is no longer current. |
| `claim-refuted` | warning | A claim has been refuted. |
| `claim-conflict` | warning | A claim has both confirming and refuting verdicts. |

Each diagnostic also names the violations it consists of: the rule and the records it binds, such as competing answers to one question, a fork below one replaced decision, or one unreadable file with its content. A violation's size is the number of records the diagnostic names. Violations, not messages, decide whether a new record adds a problem, and whether an agent has already been told about one: a violation is new if it was not there before, and it grows if it names more records than before.

A file that cannot be read is left out, and everything else is still loaded. A directory of records that cannot be listed, such as a file standing where it belongs, is the same problem for every record of its kind, not a failure to load the corpus. A query that could depend on it says that its answer may be incomplete: `resolve` when a decision or withdrawal file cannot be read, `explain` and `challenge` when any record file cannot. A decision ID prefix is unique only if no unreadable decision file also starts with it, and never while the directory of decisions cannot be listed. "No decision covers this file" is only said when every decision and withdrawal could be read.

A query shows the diagnostics of every record it was built from, not only of the decision asked about: `explain` and `challenge` show a cycle among the questions around the decision's question, or a problem of a related decision.

## Delivery to agents

`explain` prints a summary of a decision and of everything shown with it, and `explain --section <name>` prints one section of it in full, in pages of at most 16 KiB. The sections divide everything an explanation holds:

| Section | Holds |
| --- | --- |
| `context` | the question with its background, the statement, the rationale and the context |
| `reconsider` | the conditions for reconsidering |
| `arguments` | the criteria, the options and the arguments for and against them |
| `claims` | the claims with their provenance and later verdicts |
| `consequences` | the expected consequences and accepted trade-offs |
| `annotations` | what was added after the decision, with provenance |
| `related` | force, scope, lifecycle, successors, withdrawals, every diagnostic, reframings of the question and related decisions |

An explanation is one list of blocks: how the decision stands, its question, statement, rationale, conditions for reconsidering, criteria, options, claims, consequences, annotations (newest first), reframed questions, related decisions and context. The summary, the sections and the documents `render` writes are all made from that list. Each block belongs to one section, which prints it in full. Each entry of a block has a head, which the summary shows, and may have detail, such as provenance or arguments, which only the full form has. What an edit requires knowing of the decision is in every summary whole, whatever else is long: the statement, the force with what it asks, and the lifecycle. The receipt certifies that the summary arrived as printed; these entries make what arrived enough to edit by. A current statement takes at most 2048 bytes as shown, escapes included, since that is what has to fit, so they fit with room for the rest; a longer one is a problem of the corpus (`statement-too-long`) and is still shown whole, beyond the budget. Of the rest, the summary shows a block whole when it fits. Otherwise it shows the heads of the block's entries that fit whole, in order, and names the block's section, which has all of it; a block that cannot show one entry is reduced to a line naming it and its section. Text is never cut: the end of a sentence often holds its conditions, so what does not fit is left out and named instead. Every block is sure of the room for its required entries, or for that line. The rest of the 8 KiB is shared among the blocks by what each lacks to be whole, with max-min fairness: a block that needs little gets all it needs, and no block gets more than another that is still shown in part. What a block shown in part leaves unused is shared again in the same way. The summary's heading names the decision by its ID; the statement is the Decision block. Every list that labels a decision with its statement shows the statement whole, and a list that runs out of room leaves out items, never words. The summary ends with the receipt. `challenge` and `resolve` are paged like sections. A page that is not the last one says how to get the next.

The summary ends with a receipt line:

```
Chroniclr-Explain-Receipt: D-7K3F9Q2M8X4C sha256:<content> payload=sha256:<text>
```

`sha256:<content>` is the content hash: it covers the canonical JSON of what was recorded about the decision and shown with it, so a new annotation, reframing, withdrawal or successor changes it, and it decides what must be read again before an edit. It leaves out the record files that could not be read, which the hooks tell about separately, and how the explanation is rendered. `payload` covers the text above the receipt line, with trailing whitespace removed, and shows that the summary arrived as printed. Neither is the digest that `--of` passes (see paging above), which names the rendered explanation the summary and its sections are cut from: three identities, of what was recorded, of what was shown and of what arrived. The summary counts as received only if the receipt is the last line of the output and the payload hash matches the text before it, so output that was cut short, filtered, combined with other output or redirected carries no receipt. A receipt line inside a record's text is not the last line.

The reading an edit requires is bounded. An edit requires the summaries of at most eight binding decisions, required ones first and then by ID, so at most 64 KiB however large the corpus or the decisions are, and an agent whose context is reset half-way can read it again and go on. Whether that fits depends on the agent and on how much of its context is already used; the bound makes it possible, not certain. Limiting what must be read does not hide what exists: further binding decisions covering the file that the agent has not been told about are named with the edit, as context that does not stop it. Refusing an edit is how the hook stops one, not how it tells things, so only two things refuse: a required summary that has not been read, and a corpus that has just become incomplete as far as the agent knows (described below). However many further decisions or unreadable files there are, they add no refusal.

Every command Chroniclr tells an agent to run works as printed from the agent's working directory. The hooks find the corpus from the path of the file being read or edited, not from the working directory; when the working directory is outside that repository, the commands they suggest carry `--root <repository>`, a global option every command accepts. Paths in a suggested command are written as the command will read them, relative to the working directory (or absolute when the file is not below it), written with forward slashes on every platform, and arguments are quoted for a POSIX shell, which is what Claude Code runs commands in (Git Bash on Windows). A value the agent fills in, such as `<ID>`, comes after the command's arguments. Every file or directory name shown to an agent, in a command or in a notice, is written as one shell word, in ANSI-C quotes (`$'...'`) with the characters escaped when it holds a line break, another unprintable character or a backtick, so a name cannot start a line of a notice or end a code span. What a record holds is shown the same way, as text that cannot add to the shape of the output: a field the schema lets hold any text is shown as lines, indented under the line it starts on, with control characters other than tab escaped as Go escapes them and a backslash before what would let a line open a block of CommonMark (an ASCII punctuation character after the line's leading spaces and tabs, or the `.` or `)` after up to nine digits there), so that any block the text is shown in ends where Chroniclr ends it and Markdown in a record is shown as plain text, and a line split across pages goes on at the start of the next page after `…`, which opens nothing whatever follows it; any other field, such as an ID, an actor or a scope pattern, is shown on one line, with its line breaks and control characters escaped. A diagnostic message names at most ten records; the diagnostic itself keeps them all.

A hook never stops the agent's work, but it does not let the work go on as if it had been checked either: when it cannot finish, it tells the agent and the person what it could not do, and what it decided before failing still goes out as a notice. It does not refuse an edit or keep a turn from ending then: what lifts a refusal, and what keeps the question at the end of a turn from being asked twice, is recorded in the session's state, which a failed hook may not have saved, so a refusal might never be lifted and a turn might never end. It says instead what it would have asked. A decision that is told again because its telling could not be recorded is safer than one never told. A session's state that cannot be read, as after a crash while it was written, is started over and saved, and the hook that finds it says that what the session had observed is no longer known; it still refuses and asks as usual, since the new state can record what lifts them.

The Claude Code hooks keep state per session, in `$CHRONICLR_STATE_DIR`, which must be an absolute path, or the user cache directory (`chroniclr/sessions/<session>.json`), not in the repository, so a session that works in several repositories has one state. A decision counts as read once its current summary has been received; when its content changed since, the refusal says so, even if a newer one-line summary was shown in between, and the summary shows the newest annotations first. Hooks record only what their output actually contained, and keep apart what it contained in different ways: a decision or problem whose line was shown, and one that was only counted in the "and N more" of a list cut short, with the command that lists them. A counted item is known to exist, so it is not announced again before an edit, but it was not shown, so a notice that lists items, such as the one after reading a file, still lists it. Each hook's output is at most 8 KiB: notices take items in order of importance while they fit. A problem is told once per context for as long as it stands, identified by its content and its corpus: a conflict among other decisions is told even if it is no larger, the same problem in another checkout is told, and a problem that was fixed and comes back is told again: whenever a hook reads the records, every context forgets the problems they no longer have. (Whether a record is accepted compares violations by size instead; see Validation.) When decision or withdrawal files cannot be read and the agent has been told of none of them, the first edit that could be affected is refused once with that news, and the next attempt goes ahead; a file that breaks while the agent already knows of others is told with the edit. A decision can hold different content in two working trees of one repository; reading one version does not make the agent forget another. Each context keeps the last 8 versions it received of a decision, so an older one may be told again. A context reset (`SessionStart` with source `compact` or `clear`) forgets everything the agent whose context it was was told.

What an agent received belongs to its context: the main agent and each subagent have their own, and a subagent's is forgotten when it stops. A turn runs from a prompt to the end of the response, and what its subagents do happens within it. Claude Code also submits a prompt when a background subagent reports back, so work can go on after a turn ended (see below).

What changed in a working tree belongs to the work, not to an agent or a turn. The first time the session meets a repository (at the prompt, for the working directory; before a Bash command, for the working directory and the repositories of files the command names; or when a file there is read or edited) the hooks record its Git working tree: HEAD, and what identifies the content of each modified, deleted or untracked file. The working tree is the nearest directory above the corpus that holds `.git`, found on the file system: a directory with none is outside Git, and Git failing in one that has it, because it is not installed, does not trust the repository or cannot read part of it, is a comparison that failed. Every repository nested in the tree, a submodule checked out or a repository Git does not track, is recorded and compared the same way whether or not Git shows it as changed, and its files count as files of the tree: a submodule's entry in a commit holds a commit of the other repository, not its files. What a path holds, a file, a directory, a repository or nothing, is decided from the file system alone, whatever Git records there; nothing is there, too, under a path that is not a directory, a symbolic link to one included, since Git follows no link inside the tree. Which files are files of the tree is Git's to say, by its index and what it ignores, except in a submodule's directory, where Git names nothing and every file counts; a file that leaves the tree, as when Git comes to ignore it, is gone. Git's status settles only the files Git looks at: a file the index marks as assumed unchanged or to be skipped, which Git takes to hold what the index does, and every file in a submodule's directory that is not a repository, which Git does not look into, are examined by the hooks themselves in place of what the status says of them, and a marked file that is not there is recorded as absent: its going and its coming back, a sparse checkout's included, are changes. A nested repository that appears changed every file it holds; one that is gone changed every file under its directory, which can no longer be listed, so the directory itself is kept as changed, written with a trailing slash, and a decision is concerned when its scope could hold a file under it. A tree whose commit at the earlier observation is no longer in its repository, as after a garbage collection or with another repository in its place, is not compared with an empty one: what its files held is not known, so its directory is kept as changed the same way, `./` for the outer tree, which concerns every decision with a scope. Where the file system keeps a change time, that is the file's metadata with it, and no file is read: a file rewritten with the same bytes, or whose mode changed, counts as changed. This is a cheap, best-effort check after the stat data Git uses as a cue, not a check as strong as Git's, which also reads a file when its stat data cannot be trusted: a change that leaves size, times and mode as they were is missed, and that takes a program setting the times back, as NTFS allows for its change time. Where there is no change time, it is a hash of the content. A repository reached by two paths, such as through a symbolic link, is one repository. After each shell command (Bash, or PowerShell on Windows), whether it succeeded or failed, when a subagent stops and at every `Stop`, they compare every tree the session has met with its last record and keep the files that changed until they are settled (below); a comparison that fails, including one where a file could not be examined, leaves the last record as it was, and a tree that could not be recorded is recorded at the next comparison that can, and compared from then on. A record taken after an attempt failed, at that comparison or at a prompt, leaves the work before it unobserved. Every hook that compares trees (after a shell command, when a subagent stops, at a prompt and at every `Stop`) tells the agent, first in what it adds and within its budget, which trees it cannot observe now and which went unobserved, and why, and asks it to tell the person; a hook that only records a tree, before a shell command or when a file is read or edited, leaves that to the next hook that compares, which always comes after it, so that a failure is told once the work it concerns is done rather than before a command it cannot stop; a tree's work that went unobserved is told until an end of a turn that told it settles the tree. Two records show the difference between two moments, so a file changed and restored within one command is not seen, but one changed by one command and restored by another is. Changes are found from the tree, not from commands, so a script that chooses its files when it runs is found too, and so is a change made by someone else during the turn. A repository stays watched for the rest of the session, since work there may go on into later turns. What changed between turns without being observed, such as the user's own edits, is not kept: each turn records every tree again at its prompt.

Checking those changes against what an agent knows keeps no progress of its own: every check looks at all the changes not settled and tells what has not reached the agent it tells. A shell command and the end of a turn check the same way and differ only in whom they tell and whose reading counts. After a shell command the agent that ran it is told the required reading (the decisions an edit with the edit tools would require) of those changes that its context has not read and that it was not told of, and, as with an edit, binding decisions beyond the required ones it did not know of and record files it was not shown that could not be read. The notice says the files were observed to change, not that the command changed them, since the hooks cannot tell who did. Its decisions cover different files, so no one command lists those it does not show: they are named by ID, as many as fit. What a check could not find, because a file could not be examined or a record could not be read, and what did not fit in the notice, has not reached the agent, so a later check tells it. At the end of a turn the main agent is told, in the end-of-turn question, the same for the required reading that no agent working on the changes has read: a context that still holds it, or an agent that held it when it ended, since the changes were last settled. What the end of a turn told is kept apart from what the main agent was told after its commands, so it names what nobody read even if the agent was told before, and it does not name it again at the end of a later turn; what did not fit is named then. Code counts as edited when changes to files outside `.chroniclr/` are kept, whether or not the records can be read. The question is asked once a turn, but every `Stop` observes the trees, so what is changed after it was asked stays with the work. The changes of a tree that a check at the end of a turn observed, resolved completely and told in full are settled, and what agents read and were told about that tree until then no longer counts; what concerns other trees stays with their changes. Changes not settled, and changes made afterwards by work that outlived the turn, are checked at the end of the next turn. A context reset forgets what that agent read and was told.

Notices that concern several corpora list each corpus apart, with its decisions, its files and the commands that reach it. A list in a notice and what the reader is to do with it, such as the command to run, are delivered together or not at all. Files a Bash command names as words of its own are told as if they had been read with Read. State not changed for 30 days is removed, each session under its own lock.

A turn starts at `UserPromptSubmit`. If a turn edited a file outside `.chroniclr/`, the first `Stop` of that turn is blocked once with a request to record what was decided, and later `Stop`s in the turn pass.
