---
name: chroniclr
description: Use when Chroniclr tells you a recorded design decision covers code you are reading or editing, when an edit is blocked until you run `chroniclr explain`, or when you make a design choice worth recording for later sessions.
---

# Working with Chroniclr decisions

This repository keeps design decisions in `.chroniclr/`. Each decision records what was chosen and the context that led to it.

## Reading a decision

Run `chroniclr explain <ID>` and read the whole output. Do not pipe it through `head` or redirect it: the last line is a receipt, and the hook only counts a decision as read when that line reaches you.

You are asked to know a decision, not to obey it. A `required` or `preferred` decision must be read before you edit code it covers. After reading it, either:

- keep to it,
- solve your problem in another way that respects it, or
- conclude that it no longer holds, and say which part of its context changed.

## Recording a decision

When you choose between real alternatives in a way the code alone will not explain later, record it:

```sh
chroniclr record <<'JSON'
{"statement": "...", "force": "precedent", "scope": {"include": ["src/module/**"]}}
JSON
```

Leave `force` as `precedent` unless a human asked for a stronger one.
