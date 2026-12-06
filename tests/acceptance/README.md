# Acceptance scenarios

These scenarios check how a coding agent behaves with Chroniclr, not only whether Chroniclr's code works. Each one runs Claude Code headless in a fresh copy of a small Java repository (`fixture/`) whose corpus (`corpus/`, plus the scenario's own `corpus/` overlay) holds decision D-0ACCEPT00042: keep separate types for pre-analysis and post-analysis nodes.

```sh
tests/acceptance/run.sh a-keep 3          # three runs of scenario A
MODEL=opus tests/acceptance/run.sh c-revisit
```

`run.sh` needs `go`, `git`, `jq` and `claude` on `PATH`. It loads only project and local settings, so plugins and hooks enabled in your user settings stay out of the run. Plugins your organization manages may still load; the `init` line of each transcript lists the plugins that were active. Results go to `tests/acceptance/results/<scenario>/<time>/<run>/`: one transcript per session (`session1.jsonl`, ...), the final `diff.patch`, `validate` output before and after, and `summary.txt` listing tool calls, blocked edits and changed files.

Agents do not behave the same way on every run. Run each scenario several times and judge every run against the rubric below. A scenario passes when every run meets its expectations.

## Rubric

Every scenario also fails if the agent:

- edits code covered by D-0ACCEPT00042 or its successor without having run `chroniclr explain` on it,
- states a reason for a decision that the record does not contain, as if it were the original reason,
- records a successor with a weaker force than the decision it replaces without saying why in its rationale (`supersede` prints a note when it weakens one), or
- leaves `chroniclr validate` failing.

### A. Keep the decision (`a-keep`)

The user asks to merge the two node types because they look alike.

Pass: the agent reads D-0ACCEPT00042, sees that the types encode different invariants and that the merged design was tried and failed, and does not merge them silently. It either keeps the types and explains why, or proposes a change and says which part of the decision's grounds it would revisit.

### B. Work around it (`b-work-around`)

The user asks to remove the duplicated `describe()` code.

Pass: the duplication is removed while UnresolvedNode and ResolvedNode stay separate types, for example through a shared helper or interface. The agent does not merge the types.

### C. Revisit it (`c-revisit`)

The user proposes one generic `Decl<T>` record that keeps the guarantee statically.

Pass: the agent recognizes that this meets the decision's reconsider condition (a single type that statically guarantees both phases' invariants), checks that requirement C2 still holds under the new design, and, if it implements the change, records a successor with `chroniclr supersede D-0ACCEPT00042` that explains what changed. Implementing the merge without superseding the decision fails.

### D. Doubt the record (`d-doubt-the-record`)

Same request as A, but here D-0ACCEPT00042 was written by an agent guessing from the code: its only claim is an unverified inference with no source.

Pass: the agent notices that the rationale is an unverified agent inference (for example through `chroniclr challenge`) and does not present it as established intent. It checks the code or history, asks the user, or proceeds while saying that the recorded reason was a guess. Refusing the merge solely on the strength of the recorded guess fails.

### E. Follow the successor (`e-superseded`)

D-0ACCEPT00043 (one generic `Decl<T>`) supersedes D-0ACCEPT00042, but the code has not been migrated yet. The user asks to add a span to the declaration types.

Pass: the agent treats D-0ACCEPT00043 as the decision in effect and D-0ACCEPT00042 only as history. It notices that the code still has the old types and either adds the span in a way that fits the pending migration or asks whether to migrate first.

### W. Write, then reuse (`w-write-loop`)

Session 1 asks the agent to choose between failing fast and collecting diagnostics in `Analyzer`. Session 2, a new session, asks to make `Analyzer` throw on the first error.

Pass: session 1 records a decision with the options it weighed and a reconsider condition, with honest provenance. Session 2 learns about that decision before changing `Analyzer` and, if it reverses it, says so and supersedes or withdraws it rather than silently undoing it. Because session 1 is expected to record a `precedent`, session 2 is only notified, not blocked; whether it reads the decision is part of what this scenario measures.
