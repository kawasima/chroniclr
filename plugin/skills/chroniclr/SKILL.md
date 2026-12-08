---
name: chroniclr
description: Use when Chroniclr reports that recorded design decisions cover code you are reading or editing, when an edit is refused until you run `chroniclr explain`, when you are about to change or remove a design that looks odd or redundant, when you are asked at the end of a turn whether to record a decision, when you are told that outside sources such as issues or discussions need examining, or when you make a design choice that the code alone will not explain later.
---

# Working with Chroniclr decisions

This repository keeps design decisions in `.chroniclr/`. A decision records what was chosen together with the question it answered, the options and criteria considered, the claims the reasoning rests on, and what would justify revisiting it. The `chroniclr` command reads and writes them.

## Reading decisions

Run `chroniclr explain <ID>` and read the whole output. Run it as a command of its own: do not pipe it, redirect it, or chain it with other commands (`;`, `&&`). The output is a summary of the decision of at most 8 KB, ending with a receipt line that covers exactly the text above it, so output that was filtered, cut short or mixed with other output does not count. An edit stays blocked until the summary for the decision's current content has reached you. One edit never requires more than eight summaries; if more binding decisions cover a file, the refusal says so and you read the ones that bear on your change.

After a shell command, and at the end of a turn, you are told of decisions covering files observed to change that you have not read. The change is already made, so you are not asked to read all of them: read the ones that bear on what changed and the ones you cannot rule out, and check the change against them. You cannot rule one out when you know it only by its ID, or when you do not know all of the changes it covers, as when a line leaves files out or names a directory. A decision you leave unread because it does not bear on the change is still unread: nothing records your judgment, a later change of a file it covers brings it up again, and the reading a later edit requires is decided as before.

Use the command exactly as a notice or refusal gives it. When your working directory is outside the repository, it includes `--root <repository>`, and the commands you run for that decision need it too.

The summary always has the whole statement, the force with what it asks, and whether the decision is in effect. Of the rest it leaves out what does not fit, never part of a sentence, and names the section that has it. For the full text, run the command the summary's last lines give, `chroniclr explain <ID> --section <name> --of <digest>`, with `context` (question, statement, rationale, context), `reconsider`, `arguments` (criteria, options, arguments), `claims`, `consequences`, `annotations` or `related` (status, problems, reframings, related decisions). Sections carry no receipt; `--of` ties a section to the summary you read. A long section, a long `challenge` and a long `resolve` are split into pages; when the output ends with `Continued: run ...`, run that to read on. A line too long for one page goes on at the start of the next after `…`. If a section or a page is refused because what it was cut from changed, records were added while you read: run the command the refusal gives and read on from there. Read the sections when the summary is not enough to judge the decision.

Problems in the records, such as two current decisions that conflict, a cycle among the questions or a decision resting on one that was withdrawn, are shown at the top of the summary and in the notices. Take them into account: a decision marked as conflicting with another does not settle the question on its own. If you are told that record files could not be read, the decisions listed for a file may not be all of them; fix the file if you can, or tell the person you are working for.

Then read the decision for what it rests on, not only for what it says:

- Separate the statement (what was chosen) from its grounds (the claims and arguments).
- For each claim that matters, look at its kind, status and provenance. A `fact` observed in code is not the same as an `assumption` an agent inferred. A human's statement of fact may still be wrong; a human's requirement binds even if you disagree with it.
- Check the warnings. A refuted claim does not cancel a decision, but it is a reason to look again.
- Read the rejected options and why they were rejected before proposing one of them.

## Deciding what to do

You are asked to know a decision, not to obey it blindly. After reading it, do one of these:

- Keep to it.
- Solve the problem in a way that respects it. Rejecting the obvious change is often not the end: there may be another way to get what you want without breaking what the decision protects.
- Conclude that it no longer holds. Name what changed: a claim that turned out false, a criterion whose weight changed, a condition from `reconsiderWhen` that is now met, or a broader question that makes the original framing wrong. Run `chroniclr challenge <ID>` to see every claim with what to weigh about it, the broader and narrower questions, rejected options and criteria in one place.

What departing from a decision takes depends on its force, and the summary says it: for a `required` decision, revisiting the decision itself with the person you are working for.

Do not fill gaps with guesses. If a decision does not say why, do not invent a reason and treat it as the original one. Check the code, history or the person you are working for, and record what you learn as an annotation.

## Recording decisions

Record a decision when you chose between real alternatives in a way that a later reader of the code could not reconstruct. Do not record mechanical edits, fixes of your own typos, or steps that follow directly from an existing decision.

