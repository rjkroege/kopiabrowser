# mq skills

Ongoing notes on using `mq` (markdown processor, jq-like syntax) against
`prompts/*.md`. Referenced from `always.md`. Append to this list as new
useful queries/idioms are found; don't re-derive from scratch each session.

- `mq '.h' <file>` — dump all headings (any depth) as `#`-prefixed lines.
  Good for verifying a file's section structure matches the required
  Goal/Context/Task/Acceptance criteria/Notes schema, and for building a
  table of contents.
- `mq '.h1' prompts/*.md` — one-line title index across every issue file at
  once (a quick "list all issues" report).
- `mq -F json '.' <file>` — full AST dump; frontmatter shows up as a node
  with `"type": "Yaml"`, its raw text in `"value"`.
- `mq '.yaml' <file>` — extract just the frontmatter block as text.
- `.h1, .h2` (comma-separated selectors) is **not** valid syntax — use
  separate invocations or `.h` for "any heading level."
- `mq -U`/`--update`/`--in-place` exists for rewriting a file in place, but
  the right query to select-and-replace just the frontmatter block (e.g. to
  bump `status`/`updated` programmatically) hasn't been found yet —
  `is_yaml()` is not a real function, and a few guesses at the idiom failed.
  Until this is solved, frontmatter edits go through the normal Edit tool,
  and `mq` is scoped to read-side querying/reporting (status audits, TOC
  generation, cross-file greps over structured markdown) rather than
  writes. Revisit if a real need for scripted frontmatter mutation comes
  up (e.g. bulk status updates across many issue files).
