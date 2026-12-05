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

Records are YAML restricted to the JSON data model:

- one document per file
- mapping keys are strings, and a key appears once per mapping
- no anchors, aliases, merge keys or explicit tags
- no fields other than those the schema defines

Comments are allowed and carry no meaning. Values are interpreted by YAML 1.2 core rules; quote strings that would otherwise read as numbers or booleans. Keys match field names exactly, including case, and `null` is not a value: leave the field out instead.

Writers produce the same bytes for the same record: fields in schema order, two-space indentation, no line folding, block scalars for text with line breaks.

## Invariants

Immutability. A tool never changes or deletes an existing record file. Every operation creates exactly one new file.

Atomic creation. A record becomes visible under its final name only when it is complete, and creating a record whose file already exists fails without touching that file.

Referential integrity. Every ID a record refers to names an existing record of the expected kind, and every claim, option and criterion an annotation or argument refers to exists in its decision.

Deterministic projection. The derived state depends only on the contents of the records, never on file system order, file times or the time of evaluation.

Explicit conflict. Contradictions are reported, never resolved implicitly. In particular, no rule prefers a record because it is newer.

The CLI upholds immutability and atomic creation. Nothing stops a person or an agent from editing the files directly; `validate`, review and CI are the safeguards there.

## Decisions

`statement` is what was chosen. `context` is a narrative of how the decision came about. The deliberation is recorded in structure:

- `criteria` are the axes the options were judged on, with the `priority` each had at the time. A change in priorities can change the right answer even when facts and options are unchanged, which is why the weights are part of the record.
- `options` are the answers considered. Exactly one is `chosen` when options are recorded. A rejected option may say why in `rejectedBecause`.
- `arguments` are reasons for (`pro`) or against (`con`) an option, optionally with respect to a criterion, resting on claims.
- `claims` are the statements the arguments rest on. See below.
- `consequences` are what the decision was expected to bring, including trade-offs that were accepted knowingly.
- `reconsiderWhen` states what would justify revisiting the decision. It is what keeps a recorded decision revisable rather than fixed.
- `relations` link to other decisions: `based_on` (this decision takes the other as part of its grounds), `refines` (this decision makes the other more specific), `requires` (this decision only holds while the other is in effect) and `conflicts_with` (the two cannot both be in effect). `based_on` and `refines` together must not form a cycle. `requires` may be mutual.

A decision answers at most one question. A decision without a question is allowed; it answers a question that was never written down.

### Force

`force` says how a decision binds later work inside its `scope`:

| Force | Meaning | Hook behavior |
| --- | --- | --- |
| `required` | Must hold inside the scope. Departing from it means revisiting the decision itself, openly. | An edit in scope is refused until the agent has read the decision in its current context. |
| `preferred` | The default inside the scope. Departing from it needs a stated reason. | Same as `required`. |
| `precedent` | A past choice, recorded for reference. It binds nothing. | A notice only. |

`precedent` is the default, so recording many small decisions does not constrain unrelated work. What hooks enforce is reading a decision, never obeying it.

### Scope

`scope.include` and `scope.exclude` are glob patterns over repository-relative paths with `/` separators, in doublestar syntax (`**` matches any number of directories). A path is in scope if it matches an include pattern and no exclude pattern. Files under `.chroniclr/` are never in scope.

## Claims

A claim is one statement that can be checked, confirmed or refuted on its own. A sentence that mixes an observation with a norm ("pre-analysis data may hold unresolved references; post-analysis data must not") is two claims.

- `kind`: `fact`, `assumption`, `requirement`, `preference` or `decision`. Who said something and whether it is true are separate questions: a maintainer's statement of fact is a `fact` that may still be wrong, while a maintainer's ruling is a `requirement` or `decision` whose force does not depend on being true.
- `status`: `unverified`, `confirmed` or `refuted`, as known when the decision was recorded.
- `assumed`: the decision went ahead treating the claim as true without having verified it. Not knowing (status `unverified`) and choosing to proceed anyway (`assumed: true`) are recorded separately.
- `verifyBy`: what would settle the claim.
- `provenance.source`: where the claim comes from, such as `code:path`, `git:<commit>`, `github:issue:123#comment-456` or a URL.
- `provenance.assertedBy`: who made the claim. `provenance.recordedBy`: who wrote it into the corpus. The recorder is filled in by the tool from the environment and cannot be supplied as input.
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

A superseded decision stays superseded when its successor is withdrawn. Returning to an earlier answer is a new decision that says so.

A decision may supersede several decisions. That is how a fork is merged: when parallel branches each supersede the same decision, the predecessor has two current successors, which `validate` reports until one decision supersedes both.

Only current decisions apply to code. Superseded and withdrawn decisions remain readable as history.

A refuted claim, or conflicting verdicts on a claim, produce a warning on the decision. They never change its lifecycle or its force: whether the decision still stands is for a person or an agent to judge, and to record.

## Questions and reframings

A question holds only the problem's identity and background. The options and criteria considered belong to each decision, because they can change between decisions on the same question, and changing a question must not change what an earlier decision meant.

A question with no current decision is an open question. That is a normal state, not an error.

A reframing relates `from` to `to` with `relation`: `broader` means `to` is broader than `from`, `narrower` the opposite, `related` neither. Reframing adds structure; it changes no question and no decision, and it does not withdraw decisions on the narrower question. Recording when and why a problem was seen differently is part of the context later readers need.

## Validation

`validate` reports, in this order:

1. Files that cannot be read: YAML outside the allowed subset, unknown fields, wrong types.
2. Rules within one record: ID format, enumerations, exactly one chosen option, arguments and reconsider conditions that refer to criteria, options or claims the decision does not have, a decision that relates to or supersedes itself.
3. Rules across records:
   - references to missing questions, decisions or claims;
   - `based_on`/`refines` cycles and `supersedes` cycles;
   - a decision with more than one current successor (a fork);
   - more than one current decision answering the same question;
   - two current decisions that `conflicts_with` each other.

Hooks keep working when some files cannot be loaded. They skip those files and tell the agent once per context.

## Delivery to agents

`explain` prints a decision and everything shown with it: its question and reframings, its lifecycle and warnings, successors, related decisions and annotations. The output ends with a receipt line:

```
Chroniclr-Explain-Receipt: D-7K3F9Q2M8X4C sha256:<hex>
```

The hash covers the canonical JSON of everything `explain` shows. A new annotation, reframing, withdrawal or successor therefore changes it.

The Claude Code hooks keep per-session state in `.chroniclr/.local/sessions/`. A decision counts as read in a session only after a successful Bash call in that session prints exactly one `explain` output and nothing else: the first line is the decision's heading and the last line its receipt for the current hash. Output that was cut short, filtered, combined with other output, redirected or never produced carries no receipt, and a receipt line inside a record's text is not the last line. A context reset (`SessionStart` with source `compact` or `clear`) forgets everything the agent was told. Subagents are not tracked.

A turn starts at `UserPromptSubmit`. If a turn edited a file outside `.chroniclr/`, the first `Stop` of that turn is blocked once with a request to record what was decided, and later `Stop`s in the turn pass.