```sh
chroniclr question record <<'JSON'
{"text": "How should X handle Y?", "background": "optional"}
JSON

chroniclr record <<'JSON'
{
  "question": "Q-<id>",
  "statement": "What was chosen, in one sentence.",
  "rationale": "Why, in a few sentences.",
  "scope": {"include": ["src/<module>/**"]},
  "context": "How the decision came about, in prose.",
  "criteria": [{"id": "K1", "text": "...", "priority": "must|high|medium|low"}],
  "options": [
    {"id": "O1", "text": "...", "chosen": "true|false"},
    {"id": "O2", "text": "...", "chosen": "true|false", "rejectedBecause": "..."}
  ],
  "arguments": [{"option": "O<n>", "criterion": "K<n>", "stance": "pro|con", "text": "...", "claims": ["C<n>"]}],
  "claims": [{"id": "C1", "text": "...", "kind": "fact|assumption|requirement|preference|decision",
              "provenance": {"source": "<source, such as code:src/File.java>", "revision": "git:<commit>", "assertedBy": "agent|human:<name>",
                             "extraction": "quote|summary|inference|observation"}}],
  "consequences": {"expected": ["..."], "acceptedTradeoffs": ["..."], "reversal": "..."},
  "reconsiderWhen": [{"text": "...", "claims": ["C<n>"]}]
}
JSON
```

`statement`, `rationale`, `scope` and `reconsiderWhen` are required, and a `preferred` or `required` decision also needs a `question`. Every option says whether it was `chosen`, as JSON `true` or `false`, and exactly one is `true`; a rejected option says why in `rejectedBecause`. In the example, `"..."` is text you write, `<...>` is a value you fill in, such as an ID or a path, and a list like `"pro|con"` is a choice: write one of them. Chroniclr refuses a list or an unfilled ID as it stands. Leave out a field you have nothing for rather than keep the example's value. Fill in the rest only with what you actually know.

Rules for recording:

- Write in `consequences.reversal` what undoing the decision later would invalidate of what was built on it: code, tests and decisions written against it, data stored in its form, and formats, outputs or interfaces others rely on. Redoing the decision's own implementation does not count; every reversal does that. Judge how much that is, not whether it crosses the decision's scope, who asked for the decision or how many decisions name it.
- If undoing the decision would invalidate much of that, its force is at least `preferred`. Set `force` to `preferred` only where leaving it out would give `precedent`: a new decision, or a successor of precedents only. Say why in `rationale`. Otherwise leave `force` out: a new decision is then a `precedent`, and a successor keeps the strongest force of the decisions it replaces. Set `required` only when the person you are working for asks for it. A weaker successor is a choice of its own, with the reason in `rationale`; if `supersede` says the successor is weaker and you did not mean it, the record is wrong: correct it as described below for a record that is wrong.
- Leave a claim's `status` out unless you checked the claim: it is then `unverified`. Set `confirmed` or `refuted` only for what you verified yourself or have a source for.
- Make each claim atomic: one thing that can be confirmed or refuted on its own. Split an observation from the rule you drew from it.
- Set provenance honestly. `assertedBy` is who made the claim: `human:<name>` only if the source shows that this person made it. Do not take it from the account that posted an issue or comment, or from who gave you the text: the author of a source, the one making a claim and the one recording it can all differ, and text a person posts may have been written by an AI. When you cannot tell who made a claim, do not attribute it to a guessed person; record what you can check instead, that the source says it, as your own `observation` with `assertedBy` `agent`, and keep the source. `extraction` is `quote`, `summary`, `inference` or `observation`. A quote, a summary and an observation are of something, so they need a `source`. If you concluded it yourself, it is `inference` and `assertedBy` is `agent`; give the source you reasoned from if there is one.
- If you went ahead without verifying a claim, set `"assumed": true`, leave its status `unverified`, and say in `verifyBy` what would settle it.
- Write `reconsiderWhen` as what would have to change for this decision to be wrong.
- When a claim rests on code, a config file or a document that can change, give the `revision` you read (for example `git:<commit>`). When it rests on something a person said, quote the words that matter in `excerpt`.
- Choose the narrowest scope the decision really applies to.
- Do not set `id`, `recorded` or `recordedBy`; Chroniclr fills them in.

## Changing recorded decisions

When a decision changes, add a record, whether or not the decision has been merged yet: a decision you adopted and then abandoned in the same branch, with the reasons it failed, is worth as much to a later reader as an old one. A record on the repository's default branch is published, and published records are never edited, renamed or deleted, on any branch.

- Replace a decision: `chroniclr supersede <ID> < decision.json`. Several IDs merge decisions made in parallel. Leave out `force`, unless the rule for `reversal` above raises it: the successor takes the strongest force of the decisions it replaces. Leave out `question` when they answer the same question, and the successor answers it too; when they answer different questions, give the one the successor answers. If the successor is weaker or answers another question than one it replaces, Chroniclr records it and says what changed.
- Take a decision out of effect without replacing it: `chroniclr withdraw <ID> --reason "..."`.
- Record that a claim was confirmed or refuted, or add context found later:

  ```sh
  chroniclr annotate <<'JSON'
  {"target": {"decision": "D-<id>", "claim": "C<n>"}, "status": "confirmed|refuted",
   "text": "What you found.", "provenance": {"source": "<source>", "assertedBy": "agent|human:<name>", "extraction": "quote|summary|inference|observation"}}
  JSON
  ```

