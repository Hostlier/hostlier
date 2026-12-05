# How guides are written

Every feature guide uses these sections, in this order. Skip a section only when it would be empty.

1. **Title and one-paragraph summary** — what the feature does and when you would use it. No history, no internals.
2. **Before you start** — prerequisites (proxy mode, runtime, controller config, version), each linking to its guide.
3. **Quick start** — the smallest working example: config and the exact commands, with expected output where it helps.
4. **How it works** — only what a user needs to predict behavior.
5. **Properties** — a table per config block: `Property | Type | Default | Allowed values / limits | Description`. Required properties are marked. Values and limits come from the validation code, not memory.
6. **Commands** — each command with its flags in a table: `Flag | Default | Description`.
7. **Common pitfalls** — each a short bold title, then what happens (the exact error code or message if there is one) and how to fix it. Include conflicts with other features, unsupported proxy/runtime combinations, deploy-time vs runtime failures, and surprising defaults.
8. **Advanced** — rare or large-scale setups, clearly marked so beginners can stop before this.
9. **Related** — links to neighboring guides.

Style: second person, present tense, short sentences, British or American spelling consistently with the existing guides (American). Use real property names and error codes. Don't document removed features (`nginx` and `nginx-gateway` proxy modes, Docker server runtime, migration engine).