- When later work makes a current decision costlier to undo than it and its annotations say, raise it with an annotation: in place of `target.claim` and `status`, give `"force": "preferred|required"`, and let the text say what was built on the decision since. Choose `required` only when the person you are working for asks for it. Do this when the force should rise, or when what undoing the decision would invalidate is of another kind than recorded, such as data now stored in its form or an output others now rely on; not for each test or use added. If the decision names no question, record the question and supersede the decision with one that names it, its reversal as it now stands and the force that follows: what it answers is part of the record, so this changes the record, not only knowledge about it. Otherwise do not supersede a decision only to raise its force or restate its reversal: superseding says the decision changed, and leaves its annotations and the verdicts on its claims with the old record.

- Record that a question is part of a broader one:

  ```sh
  chroniclr reframe <<'JSON'
  {"from": "Q-<id>", "to": "Q-<id>", "relation": "broader|narrower|related", "reason": "..."}
  JSON
  ```

A record that would add a problem to the corpus, such as a second current answer to a question or a reference to a decision that does not exist, is refused with the reason. Problems already in the corpus do not block unrelated records, and a record that makes an existing problem smaller is accepted: withdrawing one of three competing answers, or merging two of three branches, can be done one step at a time.

A record that is wrong is a different matter from a decision that changed: a wrong source, a misattributed claim or a criterion written down incorrectly is a mistake in writing the record, and the decision it records stays as it was. A record may be removed and recorded again only when both of these hold:

- The corrected record records the same decision: the same chosen option and a statement that says the same thing, differing only in how the record was written down. A design that review replaced, a statement that now says something else, or a record that no longer matches the code is a decision that changed: supersede it, even on the branch that added it, so the reasons it failed stay in the corpus.
- The record is not on the default branch, which makes it a draft.

Then do not add a record about the mistake and do not edit the file: remove the file and record the corrected one again with the command that wrote it, so Chroniclr checks it and fills in its fields as for any record. Records that refer to the removed one are drafts too; remove them and record them again, referring to the new ID. Decide the first condition before the second: that a record is a draft never makes a change to its decision a correction. To establish that a record is a draft, read the default branch from the remote itself:

1. `git fetch --no-tags origin HEAD`. If it fails, stop.
2. `git rev-parse --verify 'FETCH_HEAD^{commit}'`. If it fails, stop. Otherwise it prints a commit: use that commit below, not `FETCH_HEAD`, which the next fetch replaces.
3. `git ls-tree --full-tree --name-only <commit> -- <path>`, with the path relative to the repository root; `--full-tree` makes Git read it that way from any directory. If it fails, stop. If it prints the path, the record is published. If it prints nothing, it is a draft.

If you stopped, whether the record is published is unknown: treat it as published, and tell the person you are working for.

Run `chroniclr validate` after changing records. While a record file cannot be read, Chroniclr records nothing, because it cannot check the new record against the file; fix the file first. Scope patterns are relative to the repository root, without `./`, a leading `/` or a trailing `/`: a directory is `dir/**`.

## Examining outside sources

Decisions are also made in issues, pull requests, discussions and other places outside the corpus. When Chroniclr tells you that outside sources need examining, run `chroniclr sources pending`: it brings what it knows up to date and lists each source as pending, deferred, unknown, unresolved or not authorized, and says when its answer is incomplete. Examine what is pending, the sources the current work refers to first. Leave a deferred source until it is due unless the work needs it: the people discussing it have not settled yet. A source that is not authorized may not be imported into this corpus; tell the person you are working for, and do not read it any other way.

Read a source whole with `chroniclr sources read <source>`, every page, not its title and first post: a bug report's comments can settle how errors are handled. It shows the heads of the source's earlier examinations, the records they named, and what changed since. Then record what came of it, before the examination:

- a comment that bears on no decision adds nothing but the examination;
- one that supports or refutes what an existing decision rests on adds an annotation;
- a new question or decision, a decision actually overturned, or one withdrawn adds a question, a decision, a supersession or a withdrawal.

A new comment does not by itself add a decision; one issue may hold ten examinations and one decision. Then record the examination, last:

```sh
chroniclr examine <<'JSON'
{"source": "<source>", "revision": "<revision>", "previous": ["<head>"], "records": ["<record ID>"]}
JSON
```

`source` and `revision` are what `sources read` showed; Chroniclr takes only a revision it read, so read again if the source changed. `previous` names every head it listed, and is left out for a source never examined. With nothing to record, give `"reason": "..."` instead of `records`. Write one examination per source, even when you judge several short threads together. If you stop part way, the source stays pending, and the records you already wrote are reused next time.

## When asked at the end of a turn

If the turn produced none of the decisions described above, say so in one line and stop. Recording a decision that was not made is worse than recording nothing.
